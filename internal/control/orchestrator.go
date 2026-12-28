package control

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/fsroot"
	"github.com/jiwei-dot/yumibot/internal/modelcatalog"
	"github.com/jiwei-dot/yumibot/internal/policy"
)

// TurnStore persists the original prompt (without handoff) and ordered events.
// CommitEvent atomically updates the turn and returns committed thread metadata.
type TurnStore interface {
	CreateTurn(context.Context, contract.Turn, string, ...string) error
	CommitEvent(context.Context, *contract.TurnEvent) error
}

type Config struct {
	Store     TurnStore
	UserQuota func(context.Context, string) (contract.UserQuota, error)
	UserRole  func(context.Context, string) (string, error)
	// PrepareLease refreshes C1 and returns the policy to bind after provisioning.
	PrepareLease            func(context.Context, string) (contract.UserQuota, error)
	Gateway                 contract.GatewayControlClient
	Policy                  func() contract.ProductPolicy
	AllowedModels           []string // Optional operator restrictions for server catalog composition.
	ModelCatalog            func(context.Context) ([]modelcatalog.ProviderCatalog, error)
	GatewayURL, DelegateURL string
	LeaseTTLSeconds         int64
	// Limits count the root at depth zero. Completed children count toward
	// the tree limit until their root finishes.
	MaxDepth              int
	MaxConcurrentChildren int
	MaxTreeChildren       int
	// Acquire holds sandbox activity and returns its authenticated runner and release function.
	Acquire func(ctx context.Context, userID, sandboxID string) (contract.TurnRunnerClient, func(), error)
	// Resolve maps an allowed model or "auto" and optional child hint to a configured engine and model.
	Resolve func(hint contract.EngineKind, mode string) (contract.EngineRunner, string, error)
	// ResolveReview selects a healthy alternate engine without enabling manual selection.
	ResolveReview func(context.Context, contract.EngineKind, string) (contract.EngineRunner, string, error)
	// ResolveAuto optionally filters auto and review candidates by workspace.
	ResolveAuto func(context.Context, contract.EngineKind, contract.WorkspaceKind) (contract.EngineRunner, string, error)
	Workspace   func(userID string) (*fsroot.Root, error)
	// History loads the target engine's checkpoint before inserting the new prompt.
	History func(context.Context, contract.Turn) (Handoff, error)
	// Emit receives only C5 projections. It must be safe for concurrent turns.
	Emit func(userID, threadID string, update contract.ProjectedResponse)
}

// A slot covers provisioning and lease issuance before the runner is live.
type rootSlot struct {
	threadID  string
	interrupt context.CancelFunc
	released  chan struct{}
}

type Orchestrator struct {
	localBridge contract.LocalBridge
	cfg         Config
	rootsMu     sync.Mutex
	snapshots   map[*task]bool                 // true if another root overlapped in this sandbox
	roots       map[string]map[string]rootSlot // user -> root
	tasks       sync.Map                       // turn ID -> *task, including completed children until root exit
}

func NewOrchestrator(cfg Config) *Orchestrator {
	if cfg.LeaseTTLSeconds <= 0 {
		cfg.LeaseTTLSeconds = 1800
	}
	if cfg.MaxDepth <= 0 {
		cfg.MaxDepth = 2
	}
	if cfg.MaxConcurrentChildren <= 0 {
		cfg.MaxConcurrentChildren = 4
	}
	if cfg.MaxTreeChildren <= 0 {
		cfg.MaxTreeChildren = 16
	}
	return &Orchestrator{cfg: cfg, snapshots: make(map[*task]bool), roots: make(map[string]map[string]rootSlot)}
}

// RootRequest identity is supplied by the authenticated control plane.
type RootRequest struct {
	UserID, SandboxID, ThreadID    string
	Prompt, Model                  string
	AttachmentIDs                  []string
	ReviewOfTurnID, ResumeOfTurnID string
	ReviewSourceEngine             contract.EngineKind
	EnginePrompt                   string // Optional input with resolved attachments, never persisted.
	Effort                         string `json:"effort,omitempty"`
}

type turnPrompt struct {
	display, engine string
	attachments     []string
	reviewSource    contract.EngineKind
}

