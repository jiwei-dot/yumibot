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

	"github.com/jiwei-dot/yumibot/internal/contract"
	runners "github.com/jiwei-dot/yumibot/internal/engine"
	"github.com/jiwei-dot/yumibot/internal/modelcatalog"
	"github.com/jiwei-dot/yumibot/internal/policy"
)

type memoryStore struct {
	mu      sync.Mutex
	turns   map[string]contract.Turn
	events  map[string][]contract.TurnEvent
	prompts map[string]string
	updates []contract.ProjectedResponse
}

func (s *memoryStore) CreateTurn(_ context.Context, t contract.Turn, prompt string, _ ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turns[t.ID] = t
	s.prompts[t.ID] = prompt
	return nil
}

func (s *memoryStore) CommitEvent(ctx context.Context, event *contract.TurnEvent) error {
	e := *event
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
	if !ok || !found || !slices.Contains(v.(contract.LeaseRequest).Scopes, scope) {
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
	onStart      func(contract.RunSpec)
}

func (r *fakeRunner) StartRun(ctx context.Context, s contract.RunSpec) (contract.RunHandle, error) {
	if r.onStart != nil {
		r.onStart(s)
	}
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
			if name, id, ok := strings.Cut(mode, ":"); ok {
				return fakeEngine{contract.EngineKind(name)}, id, nil
			}
			if hint == "" {
				hint = contract.EngineCodex
			}
			return fakeEngine{hint}, "", nil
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
	if !slices.Equal(issue.(contract.LeaseRequest).Scopes, []contract.LeaseScope{contract.ScopeGatewayProxy, contract.ScopeHumanHandoff}) || v.spec.Env["delegate"] != "mcp" || v.spec.Env["gateway"] != "proxy" || v.token() != "ticket-"+id {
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

type transientTerminalStore struct {
	TurnStore
	attempts int
}

func (s *transientTerminalStore) CommitEvent(ctx context.Context, event *contract.TurnEvent) error {
	if event.Kind == contract.EventStatus && event.Status != contract.TurnRunning {
		s.attempts++
		if s.attempts == 1 {
			return errors.New("database busy")
		}
	}
	return s.TurnStore.CommitEvent(ctx, event)
}

func TestTerminalCommitRetry(t *testing.T) {
	for _, status := range []contract.TurnStatus{contract.TurnSucceeded, contract.TurnFailed, contract.TurnCanceled} {
		t.Run(string(status), func(t *testing.T) {
			f := setup(false)
			store := &transientTerminalStore{TurnStore: f.s}
			f.o.cfg.Store = store
			run := f.root(t)
			id := run.spec.TurnID
			switch status {
			case contract.TurnSucceeded:
				run.output <- "done"
			case contract.TurnFailed:
				run.output <- "error"
			case contract.TurnCanceled:
				if err := f.o.CancelTurn("owner", id); err != nil {
					t.Fatal(err)
				}
			}
			receive(t, f.released)
			if store.attempts != 2 || f.s.turns[id].Status != status {
				t.Fatalf("after %d terminal attempts got %+v", store.attempts, f.s.turns[id])
			}
			events := f.s.events[id]
			for i, ev := range events {
				if ev.Sequence != int64(i+1) || (ev.Status == status) != (i == len(events)-1) {
					t.Fatal(events)
				}
			}
			var published int
			for _, update := range f.s.updates {
				if update.Status == status {
					published++
				}
			}
			if published != 1 {
				t.Fatalf("published %d terminal updates, want 1", published)
			}
		})
	}
}

func TestDelegationAttribution(t *testing.T) {
	f := setupCatalog()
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

func TestDelegationMetadata(t *testing.T) {
	for _, details := range []bool{false, true} {
		t.Run(fmt.Sprintf("details=%t", details), func(t *testing.T) {
			f := setupCatalog()
			f.o.cfg.Policy = func() contract.ProductPolicy {
				return contract.ProductPolicy{AllowMultiAgent: true, AllowModelSelection: true, ShowExecutionDetails: details}
			}
			root := f.root(t)
			defer f.o.CancelTurn("owner", root.spec.TurnID)
			title, role := strings.Repeat("审", 120), strings.Repeat("查", 40)
			req := contract.DelegateRequest{
				Task: "review " + root.token() + " and " + root.token(), Mode: contract.DelegateModeAsync,
				Title: "  " + title + "稿 ", Role: "\t" + role + "员 ",
				Engine: contract.EngineAntigravity, Model: "gemini-4-neon", Effort: "high",
			}
			child, err := f.o.Delegate(t.Context(), root.token(), req)
			if err != nil {
				t.Fatal(err)
			}
			status, err := f.o.TaskStatus(t.Context(), root.token(), contract.TaskStatusRequest{TaskID: child.TaskID})
			if err != nil || status.Title != title || status.Role != role {
				t.Fatal(status, err)
			}
			run := receive(t, f.r.started)
			run.output <- "reviewed"
			if _, err := f.o.WaitTasks(t.Context(), root.token(), contract.WaitTasksRequest{TaskIDs: []string{child.TaskID}}); err != nil {
				t.Fatal(err)
			}
			f.s.mu.Lock()
			defer f.s.mu.Unlock()
			turn := f.s.turns[child.TaskID]
			const want = "review [redacted] and [redacted]"
			if f.s.prompts[child.TaskID] != want || run.spec.Stdin != want {
				t.Fatal("parent lease was not scrubbed before persistence and launch")
			}
			if turn.Title != title || turn.Role != role || turn.Engine != req.Engine || turn.Model != req.Model || turn.Effort != req.Effort {
				t.Fatal(turn)
			}
			seen := 0
			for _, out := range f.s.updates {
				if out.TurnID != child.TaskID {
					continue
				}
				if !details || out.Title != title || out.Role != role || out.Engine != req.Engine || out.Model != req.Model || out.Effort != req.Effort {
					t.Fatal(out)
				}
				seen++
			}
			if details && (seen == 0 || seen != len(f.s.events[child.TaskID])) {
				t.Fatalf("got %d updates for %d child events", seen, len(f.s.events[child.TaskID]))
			}
		})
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
		if _, err := f.o.TaskStatus(ctx, a.token(), contract.TaskStatusRequest{TaskID: id}); !errors.Is(err, ErrForbidden) {
			t.Fatal(id, err)
		}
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
	init := call(root.token(), "initialize", "{}")
	if !strings.Contains(init.Body.String(), instructions) {
		t.Fatal(init.Body)
	}
	list := call(root.token(), "tools/list", "{}")
	for _, word := range []string{"subagent", "child agent", "cross-model", "Codex", "Claude", "Grok", "Antigravity", "Gemini", "provider", "model", "effort"} {
		if !strings.Contains(list.Body.String(), word) {
			t.Fatal("missing discovery keyword", word)
		}
	}
	var schema struct {
		Result struct{ Tools []struct{ Name string } }
	}
	if json.Unmarshal(list.Body.Bytes(), &schema) != nil || len(schema.Result.Tools) != 6 {
		t.Fatal(list.Body)
	}
	for i, name := range []string{"orchestrator_capabilities", "delegate_task", "task_status", "wait_task", "cancel_task", "request_human_handoff"} {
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
	list = call(root.token(), "tools/list", "{}")
	if list.Code != 200 || strings.Contains(list.Body.String(), "delegate_task") || !strings.Contains(list.Body.String(), "request_human_handoff") || call(root.token(), "tools/call", `{"name":"delegate_task"}`).Code != 403 {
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

func setupCatalog() *fixture {
	f := setup(true)
	f.o.cfg.Policy = func() contract.ProductPolicy {
		return contract.ProductPolicy{AllowMultiAgent: f.multi.Load(), AllowModelSelection: true}
	}
	f.o.cfg.ModelCatalog = func(context.Context) ([]modelcatalog.ProviderCatalog, error) {
		return []modelcatalog.ProviderCatalog{
			{Engine: contract.EngineCodex, Available: true, Models: []modelcatalog.ModelOption{{ID: "gpt"}, {ID: "hidden-id", Hidden: true}}},
			{Engine: contract.EngineClaude, Available: true, Models: []modelcatalog.ModelOption{{ID: "sonnet"}}},
			{Engine: contract.EngineGrok, Available: true, Models: []modelcatalog.ModelOption{{ID: "grok-4"}}},
			{Engine: contract.EngineAntigravity, Available: true, Models: []modelcatalog.ModelOption{{ID: "gemini-4-neon", Efforts: []string{"low", "high"}}}},
			{Engine: contract.EngineDSH, Available: true, Models: []modelcatalog.ModelOption{{ID: "deepseek-v4-pro", Efforts: []string{"off", "low", "high", "max"}}}},
			{Engine: contract.EngineGrok, Models: []modelcatalog.ModelOption{{ID: "disconnected"}}},
		}, nil
	}
	return f
}

func mcpCall(o *Orchestrator, token, name, args string) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
	r := httptest.NewRequest("POST", "/", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	o.MCPHandler().ServeHTTP(w, r)
	return w
}

func TestMCPDuringStartAndRollback(t *testing.T) {
	f := setup(true)
	f.o.cfg.MaxTreeChildren = 1
	f.o.cfg.MaxConcurrentChildren = 1
	var id string
	f.r.onStart = func(spec contract.RunSpec) {
		id = spec.TurnID
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
		r.Header.Set("Authorization", "Bearer "+spec.Env["lease"])
		init := httptest.NewRecorder()
		f.o.MCPHandler().ServeHTTP(init, r)
		if init.Code != 200 || !strings.Contains(init.Body.String(), instructions) {
			t.Fatal(init)
		}
		w := mcpCall(f.o, spec.Env["lease"], "orchestrator_capabilities", "{}")
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"allow_multi_agent":true`) {
			t.Fatal("early MCP failed", w)
		}
	}
	root := f.root(t)
	f.r.startErr = errors.New("runner refused")
	if _, err := f.o.Delegate(t.Context(), root.token(), contract.DelegateRequest{Task: "work"}); !errors.Is(err, f.r.startErr) {
		t.Fatal(err)
	}
	if _, ok := f.o.tasks.Load(id); ok {
		t.Fatal("failed launch retained")
	}
	if _, ok := f.g.revoked.Load(id); !ok {
		t.Fatal("failed lease not revoked")
	}
	if w := mcpCall(f.o, "ticket-"+id, "orchestrator_capabilities", "{}"); w.Code != 403 {
		t.Fatal(w)
	}
	f.r.startErr = nil
	f.child(t, root)
	root.output <- "done"
	receive(t, f.released)
}

func TestCapabilityPolicyAndDelegation(t *testing.T) {
	f := setupCatalog()
	// Exercise the actual DSH environment and stream parser with non-default selections.
	f.o.cfg.GatewayURL, f.o.cfg.DelegateURL = "http://gateway", "http://control/internal/mcp"
	resolve := f.o.cfg.Resolve
	registry := runners.NewRegistry()
	f.o.cfg.Resolve = func(hint contract.EngineKind, mode string) (contract.EngineRunner, string, error) {
		if strings.HasPrefix(mode, string(contract.EngineDSH)+":") {
			return registry.Resolve(hint, mode)
		}
		return resolve(hint, mode)
	}
	var selection atomic.Bool
	f.o.cfg.Policy = func() contract.ProductPolicy {
		return contract.ProductPolicy{AllowMultiAgent: f.multi.Load(), AllowModelSelection: selection.Load()}
	}
	root := f.root(t)
	caps := func() string {
		w := mcpCall(f.o, root.token(), "orchestrator_capabilities", "{}")
		var out struct {
			Result struct {
				Content           []struct{ Text string }
				StructuredContent json.RawMessage
			}
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Result.Content) != 1 || out.Result.Content[0].Text != string(out.Result.StructuredContent) {
			t.Fatal(w)
		}
		return string(out.Result.StructuredContent)
	}
	if data := caps(); !strings.Contains(data, `"allow_model_selection":false`) || !strings.Contains(data, "Only auto") || strings.Contains(data, `"models"`) {
		t.Fatal(data)
	}
	bad := func(args string) {
		if w := mcpCall(f.o, root.token(), "delegate_task", args); !strings.Contains(w.Body.String(), `"code":-32602`) {
			t.Fatal(args, w)
		}
	}
	for _, arg := range []string{`"engine":"codex"`, `"engine_hint":"claude"`, `"model":"gpt"`, `"effort":"high"`} {
		bad(`{"task":"x","mode":"async",` + arg + `}`)
	}
	f.child(t, root)
	selection.Store(true)
	data := caps()
	for _, field := range []string{"gemini-4-neon", "deepseek-v4-pro", `"efforts":["low","high"]`, `"max_depth":2`, `"max_concurrent_children":4`, `"max_tree_children":16`, `"can_run_child_task":true`} {
		if !strings.Contains(data, field) {
			t.Fatal(field, data)
		}
	}
	if strings.Contains(data, "hidden-id") || strings.Contains(data, "disconnected") {
		t.Fatal(data)
	}
	for _, arg := range []string{`"prompt":"other"`, `"engine":"codex","engine_hint":"claude"`, `"model":"codex:hidden-id"`, `"engine":"grok","model":"disconnected"`, `"engine":"codex","model":"gemini-4-neon"`, `"engine":"antigravity","model":"gemini-4-neon","effort":"invalid"`, `"engine":"missing"`} {
		bad(`{"task":"x","mode":"async",` + arg + `}`)
	}
	for _, engine := range modelcatalog.Engines() {
		if !strings.Contains(data, fmt.Sprintf(`"engine":%q`, engine)) {
			t.Fatalf("missing %s in capabilities: %s", engine, data)
		}
		req := contract.DelegateRequest{Task: "review", Engine: engine, Role: "reviewer", Title: "Check", Mode: "async"}
		switch engine {
		case contract.EngineAntigravity:
			req.Model, req.Effort = "gemini-4-neon", "high"
		case contract.EngineDSH:
			req.Model, req.Effort = "deepseek-v4-pro", "max"
		}
		out, err := f.o.Delegate(t.Context(), root.token(), req)
		if err != nil {
			t.Fatal(err)
		}
		v := receive(t, f.r.started)
		issue, _ := f.g.issued.Load(out.TaskID)
		lease, ok := issue.(contract.LeaseRequest)
		token := v.token()
		if engine == contract.EngineDSH {
			env := v.spec.Env
			token = env["DEEPSEEK_API_KEY"]
			if env["DEEPSEEK_BASE_URL"] != f.o.cfg.GatewayURL+"/deepseek/anthropic" || env["YUMIBOT_MCP_URL"] != f.o.cfg.DelegateURL ||
				env["YUMIBOT_DSH_MODEL"] != req.Model || env["YUMIBOT_DSH_EFFORT"] != req.Effort {
				t.Fatal("incorrect DSH environment", env)
			}
		}
		if !ok || token != "ticket-"+out.TaskID || lease.RootTurnID != root.spec.TurnID ||
			lease.ParentTurnID != root.spec.TurnID || v.spec.Command != string(engine) ||
			!slices.Contains(lease.Scopes, contract.ScopeGatewayProxy) || !slices.Contains(lease.Scopes, contract.ScopeDelegateTask) {
			t.Fatalf("%s: incorrect child lease or command: %+v %s", engine, issue, v.spec.Command)
		}
		status := func() contract.TaskStatusResult {
			w := mcpCall(f.o, root.token(), "task_status", fmt.Sprintf(`{"task_id":%q}`, out.TaskID))
			var reply struct {
				Result struct{ StructuredContent contract.TaskStatusResult }
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil {
				t.Fatal(w)
			}
			return reply.Result.StructuredContent
		}
		if st := status(); st.TaskID != out.TaskID || st.Engine != engine || st.Model == "" || (req.Model != "" && st.Model != req.Model) ||
			st.Effort != req.Effort || st.Title != req.Title || st.Role != req.Role || st.Status != contract.TurnRunning || st.Summary != "" {
			t.Fatal(st)
		}
		switch engine {
		case contract.EngineAntigravity:
			grandchild := f.child(t, v)
			if err := f.o.CancelTask(t.Context(), root.token(), contract.CancelTaskRequest{TaskID: out.TaskID}); err != nil {
				t.Fatal(err)
			}
			if _, ok := f.g.revoked.Load(out.TaskID); !ok || status().Status != contract.TurnCanceled {
				t.Fatal("not revoked")
			}
			if st, err := f.o.TaskStatus(t.Context(), root.token(), contract.TaskStatusRequest{TaskID: grandchild.spec.TurnID}); err != nil || st.Status != contract.TurnCanceled {
				t.Fatal(st, err)
			}
		default:
			switch engine {
			case contract.EngineGrok:
				v.output <- "error"
			case contract.EngineDSH:
				v.output <- `{"type":"final","text":"reviewed","reason":{"kind":"completed"}}`
			default:
				v.output <- "reviewed"
			}
			if _, err := f.o.WaitTasks(t.Context(), root.token(), contract.WaitTasksRequest{TaskIDs: []string{out.TaskID}}); err != nil {
				t.Fatal(err)
			}
			st := status()
			if engine == contract.EngineGrok {
				if st.Status != contract.TurnFailed || st.Error != "Task failed." {
					t.Fatal(st)
				}
			} else if st.Summary != "reviewed" || st.Status != contract.TurnSucceeded {
				t.Fatal(st)
			}
		}
	}
	if w := mcpCall(f.o, root.token(), "task_status", `{"task_id":"unknown"}`); w.Code != 403 {
		t.Fatal(w)
	}
	f.multi.Store(false)
	if w := mcpCall(f.o, root.token(), "orchestrator_capabilities", "{}"); w.Code != 403 {
		t.Fatal(w)
	}
	root.output <- "done"
	receive(t, f.released)
}

func TestChildSelectionRechecked(t *testing.T) {
	f := setupCatalog()
	catalog := f.o.cfg.ModelCatalog
	var calls atomic.Int32
	f.o.cfg.ModelCatalog = func(ctx context.Context) ([]modelcatalog.ProviderCatalog, error) {
		if calls.Add(1) > 1 {
			return nil, nil
		}
		return catalog(ctx)
	}
	root := f.root(t)
	_, err := f.o.Delegate(t.Context(), root.token(), contract.DelegateRequest{Task: "x", Engine: "claude", Model: "sonnet", Mode: "async"})
	if !errors.Is(err, policy.ErrModelNotAllowed) || len(f.r.started) != 0 {
		t.Fatal(err)
	}
	root.output <- "done"
	receive(t, f.released)
}

func TestAtomicTreeLimits(t *testing.T) {
	f := setup(true)
	root := f.root(t)
	burst := func(parents []*run, want int) []*run {
		results := make(chan error, 32)
		for i := range cap(results) {
			go func() {
				_, err := f.o.Delegate(t.Context(), parents[i%len(parents)].token(), contract.DelegateRequest{Task: "x", Mode: "async"})
				results <- err
			}()
		}
		var started []*run
		for range cap(results) {
			err := receive(t, results)
			if err == nil {
				started = append(started, receive(t, f.r.started))
			} else if !errors.Is(err, ErrChildLimit) {
				t.Fatal(err)
			}
		}
		if len(started) != want {
			t.Fatalf("started %d want %d", len(started), want)
		}
		return started
	}
	children := burst([]*run{root}, 4)
	first := f.child(t, children[0])
	burst([]*run{first}, 0)
	burst(children, 11)
	if err := f.o.CancelTask(t.Context(), root.token(), contract.CancelTaskRequest{TaskID: children[0].spec.TurnID}); err != nil {
		t.Fatal(err)
	}
	burst([]*run{root}, 0)
	root.output <- "done"
	receive(t, f.released)
}

func TestTaskStatusCrossUser(t *testing.T) {
	f := setup(true)
	f.o.cfg.Acquire = func(context.Context, string, string) (contract.TurnRunnerClient, func(), error) {
		return f.r, func() { f.released <- true }, nil
	}
	root := f.root(t)
	child := f.child(t, root)
	req := rootRequest()
	req.UserID, req.SandboxID, req.ThreadID = "another", "other-box", "other-thread"
	if _, err := f.o.StartRootTurn(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	other := receive(t, f.r.started)
	args := fmt.Sprintf(`{"task_id":%q}`, child.spec.TurnID)
	if w := mcpCall(f.o, other.token(), "task_status", args); w.Code != http.StatusForbidden {
		t.Fatal(w)
	}
	if err := f.o.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestAtomicUserRootLimitAndLeasePolicy(t *testing.T) {
	f := setupCatalog()
	ctx := t.Context()
	f.o.cfg.UserQuota = func(context.Context, string) (contract.UserQuota, error) {
		return contract.UserQuota{Revision: 23, MaxActiveRoots: contract.IntPtr(1)}, nil
	}
	f.o.cfg.UserRole = func(context.Context, string) (string, error) { return "admin", nil }
	req := rootRequest()
	req.Model, req.Effort = "dsh:deepseek-v4-pro", "high"
	errs := make(chan error, 12)
	for range cap(errs) {
		go func() { _, err := f.o.StartRootTurn(ctx, req); errs <- err }()
	}
	accepted := 0
	for range cap(errs) {
		if err := receive(t, errs); err == nil {
			accepted++
		} else if !errors.Is(err, ErrConcurrencyExceeded) {
			t.Fatal(err)
		}
	}
	if accepted != 1 || f.acquired.Load() != 1 || f.o.ActiveRootCount("owner") != 1 || f.o.ActiveRootCount("other") != 0 {
		t.Fatal("incorrect admission")
	}
	root := receive(t, f.r.started)
	result, err := f.o.Delegate(ctx, root.token(), contract.DelegateRequest{Prompt: "child", Mode: contract.DelegateModeAsync, Model: "antigravity:gemini-4-neon", Effort: "low"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{root.spec.TurnID, result.TaskID} {
		v, _ := f.g.issued.Load(id)
		r := v.(contract.LeaseRequest)
		if r.UserRole != "admin" || r.PolicyRevision != 23 || r.RootTurnID != root.spec.TurnID {
			t.Fatal(r)
		}
		if id == result.TaskID {
			if r.Engine != contract.EngineAntigravity || r.Model != "gemini-4-neon" || r.Effort != "low" {
				t.Fatal(r)
			}
		} else if r.Engine != contract.EngineDSH || r.Model != "deepseek-v4-pro" || r.Effort != "high" {
			t.Fatal(r)
		}
	}
	receive(t, f.r.started)
	if err = f.o.CancelUserTurns(ctx, "other"); err != nil || f.o.ActiveRootCount("owner") != 1 {
		t.Fatal(err)
	}
	if err = f.o.CancelUserTurns(ctx, "owner"); err != nil || f.o.ActiveRootCount("owner") != 0 {
		t.Fatal(err)
	}
	receive(t, f.released)
	f.root(t).output <- "done"
	receive(t, f.released)
	if f.o.ActiveRootCount("owner") != 0 {
		t.Fatal("completion leaked a slot")
	}
	f.r.startErr = errors.New("startup")
	if _, err = f.o.StartRootTurn(ctx, req); !errors.Is(err, f.r.startErr) || f.o.ActiveRootCount("owner") != 0 {
		t.Fatal(err)
	}
}

func TestAdmissionDuringProvisioning(t *testing.T) {
	f := setup(false)
	ctx := t.Context()
	q := contract.UserQuota{Status: contract.UserDisabled, MaxActiveRoots: contract.IntPtr(0)}
	f.o.cfg.UserQuota = func(context.Context, string) (contract.UserQuota, error) { return q, nil }
	if _, err := f.o.StartRootTurn(ctx, rootRequest()); !errors.Is(err, ErrUserDisabled) {
		t.Fatal(err)
	}
	q.Status = contract.UserActive
	if _, err := f.o.StartRootTurn(ctx, rootRequest()); !errors.Is(err, ErrConcurrencyExceeded) {
		t.Fatal(err)
	}
	q.MaxActiveRoots = contract.IntPtr(-1)
	started := make(chan struct{})
	f.o.cfg.Acquire = func(ctx context.Context, _, _ string) (contract.TurnRunnerClient, func(), error) {
		close(started)
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}
	result := make(chan error, 1)
	go func() { _, err := f.o.StartRootTurn(ctx, rootRequest()); result <- err }()
	receive(t, started)
	if err := f.o.CancelUserTurns(ctx, "owner"); err != nil {
		t.Fatal(err)
	}
	if err := receive(t, result); !errors.Is(err, context.Canceled) || f.o.ActiveRootCount("owner") != 0 {
		t.Fatal(err)
	}
}

type denialGateway struct {
	*fakeGateway
	contract.GatewayQuotaExt
	d       *contract.TurnDenial
	queried string
}

func (g *denialGateway) QueryTurnDenial(ctx context.Context, id string) (*contract.TurnDenial, error) {
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > 2*time.Second || ctx.Err() != nil {
		return nil, errors.New("invalid lookup context")
	}
	g.queried = id
	return g.d, nil
}

func TestTrustedDenialOnFailure(t *testing.T) {
	for _, startup := range []bool{false, true} {
		f := setup(false)
		d := &contract.TurnDenial{Code: contract.ErrCodeRateLimited, RetryAfterSeconds: 20, NextReleaseAt: time.Now().UTC().Add(time.Minute), Window: "account-private"}
		g := &denialGateway{fakeGateway: f.g, d: d}
		f.o.cfg.Gateway = g
		if startup {
			f.r.startErr = errors.New("private")
			_, err := f.o.StartRootTurn(t.Context(), rootRequest())
			var de *DenialError
			if !errors.As(err, &de) || de.TurnDenial() != d {
				t.Fatal(err)
			}
		} else {
			f.root(t).output <- "error"
		}
		receive(t, f.released)
		events := f.s.events[g.queried]
		turn := f.s.turns[g.queried]
		replay := policy.Project(contract.ProductPolicy{}, contract.ProjectionInput{Turn: &turn, Events: events})
		if replay.Status != contract.TurnFailed || replay.Error == nil || replay.Error.Code != d.Code || replay.Error.RetryAfterSeconds != 20 || replay.Error.NextReleaseAt != d.NextReleaseAt {
			t.Fatal(replay)
		}
		live := f.s.updates[len(f.s.updates)-2]
		if live.Error == nil || *live.Error != *replay.Error {
			t.Fatal(live)
		}
		data, _ := json.Marshal(events)
		if strings.Contains(string(data), "private") || strings.Contains(string(data), "secret") {
			t.Fatal(string(data))
		}
	}
}
