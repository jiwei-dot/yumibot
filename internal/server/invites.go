package server

import (
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jiwei/agent-sandbox/internal/control"
	"github.com/jiwei/agent-sandbox/internal/store"
)

func (s *Server) listInvites(w http.ResponseWriter, r *http.Request, _ store.User) error {
	invites, err := s.db.ListInvites(r.Context())
	if err != nil {
		return err
	}
	reply(w, 200, object{"invites": invites})
	return nil
}

func (s *Server) createInvite(w http.ResponseWriter, r *http.Request, admin store.User) error {
	var in *struct {
		Label        string `json:"label"`
		MaxUses      int    `json:"max_uses"`
		ExpiresHours int    `json:"expires_hours"`
	}
	if err := decode(w, r, &in); err != nil || in == nil || in.ExpiresHours < 0 || in.ExpiresHours > 8760 {
		return control.ErrInvalidRequest
	}
	if in.MaxUses == 0 {
		in.MaxUses = 1
	}
	var expiresAt *time.Time
	if in.ExpiresHours > 0 {
		expiry := time.Now().UTC().Add(time.Duration(in.ExpiresHours) * time.Hour)
		expiresAt = &expiry
	}
	invite, code, err := s.db.CreateInvite(r.Context(), admin.ID, in.Label, in.MaxUses, expiresAt)
	if err != nil {
		return err
	}
	reply(w, 201, object{"invite": invite, "code": code})
	return nil
}

func (s *Server) revokeInvite(w http.ResponseWriter, r *http.Request, _ store.User) error {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return control.ErrInvalidRequest
	}
	if err := s.db.RevokeInvite(r.Context(), id.String()); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
