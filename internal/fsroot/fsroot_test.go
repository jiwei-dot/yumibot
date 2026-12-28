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

func checkPreviewHeaders(t *testing.T, h http.Header, ct, disposition, name string) {
	t.Helper()
	if h.Get("Content-Type") != ct || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("%s: unexpected headers: %v", name, h)
	}
	value := h.Get("Content-Disposition")
	kind, params, err := mime.ParseMediaType(value)
	if err != nil || kind != disposition || params["filename"] != name || strings.ContainsAny(value, "\r\n") {
		t.Fatalf("%s: unexpected disposition: %q, %v", name, value, err)
	}
}

func TestSafeMedia(t *testing.T) {
	dir := t.TempDir()
	root := workspace(t, dir)
	for _, tc := range []struct{ name, body, ct string }{
		{"movie.MP4", "\x00\x00\x00\x18ftypisom", "video/mp4"},
		{"movie.webm", "\x1a\x45\xdf\xa3video", "video/webm"},
		{"tag.mp3", "ID3audio", "audio/mpeg"},
		{"frame.mp3", "\xff\xfbaudio", "audio/mpeg"},
		{"sound.wav", "RIFF\x10\x00\x00\x00WAVEdata", "audio/wav"},
		{"sound.ogg", "OggSaudio", "audio/ogg"},
		{"音乐.m4a", "\x00\x00\x00\x18ftypM4A ", "audio/mp4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(dir, tc.name)
			if err := os.WriteFile(file, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			SafeMedia(w, httptest.NewRequest("GET", "/", nil), root, tc.name)
			if w.Code != 200 || w.Body.String() != tc.body {
				t.Fatalf("status %d, body %q", w.Code, w.Body)
			}
			checkPreviewHeaders(t, w.Result().Header, tc.ct, "inline", tc.name)
			if w.Header().Get("Content-Security-Policy") != "default-src 'none'; sandbox" || w.Header().Get("Accept-Ranges") != "bytes" {
				t.Fatal(w.Header())
			}

			for _, spoof := range []string{"<script>bad()</script>", "", tc.body[1:]} {
				if err := os.WriteFile(file, []byte(spoof), 0o600); err != nil {
					t.Fatal(err)
				}
				w = httptest.NewRecorder()
				req := httptest.NewRequest("GET", "/", nil)
				req.Header.Set("Range", "bytes=0-3")
				SafeMedia(w, req, root, tc.name)
				if w.Code != 415 {
					t.Fatalf("spoof %q: got %d", spoof, w.Code)
				}
			}
		})
	}
}

func TestSafeSource(t *testing.T) {
	dir := t.TempDir()
	root := workspace(t, dir)
	if err := root.MkdirAll("docs"); err != nil {
		t.Fatal(err)
	}
	for _, ext := range []string{"svg", "HTML", "htm", "md", "markdown", "json", "csv", "txt"} {
		name := "报告\";\r\nInjected: value." + ext
		rel := "docs/" + name
		body := "<svg><script>alert('你好')</script></svg>\n"
		if ext == "txt" {
			body = strings.Repeat("x", 2<<20)
		}
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		SafeSource(w, root, rel)
		if w.Code != 200 || w.Body.String() != body {
			t.Fatalf("%s: status %d, length %d", ext, w.Code, w.Body.Len())
		}
		checkPreviewHeaders(t, w.Result().Header, "text/plain; charset=utf-8", "attachment", name)
	}
}

