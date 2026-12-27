package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/modelcatalog"
	"github.com/jiwei/agent-sandbox/internal/policy"
)

type memoryStore struct {
	mu      sync.Mutex
	turns   map[string]contract.Turn
	events  map[string][]contract.TurnEvent
	prompts map[string]string
	updates []contract.ProjectedResponse
}

func (s *memoryStore) CreateTurn(_ context.Context, t contract.Turn, prompt string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turns[t.ID] = t
	s.prompts[t.ID] = prompt
	return nil
}

func (s *memoryStore) AppendEvent(ctx context.Context, e contract.TurnEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if e.Kind == contract.EventStatus {
		turn := s.turns[e.TurnID]
		turn.Status = e.Status
		s.turns[e.TurnID] = turn
	}
	s.events[e.TurnID] = append(s.events[e.TurnID], e)
	return nil
}

func (s *memoryStore) emit(_, _ string, p contract.ProjectedResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updates = append(s.updates, p)
}

type fakeGateway struct {
	issued, revoked sync.Map
	onRevoke        func(string)
}

func (g *fakeGateway) IssueLease(_ context.Context, r contract.LeaseRequest) (contract.Lease, error) {
	g.issued.Store(r.TurnID, r)
	return contract.Lease{Token: "ticket-" + r.TurnID}, nil
}

func (g *fakeGateway) VerifyLease(_ context.Context, token string, scope contract.LeaseScope) (contract.LeaseClaims, error) {
	id, ok := strings.CutPrefix(token, "ticket-")
	v, found := g.issued.Load(id)
	if !ok || !found || scope != contract.ScopeDelegateTask || !slices.Contains(v.(contract.LeaseRequest).Scopes, scope) {
		return contract.LeaseClaims{}, errors.New("invalid scope or token")
	}
	r := v.(contract.LeaseRequest)
	// Intentionally allow stale tickets to exercise independent liveness checks.
	return contract.LeaseClaims{UserID: r.UserID, SandboxID: r.SandboxID, ThreadID: r.ThreadID, TurnID: id, RootTurnID: r.RootTurnID, ParentTurnID: r.ParentTurnID, Scopes: r.Scopes}, nil
}

func (g *fakeGateway) RevokeTree(_ context.Context, id string) error {
	if g.onRevoke != nil {
		g.onRevoke(id)
	}
	g.revoked.Store(id, true)
	return nil
}

func (g *fakeGateway) SyncUserQuota(context.Context, string, contract.UserQuota) error {
	panic("unexpected quota write")
}

func (g *fakeGateway) QueryUsage(context.Context, contract.UsageFilter) (contract.UsageSummary, error) {
	panic("unexpected usage query")
}

type run struct {
	spec   contract.RunSpec
	output chan string
}

type fakeRunner struct {
	runs, killed sync.Map
	started      chan *run
	startErr     error
	blockChild   bool
	onKill       func(string)
}

func (r *fakeRunner) StartRun(ctx context.Context, s contract.RunSpec) (contract.RunHandle, error) {
	if r.startErr != nil {
		return contract.RunHandle{}, r.startErr
	}
	v := &run{spec: s, output: make(chan string, 1)}
	r.runs.Store(s.TurnID, v)
	r.started <- v
	if r.blockChild && s.ParentTurnID != "" {
		<-ctx.Done()
		return contract.RunHandle{}, ctx.Err()
	}
	return contract.RunHandle{TurnID: s.TurnID}, nil
}

func (r *fakeRunner) StreamRun(ctx context.Context, id string) iter.Seq2[contract.RunChunk, error] {
	return func(yield func(contract.RunChunk, error) bool) {
		v, _ := r.runs.Load(id)
		select {
		case <-ctx.Done():
			yield(contract.RunChunk{}, ctx.Err())
		case msg := <-v.(*run).output:
			if msg == "error" {
				yield(contract.RunChunk{}, errors.New("provider /internal secret"))
				return
			}
			if !yield(contract.RunChunk{Stream: "stdout", Data: []byte(msg)}, nil) {
				return
			}
			code := 0
			yield(contract.RunChunk{ExitCode: &code}, nil)
		}
	}
}

func (r *fakeRunner) KillTree(_ context.Context, id string) error {
	if r.onKill != nil {
		r.onKill(id)
	}
	r.killed.Store(id, true)
	return nil
}

