package control

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/modelcatalog"
	"github.com/jiwei-dot/yumibot/internal/policy"
)

// Bind the verified C1 identity to a live run even while revocation is in flight.
func (o *Orchestrator) liveLease(ctx context.Context, token string, scope contract.LeaseScope) (*task, contract.LeaseClaims, error) {
	c, err := o.cfg.Gateway.VerifyLease(ctx, token, scope)
	if err != nil || !slices.Contains(c.Scopes, scope) {
		return nil, c, ErrForbidden
	}
	v, ok := o.tasks.Load(c.TurnID)
	if !ok {
		return nil, c, ErrForbidden
	}
	t := v.(*task)
	turn := t.turn
	t.tree.mu.Lock()
	defer t.tree.mu.Unlock()
	if t.stopping || t.tree.handoff != nil || t.ctx.Err() != nil || turn.Status != contract.TurnRunning ||
		c.UserID != turn.UserID || c.ThreadID != turn.ThreadID || c.SandboxID != turn.SandboxID ||
		c.ParentTurnID != turn.ParentTurnID || c.RootTurnID != turn.RootTurnID {
		return nil, c, ErrForbidden
	}
	return t, c, nil
}

func (o *Orchestrator) authorize(ctx context.Context, token string) (*task, error) {
	if token == "" {
		return nil, ErrForbidden
	}
	t, _, err := o.liveLease(ctx, token, contract.ScopeDelegateTask)
	if err != nil || !o.cfg.Policy().AllowMultiAgent {
		return nil, ErrForbidden
	}
	return t, nil
}

func (o *Orchestrator) Delegate(ctx context.Context, token string, req contract.DelegateRequest) (contract.DelegateResult, error) {
	parent, err := o.authorize(ctx, token)
	if err != nil {
		return contract.DelegateResult{}, err
	}
	return o.delegate(ctx, parent, req)
}

// childCatalog is also used at the point of launch. Never expose provider
// settings, disabled models or IDs outside the operator's allowlist.
func (o *Orchestrator) childCatalog(ctx context.Context) ([]modelcatalog.ProviderCatalog, error) {
	out := []modelcatalog.ProviderCatalog{}
	if o.cfg.ModelCatalog == nil {
		return out, nil
	}
	catalog, err := o.cfg.ModelCatalog(ctx)
	if err != nil {
		return nil, err
	}
	for _, provider := range catalog {
		visible := provider.Visible(o.cfg.AllowedModels)
		if len(visible.Models) != 0 && slices.Contains(modelcatalog.Engines(), visible.Engine) {
			out = append(out, visible)
		}
	}
	return out, nil
}

func (o *Orchestrator) capabilities(ctx context.Context, parent *task) (object, error) {
	catalog, err := o.childCatalog(ctx)
	if err != nil {
		return nil, err
	}
	p := o.cfg.Policy()
	if !p.AllowMultiAgent || parent.ctx.Err() != nil {
		return nil, ErrForbidden
	}
	providers := make([]object, 0, len(catalog))
	for _, provider := range catalog {
		info := object{"engine": provider.Engine, "name": provider.Name, "available": true, "can_run_child_task": true}
		if p.AllowModelSelection {
			info["models"] = provider.Models
		}
		providers = append(providers, info)
	}
	out := object{
		"allow_multi_agent": p.AllowMultiAgent, "allow_model_selection": p.AllowModelSelection,
		"can_run_child_task": parent.hasCapacity(o.cfg) && (len(catalog) > 0 || o.cfg.ModelCatalog == nil),
		"providers":          providers,
		"limits":             object{"max_depth": o.cfg.MaxDepth, "max_concurrent_children": o.cfg.MaxConcurrentChildren, "max_tree_children": o.cfg.MaxTreeChildren},
	}
	if !p.AllowModelSelection {
		out["note"] = "Only auto delegation is permitted. Omit engine, model and effort."
	}
	return out, nil
}