func TestMediaAndSourceRejections(t *testing.T) {
	dir := t.TempDir()
	root := workspace(t, dir)
	for name, body := range map[string]string{
		"valid.mp3": "ID3audio", "valid.txt": "hello", "wrong.bin": "OggS",
		"binary.csv": "ok\x00", "invalid.md": "hello\xff", "bad.mp3": "\xff\xdf",
		"bad.wav": "RIFF1234AVI ", "bad.mp4": "ftyp1234", "bad.m4a": "1234fty",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, size := range map[string]int64{"valid.mp3": 128 << 20, "valid.txt": 2 << 20} {
		if err := os.Symlink(name, filepath.Join(dir, "link-"+name)); err != nil {
			t.Fatal(err)
		}
		if err := root.MkdirAll("dir-" + name); err != nil {
			t.Fatal(err)
		}
		big := filepath.Join(dir, "big-"+name)
		if err := os.WriteFile(big, []byte("ID3"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(big, size+1); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(".", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name          string
		media, source int
	}{
		{"link-valid.mp3", 404, 404}, {"link-valid.txt", 404, 404},
		{"dir-valid.mp3", 404, 404}, {"dir-valid.txt", 404, 404},
		{"link/valid.mp3", 404, 404}, {"link/valid.txt", 404, 404},
		{"../valid.mp3", 404, 404}, {"../valid.txt", 404, 404},
		{"missing.mp3", 404, 404}, {"missing.txt", 404, 404},
		{"wrong.bin", 415, 415}, {"binary.csv", 415, 415}, {"invalid.md", 415, 415},
		{"bad.mp3", 415, 415}, {"bad.wav", 415, 415}, {"bad.mp4", 415, 415}, {"bad.m4a", 415, 415},
		{"big-valid.mp3", 413, 415}, {"big-valid.txt", 415, 413},
	} {
		w := httptest.NewRecorder()
		SafeMedia(w, httptest.NewRequest("GET", "/", nil), root, tc.name)
		if w.Code != tc.media {
			t.Errorf("media %q: got %d, want %d", tc.name, w.Code, tc.media)
		}
		w = httptest.NewRecorder()
		SafeSource(w, root, tc.name)
		if w.Code != tc.source {
			t.Errorf("source %q: got %d, want %d", tc.name, w.Code, tc.source)
		}
	}
}

func TestCloudSubdirAndReservedNamespace(t *testing.T) {
	dir := t.TempDir()
	legacy := workspace(t, dir)
	const project = WorkspacesDir + "/proj-1"
	if r, err := OpenSubdir(dir, project); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("opened missing workspace: %v, %v", r, err)
	}
	cloud, err := EnsureSubdir(dir, project)
	if err != nil {
		t.Fatal(err)
	}
	defer cloud.Close()
	file, err := cloud.CreateWrite("private.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(file, "project data"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	for _, open := range []func(string, string) (*Root, error){OpenSubdir, EnsureSubdir} {
		r, err := open(dir, project)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		SafeSource(w, r, "private.txt")
		r.Close()
		if w.Code != 200 || w.Body.String() != "project data" {
			t.Fatalf("scoped read: %d, %q", w.Code, w.Body.String())
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".workspaces-backup"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := legacy.MkdirAll("visible/.workspaces"); err != nil {
		t.Fatal(err)
	}
	entries, err := legacy.ListDir(".")
	if err != nil || len(entries) != 1 || entries[0].Name() != "visible" {
		t.Fatalf("legacy listing: %v, %v", entries, err)
	}
	for _, name := range []string{WorkspacesDir, project, project + "/new", ".workspaces-other"} {
		rejectDir(t, legacy, name)
	}
	for _, name := range []string{WorkspacesDir, project + "/private.txt", project + "/new", ".workspaces-backup", ".workspaces-new"} {
		rejectFile(t, legacy, name)
	}
	for _, serve := range []func(http.ResponseWriter, *Root, string){
		func(w http.ResponseWriter, r *Root, name string) { SafeSource(w, r, name) },
		func(w http.ResponseWriter, r *Root, name string) { SafeImagePreview(w, r, name) },
		func(w http.ResponseWriter, r *Root, name string) {
			SafeMedia(w, httptest.NewRequest("GET", "/", nil), r, name)
		},
	} {
		w := httptest.NewRecorder()
		serve(w, legacy, project+"/private.txt")
		if w.Code != http.StatusNotFound {
			t.Errorf("reserved file exposed: %d", w.Code)
		}
	}
}

func TestSubdirRejectsTraversalAndSymlinkReplacement(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	const project = WorkspacesDir + "/proj-1"
	reject := func(name string) {
		t.Helper()
		for _, open := range []func(string, string) (*Root, error){OpenSubdir, EnsureSubdir} {
			if root, err := open(dir, name); err == nil {
				root.Close()
				t.Errorf("accepted subdir %q", name)
			}
		}
	}
	for _, name := range []string{"", ".", "..", outside, "../other", ".workspaces/../other", "a//b", "a/./b", "a\\b"} {
		reject(name)
	}
	space := filepath.Join(dir, WorkspacesDir)
	if err := os.Symlink(outside, space); err != nil {
		t.Fatal(err)
	}
	reject(project)
	if err := os.Remove(space); err != nil {
		t.Fatal(err)
	}
	pinned, err := EnsureSubdir(dir, project)
	if err != nil {
		t.Fatal(err)
	}
	defer pinned.Close()
	original, moved := filepath.Join(dir, project), filepath.Join(space, "moved")
	if err := os.Rename(original, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, original); err != nil {
		t.Fatal(err)
	}
	reject(project)
	reject(project + "/child")
	if err := os.Symlink("moved", filepath.Join(space, "inside")); err != nil {
		t.Fatal(err)
	}
	reject(WorkspacesDir + "/inside")
	if err := pinned.MkdirAll("still-here"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(moved, "still-here")); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("wrote through a symlink: %v, %v", entries, err)
	}
}
