package server

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
	"github.com/jiwei-dot/yumibot/internal/live"
	"github.com/jiwei-dot/yumibot/internal/store"
)

func (s *Server) realtimeEnabled(ctx context.Context, role string) bool {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var cfg contract.RealtimePublicSettings
	return s.admin.call(ctx, http.MethodGet, "realtime", nil, &cfg) == nil &&
		cfg.Enabled && cfg.APIKeyConfigured && (role == "admin" || cfg.AllowInvited)
}

func (s *Server) liveDesktop(w http.ResponseWriter, r *http.Request, u store.User) error {
	if !websocket.IsWebSocketUpgrade(r) {
		return control.ErrInvalidRequest
	}
	rt, ok := s.sandbox.(SandboxRuntime)
	if !ok {
		return control.ErrInvalidRequest
	}
	desktop, release, err := rt.AcquireDesktop(r.Context(), u.ID)
	if err != nil {
		return err
	}
	defer release()
	conn, err := upgrade.Upgrade(w, r, nil)
	if err != nil {
		return nil
	}
	defer conn.Close()
	defer s.live.track(u.ID, conn)()
	if _, err := s.auth.Authenticate(r); err != nil {
		return nil
	}
	watchPeer(conn)
	s.drive.Serve(r.Context(), conn, desktop, live.User{
		RealtimeEnabled: s.realtimeEnabled(r.Context(), u.Role), BackgroundJobs: &liveJobs{server: s, userID: u.ID},
		ID: u.ID, Role: u.Role, Gateway: s.gateway, PrepareLease: s.syncQuota,
		Allowed: func(ctx context.Context, engine contract.EngineKind, model string) bool {
			cfg, err := s.db.ProviderModels(ctx, engine)
			return err == nil && !slices.Contains(cfg.HiddenModels, model) &&
				(len(s.restrictions) == 0 || slices.Contains(s.restrictions, string(engine)) ||
					slices.Contains(s.restrictions, string(engine)+":"+model))
		},
	}, func() bool { return s.ping(r, conn) })
	return nil
}
