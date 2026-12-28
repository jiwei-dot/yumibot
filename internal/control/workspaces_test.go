package control

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/fsroot"
)

type workspaceFixture struct {
	*memoryStore
	contract.LocalBridge
	ref     contract.WorkspaceRef
	mode    contract.WorkspaceAccessMode
	owner   string
	offline bool
	calls   []string
}

func (b *workspaceFixture) ThreadWorkspace(context.Context, string, string) (*contract.WorkspaceRef, error) {
	return &b.ref, nil
}
func (b *workspaceFixture) GetCloudWorkspace(context.Context, string, string) (contract.CloudWorkspace, error) {
	return contract.CloudWorkspace{ID: "ws", DirName: "project", UserID: b.owner}, nil
}
func (b *workspaceFixture) GetLocalDevice(context.Context, string, string) (contract.LocalDevice, error) {
	return contract.LocalDevice{ID: "dev", UserID: b.owner, Name: "Laptop"}, nil
}
func (b *workspaceFixture) DeviceOnline(user, device string) (bool, []contract.LocalRoot) {
	return !b.offline && user == "owner" && device == "dev", []contract.LocalRoot{{ID: "project", Name: "Demo", AccessMode: b.mode}}
}
func (b *workspaceFixture) record(user, device, root, path string, params ...any) {
	b.calls = append(b.calls, fmt.Sprint(user, "/", device, "/", root, "/", path, " ", fmt.Sprint(params...)))
}
func (b *workspaceFixture) ListDir(_ context.Context, u, d, r, p string) ([]contract.LocalEntry, error) {
	b.record(u, d, r, p, "list")
	return []contract.LocalEntry{{Name: "note"}}, nil
}
func (b *workspaceFixture) ReadText(_ context.Context, u, d, r, p string, n int) (contract.LocalReadResult, error) {
	b.record(u, d, r, p, n)
	return contract.LocalReadResult{Content: "text"}, nil
}
func (b *workspaceFixture) Search(_ context.Context, u, d, r, q, p string, n int) ([]contract.LocalSearchMatch, error) {
	b.record(u, d, r, p, q, " ", n)
	return []contract.LocalSearchMatch{{Text: q}}, nil
}
func (b *workspaceFixture) WriteFile(_ context.Context, u, d, r, p, c, hash string, dirs bool) (contract.LocalWriteResult, error) {
	b.record(u, d, r, p, c, " ", hash, " ", dirs)
	return contract.LocalWriteResult{Created: true}, nil
}
func (b *workspaceFixture) PatchFile(_ context.Context, u, d, r, p, old, replacement, hash string) (contract.LocalWriteResult, error) {
	b.record(u, d, r, p, old, " ", replacement, " ", hash)
	return contract.LocalWriteResult{SHA256: "updated"}, nil
}
func (b *workspaceFixture) Mkdir(_ context.Context, u, d, r, p string) error {
	b.record(u, d, r, p, "mkdir")
	return nil
}

