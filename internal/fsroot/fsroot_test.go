package fsroot

import (
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func workspace(t *testing.T, dir string) *Root {
	t.Helper()
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func rejectFile(t *testing.T, r *Root, name string) {
	t.Helper()
	if _, err := r.StatRegular(name); err == nil {
		t.Errorf("StatRegular accepted %q", name)
	}
	if f, err := r.OpenRead(name); err == nil {
		f.Close()
		t.Errorf("OpenRead accepted %q", name)
	}
	if f, err := r.CreateWrite(name); err == nil {
		f.Close()
		t.Errorf("CreateWrite accepted %q", name)
	}
	w := httptest.NewRecorder()
	SafeDownload(w, r, name)
	if w.Code != http.StatusNotFound || w.Header().Get("Content-Disposition") != "" {
		t.Errorf("download accepted %q: %v", name, w.Result())
	}
}

func rejectDir(t *testing.T, r *Root, name string) {
	t.Helper()
	if _, err := r.ListDir(name); err == nil {
		t.Errorf("ListDir accepted %q", name)
	}
	if err := r.MkdirAll(name); err == nil {
		t.Errorf("MkdirAll accepted %q", name)
	}
}

func TestCleanPaths(t *testing.T) {
	dir := t.TempDir()
	r := workspace(t, dir)
	if err := r.MkdirAll("nested/dir"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "..", "../other", filepath.Join(dir, "nested"), "./nested",
		"nested/../dir", "nested/./dir", "nested//dir", "nested/", "..\\other", "bad\x00name", "\xff"} {
		rejectDir(t, r, name)
		rejectFile(t, r, name)
	}
	for _, name := range []string{".", "nested", "nested/dir"} {
		rejectFile(t, r, name)
		if err := r.MkdirAll(name); err != nil {
			t.Fatal(err)
		}
		if _, err := r.ListDir(name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSymlinks(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "workspace")
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	r := workspace(t, dir)
	if err := r.MkdirAll("real"); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{base, filepath.Join(dir, "real")} {
		if err := os.WriteFile(filepath.Join(target, "file"), []byte("intact"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{"outside": "..", "absolute": base, "inside": "real",
		"leaf": "real/file", "escape": "../file", "broken": "missing", "self": "."} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
		rejectFile(t, r, name)
		rejectDir(t, r, name)
		rejectFile(t, r, name+"/file")
		rejectFile(t, r, name+"/new")
		rejectDir(t, r, name+"/newdir")
	}
	entries, err := r.ListDir(".")
	if err != nil || len(entries) != 1 || entries[0].Name() != "real" {
		t.Fatalf("unexpected listing: %v, %v", entries, err)
	}
	for _, target := range []string{base, filepath.Join(dir, "real")} {
		if b, err := os.ReadFile(filepath.Join(target, "file")); err != nil || string(b) != "intact" {
			t.Errorf("changed target %q: %s, %v", target, b, err)
		}
	}
}

func TestSpecialFiles(t *testing.T) {
	dir := t.TempDir()
	r := workspace(t, dir)
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	rejectFile(t, r, "pipe")
	rejectDir(t, r, "pipe")
	if entries, err := r.ListDir("."); err != nil || len(entries) != 0 {
		t.Fatalf("listed FIFO: %v, %v", entries, err)
	}
	dev := workspace(t, "/dev")
	if _, err := dev.StatRegular("null"); err == nil {
		t.Fatal("accepted device")
	}
	if f, err := dev.OpenRead("null"); err == nil {
		f.Close()
		t.Fatal("opened device")
	}
}

func TestUploadDownload(t *testing.T) {
	dir := t.TempDir()
	r := workspace(t, dir)
	if err := r.MkdirAll("a/b"); err != nil {
		t.Fatal(err)
	}
	const base = "报告\";\r\nInjected: value.html"
	const name = "a/b/" + base
	const body = "<script>bad()</script>\x00\xff"
	file, err := r.CreateWrite(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(file, body); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if f, err := r.CreateWrite(name); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("duplicate upload: %v %v", f, err)
	}
	for rel, mode := range map[string]fs.FileMode{"a": 0o750, "a/b": 0o750, name: 0o640} {
		info, err := os.Stat(filepath.Join(dir, rel))
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("want %q mode %o, got %v, %v", rel, mode, info, err)
		}
	}
	entries, err := r.ListDir("a/b")
	if err != nil || len(entries) != 1 || entries[0].Name() != base {
		t.Fatalf("listing: %v, %v", entries, err)
	}
	if info, err := entries[0].Info(); err != nil || info.Size() != int64(len(body)) {
		t.Fatalf("file info: %v, %v", info, err)
	}
	w := httptest.NewRecorder()
	SafeDownload(w, r, name)
	if w.Code != http.StatusOK || w.Body.String() != body {
		t.Fatalf("download: %d, %q", w.Code, w.Body)
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatal(w.Header())
	}
	value := w.Header().Get("Content-Disposition")
	media, params, err := mime.ParseMediaType(value)
	if err != nil || media != "attachment" || params["filename"] != base || strings.ContainsAny(value, "\r\n") {
		t.Fatalf("unsafe disposition: %q, %v", value, err)
	}
}

func TestRootPinnedAcrossRename(t *testing.T) {
	base := t.TempDir()
	before, after := filepath.Join(base, "workspace"), filepath.Join(base, "moved")
	if err := os.Mkdir(before, 0o750); err != nil {
		t.Fatal(err)
	}
	r := workspace(t, before)
	if err := os.Rename(before, after); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base, before); err != nil {
		t.Fatal(err)
	}
	if other, err := Open(before); err == nil {
		other.Close()
		t.Fatal("accepted a symlink as workspace root")
	}
	if err := r.MkdirAll("here"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(after, "here")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "here")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("followed replacement symlink")
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ListDir("."); err == nil {
		t.Fatal("listed a closed workspace")
	}
}

func TestSafeImagePreview(t *testing.T) {
	dir := t.TempDir()
	r := workspace(t, dir)
	pngBytes := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde")
	svgBytes := []byte(`<?xml version="1.0" encoding="UTF-8"?><svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><circle cx="5" cy="5" r="4"/></svg>`)
	htmlBytes := []byte("<html><script>alert(1)</script></html>")

	write := func(name string, body []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	write("art.png", pngBytes)
	write("art.svg", svgBytes)
	write("page.html", htmlBytes)
	write("spoof.png", htmlBytes)
	if err := os.Symlink(filepath.Join(dir, "art.png"), filepath.Join(dir, "link.png")); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, wantCT string
		wantBody     []byte
	}{
		{"art.png", "image/png", pngBytes},
		{"art.svg", "image/svg+xml", svgBytes},
	} {
		w := httptest.NewRecorder()
		SafeImagePreview(w, r, tc.name)
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != tc.wantCT || string(w.Body.Bytes()) != string(tc.wantBody) {
			t.Fatalf("%s: code=%d ct=%q", tc.name, w.Code, w.Header().Get("Content-Type"))
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
			t.Fatalf("%s: missing security headers: %v", tc.name, w.Header())
		}
	}

	for _, bad := range []struct {
		name string
		code int
	}{
		{"page.html", http.StatusUnsupportedMediaType},
		{"spoof.png", http.StatusUnsupportedMediaType},
		{"link.png", http.StatusNotFound},
		{"../art.png", http.StatusNotFound},
	} {
		w := httptest.NewRecorder()
		SafeImagePreview(w, r, bad.name)
		if w.Code != bad.code {
			t.Fatalf("%s: want %d, got %d", bad.name, bad.code, w.Code)
		}
	}
}