var (
	ErrDeviceOffline       = policy.ErrDeviceOffline
	ErrWorkspaceEngine     = policy.ErrWorkspaceEngine
	ErrConcurrencyExceeded = policy.ErrConcurrencyExceeded
	ErrUserDisabled        = policy.ErrUserDisabled
	ErrForbidden           = errors.New("turn access denied")
	ErrChildLimit          = errors.New("subagent limit reached")
	ErrInvalidRequest      = errors.New("invalid turn request")
)

type DenialError struct{ Denial *contract.TurnDenial }

func (*DenialError) Error() string                      { return "gateway denied turn" }
func (e *DenialError) TurnDenial() *contract.TurnDenial { return e.Denial }

func (o *Orchestrator) ActiveRootCount(userID string) int {
	o.rootsMu.Lock()
	defer o.rootsMu.Unlock()
	return len(o.roots[userID])
}

func (o *Orchestrator) reserveRoot(userID, threadID, id string, limit *int, cancel context.CancelFunc) (func(), error) {
	o.rootsMu.Lock()
	defer o.rootsMu.Unlock()
	roots := o.roots[userID]
	if limit != nil && *limit >= 0 && len(roots) >= *limit {
		return nil, ErrConcurrencyExceeded
	}
	if roots == nil {
		roots = make(map[string]rootSlot)
		o.roots[userID] = roots
	}
	slot := rootSlot{threadID: threadID, interrupt: cancel, released: make(chan struct{})}
	roots[id] = slot
	return func() {
		o.rootsMu.Lock()
		defer o.rootsMu.Unlock()
		delete(roots, id)
		close(slot.released)
		if len(roots) == 0 {
			delete(o.roots, userID)
		}
	}, nil
}

func (o *Orchestrator) quota(ctx context.Context, userID string, lease bool) (contract.UserQuota, error) {
	lookup := o.cfg.UserQuota
	if lease && o.cfg.PrepareLease != nil {
		lookup = o.cfg.PrepareLease
	}
	if lookup == nil {
		return contract.UserQuota{}, nil
	}
	q, err := lookup(ctx, userID)
	if err == nil && q.Status == contract.UserDisabled {
		return q, ErrUserDisabled
	}
	return q, err
}

// Admission holds gate for the entire launch. The separate mutex protects
// reservations across siblings without serializing remote service calls.
type taskTree struct {
	gate    sync.RWMutex
	mu      sync.Mutex
	total   int
	handoff *contract.HumanHandoffRequest // guarded by mu, only the root may set it
}

func (t *task) hasCapacity(cfg Config) bool {
	t.tree.mu.Lock()
	defer t.tree.mu.Unlock()
	return t.canReserve(cfg)
}

func (t *task) canReserve(cfg Config) bool {
	return t.tree.handoff == nil && t.depth < cfg.MaxDepth && t.active < cfg.MaxConcurrentChildren && t.tree.total < cfg.MaxTreeChildren
}

func (t *task) reserve(cfg Config) bool {
	t.tree.mu.Lock()
	defer t.tree.mu.Unlock()
	if !t.canReserve(cfg) {
		return false
	}
	t.active++
	t.tree.total++
	return true
}

type task struct {
	turn        contract.Turn // immutable running identity
	parent      *task
	runner      contract.TurnRunnerClient
	release     func()
	tree        *taskTree
	depth       int
	active      int // immediate children, guarded by tree.mu
	title, role string
	children    sync.Map // ID -> *task
	ctx         context.Context
	cancel      context.CancelFunc
	stopOnce    sync.Once
	stopping    bool // guarded by tree.mu
	grace       *time.Timer
	cloudDir    string
	workspace   *fsroot.Root
	baseline    fsroot.Snapshot
	done        chan struct{}
	result      contract.DelegateResult // published by closing done
	err         error
	sequence    int64
	leaseToken  string // tree.mu guards delegation reads against cleanup
}

// Re-read the catalog after Acquire too: provisioning, visibility and policy
// can all change while a sandbox is starting.
func (o *Orchestrator) validateSelection(ctx context.Context, p contract.ProductPolicy, model, effort string) (string, error) {
	var catalog []modelcatalog.ProviderCatalog
	if p.AllowModelSelection && model != "" && model != "auto" && o.cfg.ModelCatalog != nil {
		var err error
		catalog, err = o.cfg.ModelCatalog(ctx)
		if err != nil {
			return "", err
		}
	}
	return policy.ValidateModelSelection(p, catalog, model, effort)
}