func localFixture(t *testing.T, multi bool) (*fixture, *workspaceFixture) {
	f := setup(multi)
	b := &workspaceFixture{memoryStore: f.s, ref: contract.WorkspaceRef{Kind: contract.WorkspaceLocal, DeviceID: "dev", RootID: "project"}, owner: "owner", mode: contract.WorkspaceReadWrite}
	f.o.cfg.Store = b
	f.o.SetLocalBridge(b)
	f.o.cfg.Workspace = func(string) (*fsroot.Root, error) { t.Fatal("unexpected cloud snapshot"); return nil, nil }
	t.Cleanup(func() {
		if err := f.o.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return f, b
}

func TestLocalMCPWithoutDelegation(t *testing.T) {
	f, b := localFixture(t, false)
	run := f.root(t)
	if !run.spec.Ephemeral || !strings.Contains(run.spec.Stdin, "Demo") || !strings.Contains(run.spec.Stdin, "local_write") {
		t.Fatal(run.spec)
	}
	names := listTools(t, f, run)
	if len(names) != 7 || slices.Contains(names, "delegate_task") {
		t.Fatal(names)
	}
	for _, tc := range []struct{ name, args, want, result string }{
		{"local_list", `{}`, ". list", "note"},
		{"local_read", `{"path":"note","max_bytes":123}`, "note 123", "text"},
		{"local_search", `{"query":"find","path":"src","max_results":4}`, "src find 4", "matches"},
		{"local_write", `{"path":"dir/note","content":"hello","expected_sha256":"previous","create_dirs":true}`, "dir/note hello previous true", "created"},
		{"local_patch", `{"path":"note","old_text":"hello","new_text":"bye","expected_sha256":"original"}`, "note hello bye original", "updated"},
		{"local_mkdir", `{"path":"new"}`, "new mkdir", "new"},
	} {
		if !slices.Contains(names, tc.name) {
			t.Fatal(names)
		}
		w := mcpCall(f.o, run.token(), tc.name, tc.args)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "structuredContent") || !strings.Contains(w.Body.String(), tc.result) || b.calls[len(b.calls)-1] != "owner/dev/project/"+tc.want {
			t.Fatal(tc, w.Body, b.calls)
		}
	}
	for _, args := range []string{`{"path":"../secret"}`, `{"device_id":"other","root_id":"other","path":"note"}`, `{"path":"/etc"}`} {
		if w := mcpCall(f.o, run.token(), "local_read", args); !strings.Contains(w.Body.String(), "-32602") {
			t.Fatal(w.Code, w.Body)
		}
	}
	b.mode = contract.WorkspaceReadOnly
	if w := mcpCall(f.o, run.token(), "local_mkdir", `{"path":"again"}`); w.Code != 403 {
		t.Fatal(w.Code)
	}
	for _, test := range []string{"offline", "other", "revoked lease"} {
		switch test {
		case "offline":
			b.offline = true
		case "other":
			b.offline = false
			b.owner = "other"
		case "revoked lease":
			b.owner = "owner"
			if err := f.o.CancelTurn("owner", run.spec.TurnID); err != nil {
				t.Fatal(err)
			}
		}
		if w := mcpCall(f.o, run.token(), "local_list", `{}`); w.Code != 403 {
			t.Fatal(test, w.Code, w.Body)
		}
	}
	if len(b.calls) != 6 {
		t.Fatal(b.calls)
	}
}

func TestLocalMCPReadOnlyAndChild(t *testing.T) {
	f, b := localFixture(t, true)
	b.mode = contract.WorkspaceReadOnly
	run := f.root(t)
	child := f.child(t, run)
	if !child.spec.Ephemeral {
		t.Fatal(child.spec)
	}
	for _, name := range listTools(t, f, child) {
		if strings.HasPrefix(name, "local_") {
			t.Fatal(name)
		}
	}
	if w := mcpCall(f.o, child.token(), "local_list", `{}`); w.Code != 403 {
		t.Fatal(w.Code)
	}
	b.mode = contract.WorkspaceReadWrite
	names := listTools(t, f, run)
	if !slices.Contains(names, "local_read") || strings.Contains(run.spec.Stdin, "local_write") {
		t.Fatal(names, run.spec)
	}
	for _, name := range []string{"local_write", "local_patch", "local_mkdir"} {
		if slices.Contains(names, name) || mcpCall(f.o, run.token(), name, `{}`).Code != 403 {
			t.Fatal(name)
		}
	}
	if len(b.calls) != 0 {
		t.Fatal(b.calls)
	}
}

func TestWorkspaceAdmission(t *testing.T) {
	f, b := localFixture(t, false)
	start := func(want error) {
		t.Helper()
		if _, err := f.o.StartRootTurn(t.Context(), rootRequest()); !errors.Is(err, want) {
			t.Fatal(err, want)
		}
	}
	f.o.SetLocalBridge(nil)
	start(ErrDeviceOffline)
	f.o.SetLocalBridge(b)
	b.ref.RootID = "missing"
	start(ErrDeviceOffline)
	b.ref.RootID = "project"
	b.owner = "other"
	start(ErrForbidden)
	b.owner = "owner"
	f.o.cfg.Resolve = func(contract.EngineKind, string) (contract.EngineRunner, string, error) {
		return fakeEngine{contract.EngineAntigravity}, "", nil
	}
	start(ErrWorkspaceEngine)
	b.ref = contract.WorkspaceRef{Kind: contract.WorkspaceCloud, ID: "ws"}
	start(ErrWorkspaceEngine)
	b.ref = contract.WorkspaceRef{Kind: contract.WorkspaceNone}
	run := f.root(t)
	if !run.spec.Ephemeral || run.spec.WorkDir != "" || !slices.Equal(listTools(t, f, run), []string{handoffTool}) {
		t.Fatal(run.spec)
	}
}