// Resolve an engine-only hint to its first visible model so the CLI default
// cannot bypass visibility restrictions. An unqualified ID must be unique.
func (o *Orchestrator) childSelection(ctx context.Context, engine contract.EngineKind, model, effort string) (string, error) {
	if engine == "auto" {
		engine = ""
	}
	if model == "auto" {
		model = ""
	}
	if engine == "" && model == "" {
		return policy.ValidateModelSelection(o.cfg.Policy(), nil, "auto", effort)
	}
	if !o.cfg.Policy().AllowModelSelection {
		return "", policy.ErrModelNotAllowed
	}
	if name, id, ok := strings.Cut(model, ":"); ok {
		if name == "" || id == "" || (engine != "" && string(engine) != name) {
			return "", policy.ErrModelNotAllowed
		}
		engine, model = contract.EngineKind(name), id
	}
	catalog, err := o.childCatalog(ctx)
	if err != nil {
		return "", err
	}
	var mode string
	for _, provider := range catalog {
		if engine != "" && provider.Engine != engine {
			continue
		}
		for _, m := range provider.Models {
			if model == "" || m.ID == model {
				if mode != "" {
					return "", policy.ErrModelNotAllowed
				}
				mode = string(provider.Engine) + ":" + m.ID
				break
			}
		}
	}
	if mode == "" {
		return "", policy.ErrModelNotAllowed
	}
	return policy.ValidateModelSelection(o.cfg.Policy(), catalog, mode, effort)
}

// Resolution, persistence and lease issuance can outlive a policy or
// availability change. Recheck the exact target before starting C2.
func (o *Orchestrator) validateChildLaunch(ctx context.Context, t *task) error {
	turn := t.turn
	catalog, err := o.childCatalog(ctx)
	if err != nil {
		return err
	}
	current := o.cfg.Policy()
	if !current.AllowMultiAgent || t.parent.ctx.Err() != nil {
		return ErrForbidden
	}
	if _, err := policy.ValidateModelSelection(current, catalog, turn.RequestedMode, turn.Effort); err != nil {
		return err
	}
	if turn.RequestedMode != "auto" {
		if string(turn.Engine)+":"+turn.Model != turn.RequestedMode {
			return policy.ErrModelNotAllowed
		}
	} else if o.cfg.ModelCatalog != nil && !slices.ContainsFunc(catalog, func(p modelcatalog.ProviderCatalog) bool {
		return p.Engine == turn.Engine
	}) {
		return policy.ErrModelNotAllowed
	}
	return nil
}

func delegationLabel(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	for i := range s {
		if maxRunes == 0 {
			s = strings.TrimSpace(s[:i])
			break
		}
		maxRunes--
	}
	return strings.Clone(s)
}

func (o *Orchestrator) delegate(ctx context.Context, parent *task, req contract.DelegateRequest) (contract.DelegateResult, error) {
	prompt := cmp.Or(req.Task, req.Prompt)
	if strings.TrimSpace(prompt) == "" || (req.Task != "" && req.Prompt != "" && req.Task != req.Prompt) ||
		(req.Engine != "" && req.EngineHint != "" && req.Engine != req.EngineHint) ||
		(req.Mode != "" && req.Mode != contract.DelegateModeAsync && req.Mode != contract.DelegateModeWait) {
		return contract.DelegateResult{}, ErrInvalidRequest
	}
	mode, err := o.childSelection(ctx, cmp.Or(req.Engine, req.EngineHint), req.Model, req.Effort)
	if err != nil {
		return contract.DelegateResult{}, err
	}
	// An opaque lease echo is only identifiable here. Remove it before
	// storing labels or handing the task to the child engine.
	parent.tree.mu.Lock()
	token := parent.leaseToken
	parent.tree.mu.Unlock()
	if token != "" {
		prompt = strings.ReplaceAll(prompt, token, "[redacted]")
		req.Title = strings.ReplaceAll(req.Title, token, "[redacted]")
		req.Role = strings.ReplaceAll(req.Role, token, "[redacted]")
	}
	p := parent.turn
	child := &task{parent: parent, tree: parent.tree, depth: parent.depth + 1, runner: parent.runner, turn: contract.Turn{
		ID: uuid.NewString(), ParentTurnID: p.ID, RootTurnID: p.RootTurnID,
		Title: delegationLabel(req.Title, 120), Role: delegationLabel(req.Role, 40),
		UserID: p.UserID, SandboxID: p.SandboxID, ThreadID: p.ThreadID, RequestedMode: mode, Effort: req.Effort,
	}}
	if err := o.start(ctx, child, turnPrompt{display: prompt, engine: prompt}); err != nil {
		return contract.DelegateResult{}, err
	}
	if req.Mode == contract.DelegateModeAsync {
		return contract.DelegateResult{TaskID: child.turn.ID, Status: contract.TurnRunning}, nil
	}
	return child.wait(ctx)
}