// StartRootTurn returns after C2 accepts the run. The run outlives the request.
func (o *Orchestrator) StartRootTurn(ctx context.Context, req RootRequest) (contract.Turn, error) {
	if req.UserID == "" || req.SandboxID == "" || req.ThreadID == "" || strings.TrimSpace(req.Prompt) == "" {
		return contract.Turn{}, ErrInvalidRequest
	}
	q, err := o.quota(ctx, req.UserID, false)
	if err != nil {
		return contract.Turn{}, err
	}
	mode, err := o.validateSelection(ctx, o.cfg.Policy(), req.Model, req.Effort)
	if err != nil {
		return contract.Turn{}, err
	}
	id := uuid.NewString()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	free, err := o.reserveRoot(req.UserID, req.ThreadID, id, q.MaxActiveRoots, cancel)
	if err != nil {
		return contract.Turn{}, err
	}
	// On successful acquisition the task owns both releases, including on
	// launch failure. Before handoff only the admission slot needs cleanup.
	handedOff := false
	defer func() {
		if !handedOff {
			free()
		}
	}()
	runner, release, err := o.cfg.Acquire(ctx, req.UserID, req.SandboxID)
	if err != nil {
		return contract.Turn{}, err
	}
	handedOff = true
	t := &task{
		turn: contract.Turn{
			ID: id, RootTurnID: id, UserID: req.UserID, SandboxID: req.SandboxID,
			ThreadID: req.ThreadID, RequestedMode: mode, Effort: req.Effort,
			ReviewOfTurnID: req.ReviewOfTurnID, ResumeOfTurnID: req.ResumeOfTurnID,
		},
		runner: runner, tree: &taskTree{},
		release: func() {
			free()
			release()
		},
	}
	if req.EnginePrompt == "" {
		req.EnginePrompt = req.Prompt
	}
	prompt := turnPrompt{display: req.Prompt, engine: req.EnginePrompt, attachments: req.AttachmentIDs, reviewSource: req.ReviewSourceEngine}
	if err := o.start(ctx, t, prompt); err != nil {
		return contract.Turn{}, err
	}
	// The copy returned to callers must not alias a live MCP binding.
	turn := t.turn
	if turn.Workspace != nil {
		ref := *turn.Workspace
		turn.Workspace = &ref
	}
	return turn, nil
}

func (o *Orchestrator) start(ctx context.Context, t *task, prompt turnPrompt) error {
	t.tree.gate.RLock()
	if t.parent != nil && !t.parent.reserve(o.cfg) {
		t.tree.gate.RUnlock()
		return ErrChildLimit
	}
	engine, err := o.launch(ctx, t, prompt)
	if err != nil {
		o.tasks.Delete(t.turn.ID)
		if t.cancel != nil {
			t.cancel()
		}
		if t.parent != nil {
			t.tree.mu.Lock()
			t.tree.total--
			if t.done == nil {
				t.parent.active--
			}
			t.tree.mu.Unlock()
		}
	}
	t.tree.gate.RUnlock()
	if err != nil {
		if t.done != nil {
			if denial := o.finish(t, contract.TurnFailed, "", err); denial != nil {
				err = denial
			}
			if t.parent != nil {
				t.parent.children.Delete(t.turn.ID)
				o.forget(t)
			}
		} else if t.release != nil {
			t.release()
		}
		return err
	}
	go o.consume(t, engine)
	return nil
}