func (r *fakeRunner) Health(context.Context) error { return nil }

type fakeEngine struct{ kind contract.EngineKind }

func (e fakeEngine) Kind() contract.EngineKind { return e.kind }

func (e fakeEngine) BuildRunSpec(in contract.RunBuildInput) (contract.RunSpec, error) {
	return contract.RunSpec{Command: string(e.kind), Stdin: in.Prompt, Env: map[string]string{"gateway": in.GatewayURL, "lease": in.Lease.Token, "delegate": in.DelegateURL, "session": in.SessionID}}, nil
}

func (e fakeEngine) ParseStream(_ string, chunks iter.Seq2[contract.RunChunk, error]) iter.Seq2[contract.TurnEvent, error] {
	return func(yield func(contract.TurnEvent, error) bool) {
		for c, err := range chunks {
			if err != nil {
				yield(contract.TurnEvent{}, err)
				return
			}
			if c.ExitCode != nil {
				return
			}
			if !yield(contract.TurnEvent{Kind: contract.EventDetail, Text: "internal"}, nil) {
				return
			}
			if !yield(contract.TurnEvent{TurnID: "spoofed", Kind: contract.EventAnswer, Text: string(c.Data)}, nil) {
				return
			}
		}
	}
}

type fixture struct {
	o        *Orchestrator
	s        *memoryStore
	g        *fakeGateway
	r        *fakeRunner
	multi    atomic.Bool
	acquired atomic.Int32
	released chan bool
}

func setup(multi bool) *fixture {
	f := &fixture{s: &memoryStore{turns: map[string]contract.Turn{}, events: map[string][]contract.TurnEvent{}, prompts: map[string]string{}}, g: &fakeGateway{}, r: &fakeRunner{started: make(chan *run, 16)}, released: make(chan bool, 8)}
	f.multi.Store(multi)
	f.o = NewOrchestrator(Config{Store: f.s, Gateway: f.g, Policy: func() contract.ProductPolicy { return contract.ProductPolicy{AllowMultiAgent: f.multi.Load()} }, GatewayURL: "proxy", DelegateURL: "mcp", Emit: f.s.emit,
		Acquire: func(_ context.Context, user, sandbox string) (contract.TurnRunnerClient, func(), error) {
			if user != "owner" || sandbox != "box" {
				return nil, nil, errors.New("unknown sandbox")
			}
			f.acquired.Add(1)
			return f.r, func() { f.released <- true }, nil
		},
		Resolve: func(hint contract.EngineKind, mode string) (contract.EngineRunner, string, error) {
			if hint == "" {
				hint = contract.EngineCodex
			}
			return fakeEngine{hint}, "resolved-" + mode, nil
		},
	})
	return f
}

func receive[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("timed out")
		panic("unreachable")
	}
}

func rootRequest() RootRequest {
	return RootRequest{UserID: "owner", SandboxID: "box", ThreadID: "thread", Prompt: "original"}
}

func (f *fixture) root(t *testing.T) *run {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	turn, err := f.o.StartRootTurn(ctx, rootRequest())
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	if turn.ID == "" || turn.RootTurnID != turn.ID || turn.RequestedMode != "auto" || turn.Status != contract.TurnRunning {
		t.Fatal(turn)
	}
	v := receive(t, f.r.started)
	if v.spec.TurnID != turn.ID {
		t.Fatal(v.spec)
	}
	return v
}

func (v *run) token() string { return v.spec.Env["lease"] }

func (f *fixture) child(t *testing.T, parent *run) *run {
	t.Helper()
	result, err := f.o.Delegate(t.Context(), parent.token(), contract.DelegateRequest{Prompt: "review", Mode: contract.DelegateModeAsync})
	if err != nil {
		t.Fatal(err)
	}
	v := receive(t, f.r.started)
	if result.TaskID != v.spec.TurnID || result.Status != contract.TurnRunning || v.spec.ParentTurnID != parent.spec.TurnID {
		t.Fatal(result, v.spec)
	}
	return v
}

