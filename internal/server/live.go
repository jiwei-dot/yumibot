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
	enabled := s.realtimeEnabled(r.Context(), u.Role)
	var model string
	if _, ok := desktop.(contract.LiveCodexRunner); enabled && ok {
		model = s.liveCodexModel(r.Context(), u.ID)
	}
	s.drive.Serve(r.Context(), conn, desktop, live.User{
		RealtimeEnabled: enabled, CodexModel: model, BackgroundJobs: &liveJobs{server: s, userID: u.ID},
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

// Use provider preference order after applying the same visibility rules as
// the model picker. Avoid discovering unrelated providers on a live connect.
func (s *Server) liveCodexModel(ctx context.Context, userID string) string {
	const engine = contract.EngineCodex
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	quota, err := s.db.EffectiveQuota(ctx, userID)
	if err != nil || quota.Status == contract.UserDisabled {
		return ""
	}
	snapshot := s.admin.availability(ctx, true)
	if !slices.Contains(snapshot.Engines, engine) {
		return ""
	}
	models, ok := snapshot.Cached[engine]
	if !ok {
		models = s.admin.models(ctx, engine, false)
	}
	catalog, err := s.providerCatalog(ctx, engine, models)
	if err == nil {
		catalog.Available = true
		for _, m := range catalog.Visible(s.restrictions).Models {
			allowed := quota.AllowedModels
			if len(allowed) == 0 || slices.Contains(allowed, string(engine)) || slices.Contains(allowed, m.ID) || slices.Contains(allowed, string(engine)+":"+m.ID) {
				return m.ID
			}
		}
	}
	return ""
}