func (o *Orchestrator) launch(ctx context.Context, t *task, prompt turnPrompt) (contract.EngineRunner, error) {
	p := o.cfg.Policy()
	base := context.Background()
	if t.parent != nil {
		if !p.AllowMultiAgent || t.parent.ctx.Err() != nil {
			return nil, ErrForbidden
		}
		base = t.parent.ctx
		// A cancellation must interrupt even a C1/C2 request still in flight.
		launchCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(base, cancel)
		defer stop()
		ctx = launchCtx
	} else if _, err := o.validateSelection(ctx, p, t.turn.RequestedMode, t.turn.Effort); err != nil {
		return nil, err
	}
	if err := o.resolveWorkspace(ctx, t); err != nil {
		return nil, err
	}
	kind := t.workspaceKind()
	var engine contract.EngineRunner
	var model string
	var err error
	var exclude contract.EngineKind
	if t.turn.ReviewOfTurnID != "" {
		if prompt.reviewSource == "" {
			return nil, ErrInvalidRequest
		}
		exclude = prompt.reviewSource
	}
	switch {
	case t.turn.RequestedMode == "auto" && o.cfg.ResolveAuto != nil && (kind == contract.WorkspaceCloud || kind == contract.WorkspaceLocal):
		engine, model, err = o.cfg.ResolveAuto(ctx, exclude, kind)
	case exclude != "":
		if o.cfg.ResolveReview == nil {
			return nil, ErrInvalidRequest
		}
		engine, model, err = o.cfg.ResolveReview(ctx, exclude, t.turn.RequestedMode)
	default:
		engine, model, err = o.cfg.Resolve("", t.turn.RequestedMode)
	}
	if err != nil {
		return nil, err
	}
	if exclude != "" && engine.Kind() == exclude {
		return nil, ErrInvalidRequest
	}
	if !SupportsWorkspace(engine.Kind(), kind) {
		return nil, ErrWorkspaceEngine
	}
	t.turn.Engine, t.turn.Model, t.turn.Status = engine.Kind(), model, contract.TurnRunning
	t.turn.CreatedAt = time.Now().UTC()
	turn := t.turn
	var history Handoff
	// A review gets only its bounded source data, never the full thread
	// replay or a previous provider session.
	if t.parent == nil && turn.ReviewOfTurnID == "" && o.cfg.History != nil {
		history, err = o.cfg.History(ctx, turn)
		if err != nil {
			return nil, err
		}
	}
	q, err := o.quota(ctx, turn.UserID, true)
	if err != nil {
		return nil, err
	}
	role := "user"
	if o.cfg.UserRole != nil {
		role, err = o.cfg.UserRole(ctx, turn.UserID)
		if err != nil {
			return nil, err
		}
	}
	if err = o.cfg.Store.CreateTurn(ctx, turn, prompt.display, prompt.attachments...); err != nil {
		return nil, err
	}
	t.ctx, t.cancel = context.WithCancel(base)
	t.done = make(chan struct{})
	if t.parent != nil {
		t.parent.children.Store(turn.ID, t)
	}
	scopes := []contract.LeaseScope{contract.ScopeGatewayProxy}
	var delegateURL string
	if t.parent == nil {
		scopes = append(scopes, contract.ScopeHumanHandoff)
		if kind == contract.WorkspaceLocal {
			scopes = append(scopes, contract.ScopeLocalWorkspace)
			prompt.engine = localGuidance(turn.Workspace) + prompt.engine
		}
		delegateURL = o.cfg.DelegateURL
	}
	if p.AllowMultiAgent {
		scopes = append(scopes, contract.ScopeDelegateTask)
		delegateURL = o.cfg.DelegateURL
	}
	lease, err := o.cfg.Gateway.IssueLease(ctx, contract.LeaseRequest{
		UserID: turn.UserID, SandboxID: turn.SandboxID, ThreadID: turn.ThreadID,
		TurnID: turn.ID, RootTurnID: turn.RootTurnID, ParentTurnID: turn.ParentTurnID,
		UserRole: role, Engine: turn.Engine, Model: turn.Model, Effort: turn.Effort, PolicyRevision: q.Revision,
		Scopes: scopes, TTLSeconds: o.cfg.LeaseTTLSeconds,
	})
	if err != nil {
		return nil, err
	}
	if lease.Token == "" {
		return nil, errors.New("empty turn lease")
	}
	t.leaseToken = lease.Token
	session, input := BuildHandoff(history, prompt.engine)
	build := contract.RunBuildInput{
		Turn: turn, Prompt: input, SessionID: session,
		GatewayURL: o.cfg.GatewayURL, DelegateURL: delegateURL, Lease: lease,
		Ephemeral: kind == contract.WorkspaceNone || kind == contract.WorkspaceLocal,
	}
	if t.cloudDir != "" {
		build.WorkDir = "/workspace/" + t.cloudDir
	}
	spec, err := engine.BuildRunSpec(build)
	if err != nil {
		return nil, err
	}
	if kind != "" {
		spec.WorkDir, spec.Ephemeral = build.WorkDir, build.Ephemeral
	}
	spec.TurnID, spec.ParentTurnID, spec.RootTurnID = turn.ID, turn.ParentTurnID, turn.RootTurnID
	if t.parent != nil {
		if err := o.validateChildLaunch(ctx, t); err != nil {
			return nil, err
		}
	}
	// A fast CLI may initialize MCP before the StartRun response arrives.
	startCtx, cancelStart := context.WithCancel(ctx)
	defer cancelStart()
	stop := context.AfterFunc(t.ctx, cancelStart)
	defer stop()
	if t.parent == nil && !build.Ephemeral && o.cfg.Workspace != nil {
		if err := o.beginSnapshot(startCtx, t); err != nil {
			return nil, err
		}
	}
	o.tasks.Store(turn.ID, t)
	if err := startCtx.Err(); err != nil {
		return nil, err
	}
	handle, err := t.runner.StartRun(startCtx, spec)
	if err != nil {
		return nil, err
	}
	if handle.TurnID != turn.ID {
		return nil, errors.New("unexpected runner turn ID")
	}
	return engine, nil
}