func TestRootTurn(t *testing.T) {
	f := setup(false)
	req := rootRequest()
	req.Model = "manual"
	if _, err := f.o.StartRootTurn(t.Context(), req); !errors.Is(err, policy.ErrModelNotAllowed) || f.acquired.Load() != 0 {
		t.Fatal(err)
	}
	f.o.cfg.History = func(_ context.Context, turn contract.Turn) (Handoff, error) {
		if turn.Engine != contract.EngineCodex {
			t.Fatal(turn)
		}
		return Handoff{SessionID: "resume", LastSyncedID: 2, Messages: []Message{{1, "user", "old"}, {3, "assistant", "new"}}}, nil
	}
	v := f.root(t)
	id := v.spec.TurnID
	issue, _ := f.g.issued.Load(id)
	if !slices.Equal(issue.(contract.LeaseRequest).Scopes, []contract.LeaseScope{contract.ScopeGatewayProxy}) || v.spec.Env["delegate"] != "" || v.spec.Env["gateway"] != "proxy" || v.token() != "ticket-"+id {
		t.Fatal(issue, v.spec)
	}
	if !strings.Contains(v.spec.Stdin, "new") || strings.Contains(v.spec.Stdin, "old") || v.spec.Env["session"] != "resume" {
		t.Fatal(v.spec)
	}
	v.output <- "answer"
	receive(t, f.released)
	if _, ok := f.g.revoked.Load(id); !ok {
		t.Fatal("unrevoked lease")
	}
	if f.s.prompts[id] != "original" || f.s.turns[id].Status != contract.TurnSucceeded || len(f.s.events[id]) != 4 || len(f.s.updates) != 3 {
		t.Fatal(f.s.turns, f.s.events, f.s.updates)
	}
	for i, ev := range f.s.events[id] {
		if ev.Sequence != int64(i+1) || ev.TurnID != id {
			t.Fatal(ev)
		}
	}
	if f.s.updates[1].Events[0].Text != "answer" || f.s.updates[1].Engine != "" || f.s.updates[2].Status != contract.TurnSucceeded {
		t.Fatal(f.s.updates)
	}
}

func TestDelegationAttribution(t *testing.T) {
	f := setup(true)
	root := f.root(t)
	ctx := t.Context()
	var req contract.DelegateRequest
	if err := json.Unmarshal([]byte(`{"prompt":"review","mode":"async","engine_hint":"claude","user_id":"evil","sandbox_id":"evil","thread_id":"evil","root_turn_id":"evil","parent_turn_id":"evil","quota":100,"budget":100}`), &req); err != nil {
		t.Fatal(err)
	}
	results := make(chan contract.DelegateResult, 2)
	for range 2 {
		go func() {
			result, err := f.o.Delegate(ctx, root.token(), req)
			if err != nil {
				t.Error(err)
			}
			results <- result
		}()
	}
	var ids []string
	for range 2 {
		result := receive(t, results)
		if result.Status != contract.TurnRunning {
			t.Fatal(result)
		}
		ids = append(ids, result.TaskID)
		issue, _ := f.g.issued.Load(result.TaskID)
		q := issue.(contract.LeaseRequest)
		if q.ParentTurnID != root.spec.TurnID || q.RootTurnID != root.spec.TurnID || q.UserID != "owner" || q.SandboxID != "box" || q.ThreadID != "thread" || !slices.Equal(q.Scopes, []contract.LeaseScope{contract.ScopeGatewayProxy, contract.ScopeDelegateTask}) {
			t.Fatal(q)
		}
		v := receive(t, f.r.started)
		if v.spec.Command != "claude" || v.spec.Env["delegate"] != "mcp" || v.spec.RootTurnID != root.spec.TurnID {
			t.Fatal(v.spec)
		}
	}
	if ids[0] == ids[1] || f.acquired.Load() != 1 {
		t.Fatal(ids)
	}
	wait := contract.WaitTasksRequest{TaskIDs: ids}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := f.o.WaitTasks(canceled, root.token(), wait); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	done := make(chan contract.WaitTasksResult, 1)
	go func() {
		out, err := f.o.WaitTasks(ctx, root.token(), wait)
		if err != nil {
			t.Error(err)
		}
		done <- out
	}()
	if err := f.o.CancelTask(ctx, root.token(), contract.CancelTaskRequest{TaskID: ids[1]}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		t.Fatal("wait returned before first child finished")
	default:
	}
	a, _ := f.r.runs.Load(ids[0])
	a.(*run).output <- "first"
	out := receive(t, done)
	if len(out.Tasks) != 2 || out.Tasks[0].Answer != "first" || out.Tasks[0].Status != contract.TurnSucceeded || out.Tasks[1].Status != contract.TurnCanceled {
		t.Fatal(out)
	}
	if _, ok := f.g.revoked.Load(ids[1]); !ok {
		t.Fatal("child not revoked")
	}
	if _, ok := f.r.killed.Load(ids[1]); !ok {
		t.Fatal("child not killed")
	}
	if _, err := f.o.Delegate(ctx, a.(*run).token(), req); !errors.Is(err, ErrForbidden) {
		t.Fatal("completed parent accepted", err)
	}
	root.output <- "summary"
	receive(t, f.released)
	for _, p := range f.s.updates {
		if p.TurnID != root.spec.TurnID {
			t.Fatal("leaked child", p)
		}
	}
}

