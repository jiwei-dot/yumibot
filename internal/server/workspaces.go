package server

import (
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jiwei-dot/yumibot/internal/auth"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
	"github.com/jiwei-dot/yumibot/internal/store"
)

// SetLocalBridge installs the same bridge on the public and MCP listeners before startup.
func (s *Server) SetLocalBridge(b contract.LocalBridge) {
	s.localBridge = b
	s.turns.SetLocalBridge(b)
}

func (s *Server) hydrateThread(user string, t *store.Thread) {
	ref := t.Workspace
	// Thread queries only join names for active, owned devices.
	if ref == nil || ref.Kind != contract.WorkspaceLocal || ref.DeviceName == "" {
		return
	}
	if root, err := control.MountedRoot(s.localBridge, user, ref.DeviceID, ref.RootID); err == nil {
		ref.Name, ref.AccessMode, ref.Online = root.Name, root.AccessMode, true
	}
}

func (s *Server) workspaces(w http.ResponseWriter, r *http.Request, u store.User) error {
	cloud, err := s.db.ListCloudWorkspaces(r.Context(), u.ID)
	if err != nil {
		return err
	}
	for i := range cloud {
		cloud[i].UserID, cloud[i].DirName = "", ""
	}
	devices, err := s.db.ListLocalDevices(r.Context(), u.ID)
	if err != nil {
		return err
	}
	for i := range devices {
		d := &devices[i]
		d.UserID = ""
		if s.localBridge != nil {
			d.Online, d.Roots = s.localBridge.DeviceOnline(u.ID, d.ID)
			if !d.Online {
				d.Roots = nil
			}
		}
	}
	reply(w, 200, object{"cloud": cloud, "devices": devices})
	return nil
}

func (s *Server) cloudWorkspace(w http.ResponseWriter, r *http.Request, u store.User) error {
	ctx, id := r.Context(), r.PathValue("id")
	if r.Method == http.MethodDelete {
		if err := s.db.DeleteCloudWorkspace(ctx, u.ID, id); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	var in struct{ Name string }
	if err := decode(w, r, &in); err != nil {
		return err
	}
	var ws contract.CloudWorkspace
	var err error
	status := http.StatusOK
	if r.Method == http.MethodPost {
		status = http.StatusCreated
		ws, err = s.db.CreateCloudWorkspace(ctx, u.ID, in.Name)
	} else {
		ws, err = s.db.RenameCloudWorkspace(ctx, u.ID, id, in.Name)
	}
	if err != nil {
		return err
	}
	ws.UserID, ws.DirName = "", ""
	reply(w, status, object{"workspace": ws})
	return nil
}

// The origin goes into a copyable shell command. Only accept host, IP and port characters.
var commandHost = regexp.MustCompile(`^[[:alnum:].:\[\]-]+$`)

func (s *Server) pair(w http.ResponseWriter, r *http.Request, u store.User) error {
	var in struct{ Name string }
	if r.ContentLength != 0 {
		if err := decode(w, r, &in); err != nil {
			return err
		}
	}
	if !commandHost.MatchString(r.Host) {
		return control.ErrInvalidRequest
	}
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	const ttl = 10 * time.Minute
	expires := time.Now().UTC().Add(ttl)
	token, err := s.db.CreatePairingToken(r.Context(), u.ID, in.Name, ttl)
	if err != nil {
		return err
	}
	cmd := "yumibot-local connect --server " + scheme + "://" + r.Host + " --token " + token + " --mount project=/path/to/folder"
	reply(w, 201, object{"token": token, "command": cmd, "expires_at": expires})
	return nil
}

func (s *Server) exchange(w http.ResponseWriter, r *http.Request) {
	var in struct{ Token, Name, Platform string }
	if err := decode(w, r, &in); err != nil {
		s.failure(w, err)
		return
	}
	d, secret, err := s.db.ConsumePairingToken(r.Context(), in.Token, in.Name, in.Platform)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = auth.ErrUnauthorized
		}
		s.failure(w, err)
		return
	}
	reply(w, 200, object{"device_id": d.ID, "device_token": secret, "name": d.Name})
}

func (s *Server) connect(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		s.failure(w, auth.ErrUnauthorized)
		return
	}
	d, user, err := s.db.AuthenticateDevice(r.Context(), token)
	if err != nil {
		s.failure(w, auth.ErrUnauthorized)
		return
	}
	if s.localBridge == nil {
		http.Error(w, "local bridge unavailable", http.StatusServiceUnavailable)
		return
	}
	s.localBridge.ServeDeviceWS(w, r, user.ID, d.ID)
}

func (s *Server) revokeDevice(w http.ResponseWriter, r *http.Request, u store.User) error {
	id := r.PathValue("id")
	if err := s.db.RevokeLocalDevice(r.Context(), u.ID, id); err != nil {
		return err
	}
	if s.localBridge != nil {
		s.localBridge.DisconnectDevice(u.ID, id)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