func (o *Orchestrator) record(ctx context.Context, t *task, ev contract.TurnEvent) error {
	ev.TurnID, ev.Sequence = t.turn.ID, t.sequence+1
	if ev.Time.IsZero() {
		ev.Time = time.Now().UTC()
	}
	if err := o.cfg.Store.CommitEvent(ctx, &ev); err != nil {
		return err
	}
	t.sequence = ev.Sequence
	if o.cfg.Emit != nil {
		turn := t.turn
		if ev.Kind == contract.EventStatus {
			turn.Status = ev.Status
		}
		out := policy.ProjectEvent(o.cfg.Policy(), turn, ev)
		if len(out.Events) > 0 {
			o.cfg.Emit(turn.UserID, turn.ThreadID, out)
		}
	}
	return nil
}

// Copy work before scrubbing because the parser may reuse it for completion.
func scrubEngineEvent(ev contract.TurnEvent, token string) contract.TurnEvent {
	scrub := func(text string) string {
		return strings.ReplaceAll(text, token, "[redacted]")
	}
	ev.Text = scrub(ev.Text)
	if ev.Work != nil {
		w := *ev.Work
		w.ID, w.Name = scrub(w.ID), scrub(w.Name)
		w.Kind, w.Phase = scrub(w.Kind), scrub(w.Phase)
		// A parser may already have shortened a command mid-lease.
		if utf8.RuneCountInString(w.Target) == contract.MaxWorkTargetRunes {
			for n := min(len(token), len(w.Target)); n > 0; n-- {
				if prefix, ok := strings.CutSuffix(w.Target, token[:n]); ok {
					w.Target = prefix + "[redacted]"
					break
				}
			}
		}
		w.Target = contract.BriefTarget(scrub(w.Target))
		ev.Work = &w
	}
	return ev
}

func (o *Orchestrator) consume(t *task, engine contract.EngineRunner) {
	var answer strings.Builder
	err := o.record(t.ctx, t, contract.TurnEvent{Kind: contract.EventStatus, Status: contract.TurnRunning})
	if err == nil {
		for ev, parseErr := range engine.ParseStream(t.turn.ID, t.runner.StreamRun(t.ctx, t.turn.ID)) {
			if parseErr != nil {
				err = parseErr
				break
			}
			if ev.Kind == contract.EventStatus {
				// Only the orchestrator may publish terminal state after cleanup.
				if ev.Status == contract.TurnFailed || ev.Status == contract.TurnCanceled {
					err = errors.New("engine stopped")
					break
				}
				if ev.ProviderThreadID == "" {
					continue
				}
				// Preserve session checkpoints without prematurely ending the turn.
				ev.Status = contract.TurnRunning
			}
			if ev.Kind == contract.EventError {
				err = errors.New("engine failure")
				break
			}
			// Only control may attach trusted terminal and thread metadata.
			ev.Handoff, ev.Deliverables, ev.ThreadStatus, ev.ThreadRevision = nil, nil, "", 0
			ev = scrubEngineEvent(ev, t.leaseToken)
			if err = o.record(t.ctx, t, ev); err != nil {
				break
			}
			if ev.Kind == contract.EventAnswer {
				answer.WriteString(ev.Text)
			}
		}
	}
	status := contract.TurnSucceeded
	if err != nil {
		status = contract.TurnFailed
	}
	o.finish(t, status, answer.String(), err)
}