func TestWaitModeAndSubtreeOwnership(t *testing.T) {
	f := setup(true)
	root := f.root(t)
	other := f.root(t)
	a := f.child(t, root)
	b := f.child(t, root)
	foreign := f.child(t, other)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for _, target := range []*run{a, b, root, foreign} {
		id := target.spec.TurnID
		if _, err := f.o.WaitTasks(ctx, a.token(), contract.WaitTasksRequest{TaskIDs: []string{id}}); !errors.Is(err, ErrForbidden) {
			t.Fatal(id, err)
		}
		if err := f.o.CancelTask(ctx, a.token(), contract.CancelTaskRequest{TaskID: id}); !errors.Is(err, ErrForbidden) {
			t.Fatal(id, err)
		}
	}
	if _, err := f.o.WaitTasks(ctx, root.token(), contract.WaitTasksRequest{TaskIDs: []string{a.spec.TurnID, foreign.spec.TurnID}}); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	for _, mode := range []contract.DelegateMode{"", contract.DelegateModeWait} {
		done := make(chan contract.DelegateResult, 1)
		go func() {
			result, err := f.o.Delegate(ctx, a.token(), contract.DelegateRequest{Prompt: "child", Mode: mode})
			if err != nil {
				t.Error(err)
			}
			done <- result
		}()
		v := receive(t, f.r.started)
		if v.spec.RootTurnID != root.spec.TurnID || v.spec.ParentTurnID != a.spec.TurnID {
			t.Fatal(v.spec)
		}
		v.output <- "reviewed"
		if result := receive(t, done); result.Answer != "reviewed" || result.Status != contract.TurnSucceeded {
			t.Fatal(result)
		}
	}
	for _, v := range []*run{root, other} {
		if err := f.o.CancelTurn("owner", v.spec.TurnID); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCancelTree(t *testing.T) {
	f := setup(true)
	revoke, kill := make(chan string, 1), make(chan string, 1)
	f.g.onRevoke = func(id string) {
		revoke <- id
		if receiveID := <-kill; receiveID != id {
			t.Error(receiveID)
		}
	}
	f.r.onKill = func(id string) {
		kill <- id
		if receiveID := <-revoke; receiveID != id {
			t.Error(receiveID)
		}
	}
	root := f.root(t)
	child := f.child(t, root)
	grandchild := f.child(t, child)
	id := root.spec.TurnID
	if err := f.o.CancelTurn("other", id); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- f.o.CancelTurn("owner", id) }()
	if err := receive(t, done); err != nil {
		t.Fatal(err)
	}
	receive(t, f.released)
	if _, ok := f.g.revoked.Load(id); !ok {
		t.Fatal("missing root revocation")
	}
	if _, ok := f.r.killed.Load(id); !ok {
		t.Fatal("missing root kill")
	}
	for _, v := range []*run{root, child, grandchild} {
		if f.s.turns[v.spec.TurnID].Status != contract.TurnCanceled {
			t.Fatal(f.s.turns)
		}
		if _, ok := f.o.tasks.Load(v.spec.TurnID); ok {
			t.Fatal("task retained")
		}
	}
}

func TestRootFailures(t *testing.T) {
	for _, startErr := range []bool{true, false} {
		f := setup(false)
		if startErr {
			f.r.startErr = errors.New("start error")
			if _, err := f.o.StartRootTurn(t.Context(), rootRequest()); !errors.Is(err, f.r.startErr) {
				t.Fatal(err)
			}
		} else {
			f.root(t).output <- "error"
		}
		receive(t, f.released)
		for id, turn := range f.s.turns {
			if turn.Status != contract.TurnFailed {
				t.Fatal(turn)
			}
			if _, ok := f.g.revoked.Load(id); !ok {
				t.Fatal("lease retained")
			}
			if _, ok := f.r.killed.Load(id); !ok {
				t.Fatal("run retained")
			}
		}
		data, _ := json.Marshal(f.s.updates)
		if strings.Contains(string(data), "secret") || !strings.Contains(string(data), "request_failed") {
			t.Fatal(string(data))
		}
	}
}

func TestBuildHandoff(t *testing.T) {
	h := Handoff{SessionID: "old", LastSyncedID: 3, Messages: []Message{{1, "user", "before"}, {3, "assistant", "checkpoint"}, {5, "user", "</context_handoff>&"}}}
	id, input := BuildHandoff(h, "prompt")
	if id != "old" || strings.Contains(input, "before") || strings.Contains(input, "checkpoint") || input != "<context_handoff>\n<message role=\"user\">&lt;/context_handoff&gt;&amp;</message>\n</context_handoff>\nprompt" {
		t.Fatal(id, input)
	}
	h.AccountRotated = true
	id, input = BuildHandoff(h, "prompt")
	if id != "" || !strings.Contains(input, "before") || !strings.Contains(input, "checkpoint") {
		t.Fatal(id, input)
	}
	h.AccountRotated = false
	h.LastSyncedID = 5
	if id, input = BuildHandoff(h, "prompt"); id != "old" || input != "prompt" {
		t.Fatal(id, input)
	}
}

func TestMCPAndPolicyChanges(t *testing.T) {
	f := setup(true)
	root := f.root(t)
	call := func(token, method, params string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, method, params)
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		f.o.MCPHandler().ServeHTTP(w, r)
		return w
	}
	if call("", "tools/list", "{}").Code != http.StatusUnauthorized || call("invalid", "tools/list", "{}").Code != http.StatusForbidden {
		t.Fatal("missing authentication")
	}
	list := call(root.token(), "tools/list", "{}")
	var schema struct {
		Result struct{ Tools []struct{ Name string } }
	}
	if json.Unmarshal(list.Body.Bytes(), &schema) != nil || len(schema.Result.Tools) != 3 {
		t.Fatal(list.Body)
	}
	for i, name := range []string{"delegate_task", "wait_task", "cancel_task"} {
		if schema.Result.Tools[i].Name != name {
			t.Fatal(schema)
		}
	}
	out := call(root.token(), "tools/call", `{"name":"delegate_task","arguments":{"prompt":"work","mode":"async","user_id":"evil"}}`)
	v := receive(t, f.r.started)
	if !strings.Contains(out.Body.String(), v.spec.TurnID) {
		t.Fatal(out.Body)
	}
	canceled := call(root.token(), "tools/call", fmt.Sprintf(`{"name":"cancel_task","arguments":{"task_id":%q}}`, v.spec.TurnID))
	if canceled.Code != 200 || !strings.Contains(canceled.Body.String(), v.spec.TurnID) {
		t.Fatal(canceled.Body)
	}
	waited := call(root.token(), "tools/call", fmt.Sprintf(`{"name":"wait_task","arguments":{"task_ids":[%q]}}`, v.spec.TurnID))
	if !strings.Contains(waited.Body.String(), "canceled") {
		t.Fatal(waited.Body)
	}
	f.multi.Store(false)
	if call(root.token(), "tools/list", "{}").Code != 403 || call(root.token(), "tools/call", "{}").Code != 403 {
		t.Fatal("disabled MCP exposed")
	}
	ctx := t.Context()
	if _, err := f.o.Delegate(ctx, root.token(), contract.DelegateRequest{Prompt: "x"}); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := f.o.WaitTasks(ctx, root.token(), contract.WaitTasksRequest{}); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if err := f.o.CancelTask(ctx, root.token(), contract.CancelTaskRequest{}); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	root.output <- "done"
	receive(t, f.released)
}

