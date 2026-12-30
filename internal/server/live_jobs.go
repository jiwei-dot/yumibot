package server

import (
	"context"
	"strings"
	"sync"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
	"github.com/jiwei-dot/yumibot/internal/live"
	"github.com/jiwei-dot/yumibot/internal/policy"
	"github.com/jiwei-dot/yumibot/internal/store"
)

// One bridge per authenticated Live connection. Never accept a thread,
// sandbox, model, or job identifier from the voice model.
type liveJobs struct {
	server  *Server
	userID  string
	mu      sync.Mutex
	threads map[string]string // launched turn -> durable chat thread
}

func (j *liveJobs) thread(ctx context.Context) (string, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	const title = "Live Tasks"
	rows, err := j.server.db.Threads(ctx, j.userID)
	if err != nil {
		return "", err
	}
	for _, row := range rows {
		if row.Title == title {
			return row.ID, nil
		}
	}
	row, err := j.server.db.CreateThread(ctx, j.userID, title)
	return row.ID, err
}

func (j *liveJobs) Start(ctx context.Context, prompt string) (live.BackgroundJob, error) {
	var job live.BackgroundJob
	if strings.TrimSpace(prompt) == "" {
		return job, control.ErrInvalidRequest
	}
	thread, err := j.thread(ctx)
	if err != nil {
		return job, err
	}
	s := j.server
	req, err := s.prepareTurn(ctx, j.userID, thread, turnInput{Prompt: prompt})
	if err != nil {
		return job, err
	}
	info, err := s.sandbox.Status(ctx, j.userID)
	if err != nil {
		return job, err
	}
	req.SandboxID = info.ID
	turn, err := s.turns.StartRootTurn(ctx, req)
	if err != nil {
		return job, err
	}
	j.mu.Lock()
	if j.threads == nil {
		j.threads = make(map[string]string)
	}
	j.threads[turn.ID] = thread
	j.mu.Unlock()
	return live.BackgroundJob{ID: turn.ID, Status: "started"}, nil
}

func (j *liveJobs) Watch(ctx context.Context, id string) (<-chan live.BackgroundJobEvent, error) {
	j.mu.Lock()
	thread := j.threads[id]
	j.mu.Unlock()
	if thread == "" {
		return nil, control.ErrInvalidRequest
	}
	out := make(chan live.BackgroundJobEvent, 1)
	go func() {
		defer close(out)
		for ctx.Err() == nil {
			// Subscribe first, then reconcile committed history. This covers
			// both instant completion and replacement of an overflowed queue.
			updates, unsubscribe := j.server.live.subscribe(j.userID)
			again := j.follow(ctx, thread, id, updates, out)
			unsubscribe()
			if !again {
				return
			}
		}
	}()
	return out, nil
}

func (j *liveJobs) follow(ctx context.Context, thread, id string, updates <-chan update, out chan<- live.BackgroundJobEvent) bool {
	s := j.server
	for {
		row, err := s.db.Turn(ctx, j.userID, thread, id)
		if err != nil || row.RootTurnID != id || row.ParentTurnID != "" {
			return false
		}
		if event, done := jobResult(s.currentPolicy(), row); done {
			out <- event
			return false
		}
		// Fetch full history again only for a terminal status.
		for {
			select {
			case <-ctx.Done():
				return false
			case ref, ok := <-updates:
				if !ok {
					return true
				}
				if ref.thread != thread || ref.turn != id {
					continue
				}
				in, err := s.db.Event(ctx, j.userID, thread, id, ref.seq)
				if err != nil {
					return false
				}
				if in.Turn.Status == contract.TurnRunning || in.Turn.Status == contract.TurnPending {
					continue
				}
			}
			break
		}
	}
}

func jobResult(p contract.ProductPolicy, row store.TurnRecord) (live.BackgroundJobEvent, bool) {
	event := live.BackgroundJobEvent{JobID: row.ID, Status: string(row.Status)}
	switch row.Status {
	case contract.TurnSucceeded:
		event.Status = "done"
	case contract.TurnCanceled, contract.TurnFailed:
		return event, true
	case contract.TurnWaitingForUser:
	default:
		return event, false
	}
	// Join answer fragments before C5 projection so split credentials are
	// filtered too. Never include raw progress, tool details or errors.
	var answer strings.Builder
	for _, ev := range row.Events {
		if ev.TurnID != row.ID {
			continue
		}
		if row.Status == contract.TurnSucceeded && ev.Kind == contract.EventAnswer {
			answer.WriteString(ev.Text)
		} else if row.Status == contract.TurnWaitingForUser && ev.Kind == contract.EventStatus && ev.Handoff != nil {
			answer.WriteString(ev.Handoff.Instruction)
		}
	}
	projected := policy.ProjectEvent(p, row.Turn, contract.TurnEvent{TurnID: row.ID, Kind: contract.EventAnswer, Text: answer.String()})
	if len(projected.Events) > 0 {
		event.Summary = boundedText(strings.TrimSpace(projected.Events[0].Text), 240)
	}
	return event, true
}
