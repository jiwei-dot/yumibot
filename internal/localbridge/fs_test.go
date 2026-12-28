package localbridge

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

func mountFS(t *testing.T, mounts ...Mount) *FS {
	t.Helper()
	f, err := NewFS(mounts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
	return f
}

func fixture(t *testing.T) (*FS, string, string) {
	t.Helper()
	dir := t.TempDir()
	f := mountFS(t, Mount{Name: "project", Path: dir})
	return f, f.Roots()[0].ID, dir
}

func put(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func checkErr(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("got error %v, want %v", got, want)
	}
}

func digest(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

func TestAdmission(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	paths := []string{"", "  ", filepath.VolumeName(home) + string(filepath.Separator), home}
	for _, name := range []string{".ssh", ".aws", ".gnupg", ".kube", ".codex", ".claude", ".grok", ".dsh", ".config/gcloud"} {
		p := filepath.Join(home, name)
		checkErr(t, os.MkdirAll(filepath.Join(p, "nested"), 0700), nil)
		paths = append(paths, p, filepath.Join(p, "nested"))
	}
	if runtime.GOOS != "windows" {
		alias := filepath.Join(home, "alias")
		checkErr(t, os.Symlink(filepath.Join(home, ".ssh"), alias), nil)
		paths = append(paths, alias)
	}
	for _, p := range paths {
		if f, err := NewFS(Mount{Name: "bad", Path: p}); err == nil {
			f.Close()
			t.Errorf("accepted %q", p)
		}
	}
	for _, mode := range []contract.WorkspaceAccessMode{"", "unknown"} {
		m := Mount{Name: "dup", Path: t.TempDir(), AccessMode: mode}
		if f, err := NewFS(m, m); err == nil {
			f.Close()
			t.Fatal("accepted invalid mounts")
		}
	}
}

func TestInvalidPaths(t *testing.T) {
	f, id, _ := fixture(t)
	paths := []string{"", "/", "/file", "../up", "a/../b", "./file", "a//b", "a/", "a\x00b", `a\b`, `C:\foo`, "C:foo", "//host/share", `\\server\share`, "file:stream", "CON", "PrN.txt", "aux", "nul.toml", "a/NUL /child", "a/.. /b", "a/.ssh/key", ".config/gcloud/token", "dir/yumibot-local/device.json"}
	for i := 1; i <= 9; i++ {
		paths = append(paths, fmt.Sprintf("com%d.txt", i), fmt.Sprintf("d/LPT%d", i))
	}
	for _, p := range paths {
		if _, err := f.ReadText(id, p, 0); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("read %q: %v", p, err)
		}
		if _, err := f.WriteFile(id, p, "x", "", true); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("write %q: %v", p, err)
		}
	}
	_, err := f.ListDir("missing", "")
	checkErr(t, err, ErrRootNotFound)
}

func TestSymlinksAndNonRegular(t *testing.T) {
	f, id, dir := fixture(t)
	outside := t.TempDir()
	put(t, outside, "secret", "keep")
	put(t, dir, "nested/data", "internal")
	for name, target := range map[string]string{"escape": outside, "file": filepath.Join(outside, "secret"), "inside": "nested/data", "linkdir": "nested"} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Skip(err)
		}
	}
	for _, name := range []string{"escape/secret", "file", "inside", "linkdir/data", "nested"} {
		_, _, err := f.ReadFile(id, name, 0)
		checkErr(t, err, ErrInvalidPath)
		_, err = f.WriteFile(id, name, "no", "", true)
		checkErr(t, err, ErrInvalidPath)
		_, err = f.PatchFile(id, name, "keep", "no", "")
		checkErr(t, err, ErrInvalidPath)
	}
	checkErr(t, f.Mkdir(id, "escape/new"), ErrInvalidPath)
	_, err := f.ListDir(id, "escape")
	checkErr(t, err, ErrInvalidPath)
	entries, err := f.ListDir(id, "")
	checkErr(t, err, nil)
	if len(entries) != 1 || entries[0].Name != "nested" {
		t.Fatal(entries)
	}
	b, err := os.ReadFile(filepath.Join(outside, "secret"))
	checkErr(t, err, nil)
	if string(b) != "keep" {
		t.Fatal("external file changed")
	}
}

func TestReadOnly(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "a", "data")
	f := mountFS(t, Mount{Name: "docs", Path: dir, AccessMode: contract.WorkspaceReadOnly})
	id := f.Roots()[0].ID
	_, err := f.ReadText(id, "a", 0)
	checkErr(t, err, nil)
	_, err = f.WriteFile(id, "d/x", "bad", "", true)
	checkErr(t, err, ErrReadOnly)
	_, err = f.PatchFile(id, "a", "data", "bad", "")
	checkErr(t, err, ErrReadOnly)
	checkErr(t, f.Mkdir(id, "d"), ErrReadOnly)
	_, err = os.Stat(filepath.Join(dir, "d"))
	checkErr(t, err, fs.ErrNotExist)
}

