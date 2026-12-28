package fsroot

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSnapshotConfinedAndBounded(t *testing.T) {
	dir := t.TempDir()
	r := workspace(t, dir)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{".git/data", ".uploads/photo.png", "sub/.hidden", "node_modules/dependency", "sub/__pycache__/x", strings.Repeat("d/", 12) + "deep", "a.txt", "sub/b.PnG"} {
		full := filepath.Join(dir, name)
		must(os.MkdirAll(filepath.Dir(full), 0700))
		must(os.WriteFile(full, []byte("initial"), 0600))
	}
	must(os.Symlink("sub", filepath.Join(dir, "linked")))
	must(os.Symlink("a.txt", filepath.Join(dir, "link")))
	must(syscall.Mkfifo(filepath.Join(dir, "pipe"), 0600))
	socket, err := net.Listen("unix", filepath.Join(dir, "socket"))
	must(err)
	defer socket.Close()
	before, err := r.Snapshot(t.Context())
	must(err)
	if len(before) != 2 || before["a.txt"].Size != 7 || before["sub/b.PnG"].Inode == 0 || before["a.txt"].MtimeNS == 0 {
		t.Fatal(before)
	}
	must(os.WriteFile(filepath.Join(dir, "sub/b.PnG"), []byte("edited"), 0600))
	must(os.WriteFile(filepath.Join(dir, "new.md"), nil, 0600))
	after, err := r.Snapshot(t.Context())
	must(err)
	got := before.Deliverables(after)
	if len(got) != 2 || got[0].Path != "new.md" || got[0].Kind != "markdown" || got[1].Path != "sub/b.PnG" || got[1].Name != "b.PnG" || got[1].Kind != "image" || got[1].SizeBytes != 6 {
		t.Fatal(got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if files, err := r.Snapshot(ctx); files != nil || !errors.Is(err, context.Canceled) {
		t.Fatal(files, err)
	}
	fd, err := r.directory(".", false)
	must(err)
	defer fd.Close()
	remaining := 1
	if (Snapshot{}).walk(t.Context(), fd, "", 12, &remaining) == nil {
		t.Fatal("entry budget ignored")
	}
}

func TestDeliverableDiff(t *testing.T) {
	before := Snapshot{"a": {Inode: 1}, "b": {MtimeNS: 1}, "deleted": {}}
	after := Snapshot{"a": {Inode: 2}, "b": {MtimeNS: 2}}
	for i := range 40 {
		after[fmt.Sprintf("file%02d", i)] = FileStamp{}
	}
	got := before.Deliverables(after)
	if len(got) != 24 || got[0].Path != "a" || got[1].Path != "b" || got[23].Path != "file21" || len(Snapshot(nil).Deliverables(after)) != 0 {
		t.Fatal(got)
	}
	for ext, want := range map[string]string{".mp4": "video", ".WAV": "audio", ".pdf": "pdf", ".html": "html", ".go": "code", ".dat": "file"} {
		if fileKind("report"+ext) != want {
			t.Error(ext)
		}
	}
}

func TestSnapshotScopedToWorkspace(t *testing.T) {
	dir := t.TempDir()
	legacy := workspace(t, dir)
	project, err := EnsureSubdir(dir, WorkspacesDir+"/one")
	if err != nil {
		t.Fatal(err)
	}
	defer project.Close()
	for _, name := range []string{"legacy.txt", ".workspaces/one/docs/report.md", ".workspaces/two/other.txt"} {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../two", filepath.Join(dir, WorkspacesDir, "one", "link")); err != nil {
		t.Fatal(err)
	}
	for root, name := range map[*Root]string{legacy: "legacy.txt", project: "docs/report.md"} {
		for range 2 {
			files, err := root.Snapshot(t.Context())
			if err != nil || len(files) != 1 || files[name].Size != 4 {
				t.Fatalf("snapshot for %s: %v, %v", name, files, err)
			}
		}
	}
}