func (o *Orchestrator) TaskStatus(ctx context.Context, token string, req contract.TaskStatusRequest) (contract.TaskStatusResult, error) {
	parent, err := o.authorize(ctx, token)
	if err != nil {
		return contract.TaskStatusResult{}, err
	}
	return o.taskStatus(ctx, parent, req)
}

func (o *Orchestrator) taskStatus(ctx context.Context, parent *task, req contract.TaskStatusRequest) (contract.TaskStatusResult, error) {
	t, err := o.descendant(parent, req.TaskID)
	if err != nil {
		return contract.TaskStatusResult{}, err
	}
	out := contract.TaskStatusResult{TaskID: t.turn.ID, Status: contract.TurnRunning, Engine: t.turn.Engine, Title: t.turn.Title, Role: t.turn.Role}
	// A previously selected model can have become restricted since launch.
	if t.turn.Model != "" && o.cfg.Policy().AllowModelSelection {
		if _, err := o.childSelection(ctx, t.turn.Engine, t.turn.Model, t.turn.Effort); err == nil {
			out.Model, out.Effort = t.turn.Model, t.turn.Effort
		}
	}
	select {
	case <-t.done:
		out.Status, out.Summary, out.Error = t.result.Status, t.result.Answer, t.result.Error
	default:
	}
	return out, nil
}

func (t *task) wait(ctx context.Context) (contract.DelegateResult, error) {
	select {
	case <-ctx.Done():
		return contract.DelegateResult{}, ctx.Err()
	case <-t.done:
		return t.result, nil
	}
}

func (o *Orchestrator) descendant(parent *task, id string) (*task, error) {
	if v, ok := o.tasks.Load(id); ok {
		t := v.(*task)
		for a := t.parent; a != nil; a = a.parent {
			if a == parent {
				return t, nil
			}
		}
	}
	return nil, ErrForbidden
}

func (o *Orchestrator) WaitTasks(ctx context.Context, token string, req contract.WaitTasksRequest) (contract.WaitTasksResult, error) {
	parent, err := o.authorize(ctx, token)
	if err != nil {
		return contract.WaitTasksResult{}, err
	}
	return o.waitTasks(ctx, parent, req)
}

func (o *Orchestrator) waitTasks(ctx context.Context, parent *task, req contract.WaitTasksRequest) (contract.WaitTasksResult, error) {
	if len(req.TaskIDs) == 0 {
		return contract.WaitTasksResult{}, ErrInvalidRequest
	}
	// Check the entire set before blocking on even the first task.
	tasks := make([]*task, 0, len(req.TaskIDs))
	for _, id := range req.TaskIDs {
		t, err := o.descendant(parent, id)
		if err != nil {
			return contract.WaitTasksResult{}, err
		}
		tasks = append(tasks, t)
	}
	var out contract.WaitTasksResult
	for _, t := range tasks {
		result, err := t.wait(ctx)
		if err != nil {
			return contract.WaitTasksResult{}, err
		}
		out.Tasks = append(out.Tasks, result)
	}
	return out, nil
}

func (o *Orchestrator) CancelTask(ctx context.Context, token string, req contract.CancelTaskRequest) error {
	parent, err := o.authorize(ctx, token)
	if err != nil {
		return err
	}
	return o.cancelTask(parent, req)
}

func (o *Orchestrator) cancelTask(parent *task, req contract.CancelTaskRequest) error {
	child, err := o.descendant(parent, req.TaskID)
	if err != nil {
		return err
	}
	return o.cancel(child)
}