// CancelTurn checks ownership before interrupting either service.
func (o *Orchestrator) CancelTurn(userID, turnID string) error {
	v, ok := o.tasks.Load(turnID)
	if !ok || v.(*task).turn.UserID != userID {
		return ErrForbidden
	}
	return o.cancel(v.(*task))
}

func (o *Orchestrator) cancel(t *task) error {
	o.stop(t, contract.TurnCanceled)
	<-t.done
	return t.err
}

// stop is shared by normal exit, startup failure and explicit cancellation.
// Descendant contexts and both remote tree operations cover the same subtree.
func (o *Orchestrator) stop(t *task, status contract.TurnStatus) {
	t.stopOnce.Do(func() {
		t.tree.mu.Lock()
		t.stopping = true
		if t.grace != nil {
			t.grace.Stop()
		}
		waiting := t.parent == nil && t.tree.handoff != nil
		hadChildren := t.active > 0
		t.tree.mu.Unlock()
		// Interrupt pending launches before waiting for their admission locks.
		if status == contract.TurnCanceled || waiting {
			t.cancel()
		}
		t.tree.gate.Lock()
		inherited := t.parent != nil && t.parent.ctx.Err() != nil
		if inherited {
			status = contract.TurnCanceled
		}
		kill := status != contract.TurnSucceeded || waiting && hadChildren
		if waiting {
			status = contract.TurnWaitingForUser
		}
		// Inspect live children before canceling their streams. Otherwise a
		// fast stream exit could hide a still-running remote process.
		t.children.Range(func(_, v any) bool {
			select {
			case <-v.(*task).done:
			default:
				kill = true
			}
			return !kill
		})
		t.cancel()
		t.tree.gate.Unlock()
		t.result = contract.DelegateResult{TaskID: t.turn.ID, Status: status}
		if inherited {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		revoked := make(chan error, 1)
		go func() { revoked <- o.cfg.Gateway.RevokeTree(ctx, t.turn.ID) }()
		if kill {
			t.err = t.runner.KillTree(ctx, t.turn.ID)
		}
		t.err = errors.Join(t.err, <-revoked)
	})
}

func (o *Orchestrator) failureEvent(ctx context.Context, turnID string) (contract.TurnEvent, *DenialError) {
	fallback := contract.TurnEvent{Kind: contract.EventError, Text: "Task failed."}
	ext, ok := o.cfg.Gateway.(contract.GatewayQuotaExt)
	if !ok {
		return fallback, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	d, err := ext.QueryTurnDenial(ctx, turnID)
	if err != nil {
		return fallback, nil
	}
	event, ok := policy.DenialEvent(d)
	if !ok {
		return fallback, nil
	}
	return event, &DenialError{Denial: d}
}

func (o *Orchestrator) finish(t *task, status contract.TurnStatus, answer string, cause error) *DenialError {
	var denial *DenialError
	o.stop(t, status)
	// Stop admitting children before clearing the token used to scrub them.
	t.tree.mu.Lock()
	token := t.leaseToken
	t.leaseToken = ""
	t.tree.mu.Unlock()
	t.children.Range(func(_, v any) bool { <-v.(*task).done; return true })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	terminal := contract.TurnEvent{Kind: contract.EventStatus}
	if t.result.Status == contract.TurnWaitingForUser {
		terminal.Handoff = t.tree.handoff
	} else if t.result.Status != contract.TurnCanceled {
		t.err = errors.Join(t.err, cause)
		if t.err != nil {
			t.result.Status = contract.TurnFailed
			t.result.Error = "Task failed."
			var event contract.TurnEvent
			event, denial = o.failureEvent(ctx, t.turn.ID)
			if denial != nil {
				t.err = errors.Join(denial, t.err)
			}
			t.err = errors.Join(t.err, o.record(ctx, t, event))
		} else {
			t.result.Answer = answer
		}
	}
	terminal.Status = t.result.Status
	if t.workspace != nil {
		terminal.Deliverables = o.finishSnapshot(ctx, t, token)
	}
	t.err = errors.Join(t.err, o.record(ctx, t, terminal))
	if t.parent == nil {
		o.forget(t)
		t.release()
	} else {
		t.tree.mu.Lock()
		t.parent.active--
		defer t.tree.mu.Unlock()
	}
	close(t.done)
	return denial
}

func (o *Orchestrator) forget(t *task) {
	o.tasks.Delete(t.turn.ID)
	t.children.Range(func(_, v any) bool { o.forget(v.(*task)); return true })
}

// Shutdown cancels active trees in parallel after admission has stopped. Wait
// for terminal events and lease revocation before the caller closes the store.
func (o *Orchestrator) Shutdown(ctx context.Context) error {
	return o.cancelRoots(ctx, "", "")
}

func (o *Orchestrator) CancelUserTurns(ctx context.Context, userID string) error {
	if userID == "" {
		return ErrInvalidRequest
	}
	return o.cancelRoots(ctx, userID, "")
}

func (o *Orchestrator) CancelThreadTurns(ctx context.Context, userID, threadID string) error {
	if userID == "" || threadID == "" {
		return ErrInvalidRequest
	}
	return o.cancelRoots(ctx, userID, threadID)
}

func (o *Orchestrator) cancelRoots(ctx context.Context, userID, threadID string) error {
	var roots []*task
	var pending []<-chan struct{}
	o.rootsMu.Lock()
	for user, slots := range o.roots {
		if userID != "" && user != userID {
			continue
		}
		for id, slot := range slots {
			if threadID != "" && slot.threadID != threadID {
				continue
			}
			// Interrupt any in-flight launch first. launch checks its context
			// after publishing to tasks, so this cannot miss a new runner.
			slot.interrupt()
			if v, ok := o.tasks.Load(id); ok {
				roots = append(roots, v.(*task))
			} else {
				pending = append(pending, slot.released)
			}
		}
	}
	o.rootsMu.Unlock()
	results := make(chan error, len(roots))
	for _, root := range roots {
		go func() { results <- o.cancel(root) }()
	}
	var err error
	for range roots {
		select {
		case e := <-results:
			err = errors.Join(err, e)
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		}
	}
	for _, released := range pending {
		select {
		case <-released:
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		}
	}
	return err
}

// Track the whole interval, including both walks. Even if a shorter run
// finishes first, neither root can claim files from the shared workspace.
func (o *Orchestrator) beginSnapshot(ctx context.Context, t *task) error {
	workspace, err := o.cfg.Workspace(t.turn.UserID)
	if err != nil {
		if t.cloudDir != "" {
			return err
		}
		return nil
	}
	if t.cloudDir != "" {
		sub, err := workspace.EnsureSubdir(t.cloudDir)
		workspace.Close()
		if err != nil {
			return err
		}
		workspace = sub
	}
	t.workspace = workspace
	o.rootsMu.Lock()
	o.snapshots[t] = false
	for other := range o.snapshots {
		if other != t && other.turn.SandboxID == t.turn.SandboxID && other.cloudDir == t.cloudDir {
			o.snapshots[t], o.snapshots[other] = true, true
		}
	}
	o.rootsMu.Unlock()
	t.baseline = t.snapshot(ctx)
	return nil
}

func (o *Orchestrator) finishSnapshot(ctx context.Context, t *task, token string) []contract.DeliverableFile {
	var after fsroot.Snapshot
	if t.baseline != nil {
		after = t.snapshot(ctx)
	}
	t.workspace.Close()
	o.rootsMu.Lock()
	overlap := o.snapshots[t]
	delete(o.snapshots, t)
	o.rootsMu.Unlock()
	if overlap {
		return nil
	}
	// A runner can echo the opaque lease in a filename as well as in text.
	for name := range after {
		if strings.Contains(name, token) {
			delete(after, name)
		}
	}
	return t.baseline.Deliverables(after)
}
