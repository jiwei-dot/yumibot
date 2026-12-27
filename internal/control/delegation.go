package control

import (
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jiwei/agent-sandbox/internal/contract"
)

// authorize checks the current switch and binds C1 claims back to a live run.
// A ticket for a completed task cannot be used while revocation is in flight.
func (o *Orchestrator) authorize(ctx context.Context, token string) (*task, error) {
	if token == "" || !o.cfg.Policy().AllowMultiAgent {
		return nil, ErrForbidden
	}
	c, err := o.cfg.Gateway.VerifyLease(ctx, token, contract.ScopeDelegateTask)
	if err != nil || !slices.Contains(c.Scopes, contract.ScopeDelegateTask) {
		return nil, ErrForbidden
	}
	v, ok := o.tasks.Load(c.TurnID)
	if !ok {
		return nil, ErrForbidden
	}
	t := v.(*task)
	turn := t.turn
	if t.ctx.Err() != nil || turn.Status != contract.TurnRunning || c.UserID != turn.UserID || c.ThreadID != turn.ThreadID ||
		c.SandboxID != turn.SandboxID || c.ParentTurnID != turn.ParentTurnID || c.RootTurnID != turn.RootTurnID || !o.cfg.Policy().AllowMultiAgent {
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

func (o *Orchestrator) delegate(ctx context.Context, parent *task, req contract.DelegateRequest) (contract.DelegateResult, error) {
	if strings.TrimSpace(req.Prompt) == "" || (req.Mode != "" && req.Mode != contract.DelegateModeAsync && req.Mode != contract.DelegateModeWait) {
		return contract.DelegateResult{}, ErrInvalidRequest
	}
	p := parent.turn
	child := &task{parent: parent, gate: parent.gate, runner: parent.runner, turn: contract.Turn{
		ID: uuid.NewString(), ParentTurnID: p.ID, RootTurnID: p.RootTurnID,
		UserID: p.UserID, SandboxID: p.SandboxID, ThreadID: p.ThreadID, RequestedMode: "auto",
	}}
	if err := o.start(ctx, child, turnPrompt{display: req.Prompt, engine: req.Prompt}, req.EngineHint); err != nil {
		return contract.DelegateResult{}, err
	}
	if req.Mode == contract.DelegateModeAsync {
		return contract.DelegateResult{TaskID: child.turn.ID, Status: contract.TurnRunning}, nil
	}
	return child.wait(ctx)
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