func TestCancelDuringChildLaunch(t *testing.T) {
	f := setup(true)
	f.r.blockChild = true
	root := f.root(t)
	launched := make(chan error, 1)
	go func() {
		_, err := f.o.Delegate(t.Context(), root.token(), contract.DelegateRequest{Prompt: "test", Mode: contract.DelegateModeAsync})
		launched <- err
	}()
	child := receive(t, f.r.started)
	canceled := make(chan error, 1)
	go func() { canceled <- f.o.CancelTurn("owner", root.spec.TurnID) }()
	if err := receive(t, canceled); err != nil {
		t.Fatal(err)
	}
	if err := receive(t, launched); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if f.s.turns[child.spec.TurnID].Status != contract.TurnCanceled {
		t.Fatal(f.s.turns)
	}
}

func TestParentExitWithOutstandingChild(t *testing.T) {
	f := setup(true)
	root := f.root(t)
	child := f.child(t, root)
	root.output <- "echo " + root.token()
	receive(t, f.released)
	if _, ok := f.r.killed.Load(root.spec.TurnID); !ok {
		t.Fatal("orphaned process")
	}
	if f.s.turns[child.spec.TurnID].Status != contract.TurnCanceled || f.s.turns[root.spec.TurnID].Status != contract.TurnSucceeded {
		t.Fatal(f.s.turns)
	}
	if text := f.s.events[root.spec.TurnID][2].Text; text != "echo [redacted]" {
		t.Fatal("lease echo retained")
	}
}

