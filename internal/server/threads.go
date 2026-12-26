package server

import (
	"net/http"
	"strings"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/control"
	"github.com/jiwei/agent-sandbox/internal/policy"
	"github.com/jiwei/agent-sandbox/internal/store"
)

func (s *Server) listThreads(w http.ResponseWriter, r *http.Request, u store.User) error {
	threads, err := s.db.Threads(r.Context(), u.ID)
	if err != nil {
		return err
	}
	reply(w, 200, object{"threads": threads})
	return nil
}

func (s *Server) createThread(w http.ResponseWriter, r *http.Request, u store.User) error {
	var in struct{ Title string }
	if r.ContentLength != 0 {
		if err := decode(w, r, &in); err != nil {
			return err
		}
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = "New thread"
	}
	th, err := s.db.CreateThread(r.Context(), u.ID, title)
	if err != nil {
		return err
	}
	reply(w, 201, object{"thread": th})
	return nil
}

func (s *Server) deleteThread(w http.ResponseWriter, r *http.Request, u store.User) error {
	if err := s.db.DeleteThread(r.Context(), u.ID, r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type projectedTurn struct {
	contract.ProjectedResponse
	Prompt    string    `json:"prompt,omitempty"`
	CreatedAt time.Time `json:"created_at,omitzero"`
}

func (s *Server) thread(w http.ResponseWriter, r *http.Request, u store.User) error {
	ctx := r.Context()
	th, err := s.db.Thread(ctx, u.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	rows, err := s.db.Turns(ctx, u.ID, th.ID)
	if err != nil {
		return err
	}
	p := s.currentPolicy()
	out := make([]projectedTurn, 0, len(rows))
	for _, t := range rows {
		projected := policy.Project(p, contract.ProjectionInput{Turn: &t.Turn, Events: t.Events})
		if projected.TurnID == "" {
			continue
		}
		view := projectedTurn{ProjectedResponse: projected}
		if t.ParentTurnID == "" {
			view.Prompt, view.CreatedAt = t.Prompt, t.CreatedAt
		}
		out = append(out, view)
	}
	reply(w, 200, object{"thread": th, "turns": out})
	return nil
}

func (s *Server) start(w http.ResponseWriter, r *http.Request, u store.User) error {
	var in struct {
		Prompt string   `json:"prompt"`
		Model  string   `json:"model"`
		IDs    []string `json:"attachment_ids"`
	}
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if strings.TrimSpace(in.Prompt) == "" {
		return control.ErrInvalidRequest
	}
	ctx := r.Context()
	th, err := s.db.Thread(ctx, u.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	cfg, err := s.db.Settings(ctx)
	if err != nil {
		return err
	}
	if _, err = policy.ValidateModelSelection(cfg.Policy, cfg.AllowedModels, in.Model); err != nil {
		return err
	}
	var prompt strings.Builder
	prompt.WriteString(in.Prompt)
	for _, id := range in.IDs {
		a, err := s.db.Attachment(ctx, u.ID, th.ID, id)
		if err != nil {
			return err
		}
		prompt.WriteString("\n\nAttachment: ")
		prompt.WriteString(a.WorkspacePath)
	}
	info, err := s.sandbox.Status(ctx, u.ID)
	if err != nil {
		return err
	}
	turn, err := s.turns.StartRootTurn(ctx, control.RootRequest{UserID: u.ID, ThreadID: th.ID, SandboxID: info.ID, Model: in.Model, Prompt: prompt.String()})
	if err != nil {
		return err
	}
	projected := policy.Project(s.currentPolicy(), contract.ProjectionInput{Turn: &turn})
	reply(w, 202, object{"turn": projected})
	return nil
}

func (s *Server) cancel(w http.ResponseWriter, r *http.Request, u store.User) error {
	if err := s.turns.CancelTurn(u.ID, r.PathValue("id")); err != nil {
		return err
	}
	reply(w, 200, object{"ok": true})
	return nil
}
