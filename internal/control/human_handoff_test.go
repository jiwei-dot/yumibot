package control

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/fsroot"
)

func listTools(t *testing.T, f *fixture, run *run) []string {
	t.Helper()
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	r.Header.Set("Authorization", "Bearer "+run.token())
	w := httptest.NewRecorder()
	f.o.MCPHandler().ServeHTTP(w, r)
	var out struct {
		Result struct{ Tools []struct{ Name string } }
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatal(w.Code, w.Body)
	}
	var names []string
	for _, tool := range out.Result.Tools {
		names = append(names, tool.Name)
	}
	return names
}

const handoffTool = "request_human_handoff"
const handoffArgs = `{"reason":"Sign in","instruction":"Open the browser"}`

func TestHumanHandoffAdmission(t *testing.T) {
	f := setup(false)
	root := f.root(t)
	for _, allow := range []bool{false, true} {
		f.multi.Store(allow)
		if names := listTools(t, f, root); !slices.Equal(names, []string{handoffTool}) {
			t.Fatal(names)
		}
		if w := mcpCall(f.o, root.token(), "delegate_task", `{"task":"bad"}`); w.Code != 403 {
			t.Fatal(w)
		}
	}
	f.multi.Store(false)
	for _, args := range []string{`{}`, `{"reason":" ","instruction":"ok"}`, `{"reason":"test","instruction":"ok","open_desktop":null}`,
		fmt.Sprintf(`{"reason":%q,"instruction":"ok"}`, strings.Repeat("字", 161)), fmt.Sprintf(`{"reason":"why","instruction":%q}`, strings.Repeat("字", 801))} {
		if w := mcpCall(f.o, root.token(), handoffTool, args); !strings.Contains(w.Body.String(), "-32602") {
			t.Fatal(w.Body)
		}
	}
	args := fmt.Sprintf(`{"reason":%q,"instruction":%q}`, strings.Repeat("字", 160), strings.Repeat("界", 800))
	if w := mcpCall(f.o, root.token(), handoffTool, args); w.Code != 200 || !strings.Contains(w.Body.String(), "Conclude") {
		t.Fatal(w)
	}
	if w := mcpCall(f.o, root.token(), handoffTool, handoffArgs); w.Code != 403 {
		t.Fatal("second handoff replaced the first")
	}
	root.output <- "closing"
	receive(t, f.released)
	id := root.spec.TurnID
	events := f.s.events[id]
	terminal := events[len(events)-1]
	if len(events) != 4 || terminal.Status != contract.TurnWaitingForUser || terminal.Handoff == nil || !terminal.Handoff.OpenDesktop || terminal.Handoff.Reason != strings.Repeat("字", 160) || f.o.ActiveRootCount("owner") != 0 {
		t.Fatal(events)
	}
	if _, killed := f.r.killed.Load(id); killed {
		t.Fatal("graceful exit interrupted")
	}
	if _, ok := f.g.revoked.Load(id); !ok {
		t.Fatal("lease retained")
	}
	if w := mcpCall(f.o, root.token(), handoffTool, handoffArgs); w.Code != 403 {
		t.Fatal("stale lease accepted")
	}
}

func TestHumanHandoffGraceAndChildIsolation(t *testing.T) {
	f := setup(true)
	root := f.root(t)
	child := f.child(t, root)
	if names := listTools(t, f, child); len(names) != 5 || slices.Contains(names, handoffTool) {
		t.Fatal(names)
	}
	// Even a mis-scoped C1 child lease cannot request a root handoff.
	v, _ := f.g.issued.Load(child.spec.TurnID)
	lease := v.(contract.LeaseRequest)
	lease.Scopes = append(lease.Scopes, contract.ScopeHumanHandoff)
	f.g.issued.Store(lease.TurnID, lease)
	if w := mcpCall(f.o, child.token(), handoffTool, handoffArgs); w.Code != 403 {
		t.Fatal(w)
	}
	start := time.Now()
	args := fmt.Sprintf(`{"reason":"please","instruction":%q,"open_desktop":false}`, root.token())
	if w := mcpCall(f.o, root.token(), handoffTool, args); w.Code != 200 || !strings.Contains(w.Body.String(), `"accepted":true`) {
		t.Fatal(w)
	}
	if time.Since(start) > time.Second {
		t.Fatal("acknowledgement waited for cleanup")
	}
	receive(t, f.released)
	id := root.spec.TurnID
	if _, ok := f.r.killed.Load(id); !ok || time.Since(start) < time.Second {
		t.Fatal("grace period or tree kill missing")
	}
	if f.s.turns[child.spec.TurnID].Status != contract.TurnCanceled || f.o.ActiveRootCount("owner") != 0 {
		t.Fatal(f.s.turns)
	}
	events := f.s.events[id]
	if len(events) != 2 || events[1].Status != contract.TurnWaitingForUser || events[1].Handoff == nil || events[1].Handoff.OpenDesktop || events[1].Handoff.Instruction != "[redacted]" {
		t.Fatal(events)
	}
}

func TestRootWorkspaceOverlap(t *testing.T) {
	f := setup(false)
	dir := t.TempDir()
	f.o.cfg.Workspace = func(string) (*fsroot.Root, error) { return fsroot.Open(dir) }
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("report"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a := f.root(t)
	write("one.pdf")
	b := f.root(t)
	write("two.pdf")
	for _, r := range []*run{b, a} {
		r.output <- "done"
		receive(t, f.released)
	}
	for _, r := range []*run{a, b} {
		for _, e := range f.s.events[r.spec.TurnID] {
			if len(e.Deliverables) != 0 {
				t.Fatal(e)
			}
		}
	}
	f.r.onStart = func(contract.RunSpec) { write("three.pdf") }
	c := f.root(t)
	c.output <- "done"
	receive(t, f.released)
	events := f.s.events[c.spec.TurnID]
	got := events[len(events)-1].Deliverables
	if len(got) != 1 || got[0].Path != "three.pdf" || got[0].Kind != "pdf" {
		t.Fatal(got)
	}
}