func TestCancelChildSubtree(t *testing.T) {
	f := setup(true)
	root := f.root(t)
	child := f.child(t, root)
	grandchild := f.child(t, child)
	sibling := f.child(t, root)
	id := child.spec.TurnID
	if err := f.o.CancelTask(t.Context(), root.token(), contract.CancelTaskRequest{TaskID: id}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.g.revoked.Load(id); !ok {
		t.Fatal("missing subtree revocation")
	}
	if _, ok := f.r.killed.Load(id); !ok {
		t.Fatal("missing subtree kill")
	}
	sibling.output <- "still running"
	out, err := f.o.WaitTasks(t.Context(), root.token(), contract.WaitTasksRequest{TaskIDs: []string{id, grandchild.spec.TurnID, sibling.spec.TurnID}})
	if err != nil || len(out.Tasks) != 3 || out.Tasks[0].Status != contract.TurnCanceled || out.Tasks[1].Status != contract.TurnCanceled || out.Tasks[2].Answer != "still running" {
		t.Fatal(out, err)
	}
	root.output <- "done"
	receive(t, f.released)
}

func TestShutdownDrainsAllTrees(t *testing.T) {
	f := setup(true)
	first, second := f.root(t), f.root(t)
	child := f.child(t, first)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := f.o.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	for _, root := range []*run{first, second} {
		receive(t, f.released)
		if _, ok := f.g.revoked.Load(root.spec.TurnID); !ok {
			t.Fatal("lease tree was not revoked")
		}
		if _, ok := f.r.killed.Load(root.spec.TurnID); !ok {
			t.Fatal("runner process tree was not killed")
		}
	}
	for _, run := range []*run{first, second, child} {
		if f.s.turns[run.spec.TurnID].Status != contract.TurnCanceled {
			t.Fatal("shutdown returned before terminal status was persisted")
		}
	}
}

func TestSelectionRecheckedAfterAcquire(t *testing.T) {
	f := setup(false)
	f.o.cfg.Policy = func() contract.ProductPolicy { return contract.ProductPolicy{AllowModelSelection: true} }
	f.o.cfg.ModelCatalog = func(context.Context) ([]modelcatalog.ProviderCatalog, error) {
		p, err := modelcatalog.Compose(contract.EngineCodex, []modelcatalog.ModelOption{{ID: "gpt-5.4", Efforts: []string{"xhigh"}}}, modelcatalog.ProviderModelSettings{})
		p.Available = f.acquired.Load() == 0
		return []modelcatalog.ProviderCatalog{p}, err
	}
	req := rootRequest()
	req.Model = "codex:gpt-5.4"
	req.Effort = "invalid"
	if _, err := f.o.StartRootTurn(t.Context(), req); !errors.Is(err, policy.ErrModelNotAllowed) || f.acquired.Load() != 0 {
		t.Fatal(err)
	}
	req.Effort = "xhigh"
	if _, err := f.o.StartRootTurn(t.Context(), req); !errors.Is(err, policy.ErrModelNotAllowed) || f.acquired.Load() != 1 || len(f.s.turns) != 0 {
		t.Fatal(err)
	}
	receive(t, f.released)
}