func TestReadBoundsAndUTF8(t *testing.T) {
	f, id, dir := fixture(t)
	text := strings.Repeat("a", (64<<10)-1) + "🌻" + strings.Repeat("b", maxText)
	put(t, dir, "text", text)
	for _, limit := range []int{0, 64 << 10, 1} {
		res, err := f.ReadText(id, "text", limit)
		checkErr(t, err, nil)
		want := map[int]int{0: maxText, 64 << 10: (64 << 10) - 1, 1: 1}[limit]
		if res.Path != "text" || res.Content != text[:want] || !res.Truncated || res.SizeBytes != int64(len(text)) || res.SHA256 != digest(text) {
			t.Errorf("bad truncated read for limit %d", limit)
		}
	}
	for _, suffix := range []string{"\x00", "\xff", "\xe2\x82"} {
		put(t, dir, "bad", text+suffix)
		_, err := f.ReadText(id, "bad", 1)
		checkErr(t, err, errBinary)
		b, _, err := f.ReadFile(id, "bad", 1)
		checkErr(t, err, ErrTooLarge)
		if b != nil {
			t.Fatal("partial binary download")
		}
		b, name, err := f.ReadFile(id, "bad", 0)
		checkErr(t, err, nil)
		if name != "bad" || string(b) != text+suffix {
			t.Fatal("bad raw download")
		}
	}
}

func TestAtomicWriteAndPatch(t *testing.T) {
	f, id, dir := fixture(t)
	if f.Roots()[0].AccessMode != contract.WorkspaceReadWrite {
		t.Fatal("wrong default mode")
	}
	const name = "sub/a"
	_, err := f.WriteFile(id, name, "data", "", false)
	checkErr(t, err, fs.ErrNotExist)
	res, err := f.WriteFile(id, name, "aaa data", "", true)
	checkErr(t, err, nil)
	if !res.Created || res.Path != name || res.SHA256 != digest("aaa data") || res.SizeBytes != 8 {
		t.Fatal(res)
	}
	before, err := os.Stat(filepath.Join(dir, name))
	checkErr(t, err, nil)
	_, err = f.WriteFile(id, name, "bad", "stale", false)
	checkErr(t, err, ErrConflict)
	_, err = f.PatchFile(id, name, "data", "bad", "stale")
	checkErr(t, err, ErrConflict)
	for _, old := range []string{"", "aa", "missing", "a"} {
		_, err = f.PatchFile(id, name, old, "bad", res.SHA256)
		checkErr(t, err, errMatch)
	}
	patch, err := f.PatchFile(id, name, "data", "file!", res.SHA256)
	checkErr(t, err, nil)
	if patch.Created || patch.SHA256 != digest("aaa file!") || patch.SizeBytes != 9 {
		t.Fatal(patch)
	}
	after, err := os.Stat(filepath.Join(dir, name))
	checkErr(t, err, nil)
	if os.SameFile(before, after) {
		t.Fatal("file modified in place")
	}
	errs := make(chan error, 2)
	for _, content := range []string{"one", "two"} {
		go func() { _, err := f.WriteFile(id, name, content, patch.SHA256, false); errs <- err }()
	}
	a, b := <-errs, <-errs
	if a != nil {
		a, b = b, a
	}
	checkErr(t, a, nil)
	checkErr(t, b, ErrConflict)
	_, err = f.WriteFile(id, name, strings.Repeat("a", maxWrite+1), "", false)
	checkErr(t, err, ErrTooLarge)
	files, err := os.ReadDir(filepath.Join(dir, "sub"))
	checkErr(t, err, nil)
	if len(files) != 1 {
		t.Fatal("temp file left behind")
	}
}

func TestListAndSearchLimits(t *testing.T) {
	f, id, dir := fixture(t)
	for i := 0; i < 510; i++ {
		put(t, dir, fmt.Sprintf("list/f%04d", i), "")
	}
	entries, err := f.ListDir(id, "list")
	checkErr(t, err, nil)
	if len(entries) != maxEntries {
		t.Fatal(len(entries))
	}
	for i := 1; i < len(entries); i++ {
		if entries[i-1].Name >= entries[i].Name {
			t.Fatal("unsorted")
		}
	}
	for _, p := range []string{"search/.git/a", "search/node_modules/a", "search/" + strings.Repeat("d/", 11) + "a", "search/.ssh/a"} {
		put(t, dir, p, "match")
	}
	put(t, dir, "search/binary", "match\x00")
	put(t, dir, "search/real/file", "first\n"+strings.Repeat("match\n", 80))
	for _, n := range []int{1, 0, 999} {
		found, err := f.Search(id, "match", "search", n)
		checkErr(t, err, nil)
		if len(found) != int(bounded(int64(n), maxMatches)) {
			t.Fatal(len(found))
		}
		for i, m := range found {
			if m.Path != "search/real/file" || m.Line != i+2 || m.Text != "match" {
				t.Fatal(m)
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	local := *f
	local.ctx = ctx
	_, err = local.Search(id, "match", "", 1)
	checkErr(t, err, context.Canceled)
}
