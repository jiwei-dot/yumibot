package server

import (
	"context"
	"net/http"
	"slices"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/control"
	"github.com/jiwei/agent-sandbox/internal/modelcatalog"
	"github.com/jiwei/agent-sandbox/internal/store"
)

func (s *Server) providerCatalog(ctx context.Context, engine contract.EngineKind) (modelcatalog.ProviderCatalog, error) {
	cfg, err := s.db.ProviderModels(ctx, engine)
	if err != nil {
		return modelcatalog.ProviderCatalog{}, err
	}
	return modelcatalog.Compose(engine, cfg)
}

func (s *Server) providerModels(w http.ResponseWriter, r *http.Request, _ store.User) error {
	ctx := r.Context()
	engine := contract.EngineKind(r.PathValue("engine"))
	if !slices.Contains(modelcatalog.Engines(), engine) {
		return control.ErrInvalidRequest
	}
	var p modelcatalog.ProviderCatalog
	var err error
	if r.Method == http.MethodPut {
		var cfg *modelcatalog.ProviderModelSettings
		if err := decode(w, r, &cfg); err != nil || cfg == nil {
			return control.ErrInvalidRequest
		}
		p, err = s.db.SaveProviderModels(ctx, engine, *cfg)
	} else {
		p, err = s.providerCatalog(ctx, engine)
	}
	if err != nil {
		return err
	}
	p.Available = slices.Contains(s.admin.availableEngines(ctx), engine)
	// Admin clients need explicit false values and the initial revision.
	// The picker uses the compact DTO and never receives visibility flags.
	type adminModel struct {
		modelcatalog.ModelOption
		Hidden bool `json:"hidden"`
	}
	models := make([]adminModel, len(p.Models))
	for i, m := range p.Models {
		models[i] = adminModel{m, m.Hidden}
	}
	reply(w, 200, object{"engine": p.Engine, "name": p.Name, "available": p.Available, "revision": p.Revision, "models": models})
	return nil
}

// effectiveCatalog is shared by bootstrap, admission and launch. A failed
// discovery yields no explicit choices, but doesn't prevent signing in.
func (s *Server) effectiveCatalog(ctx context.Context) ([]modelcatalog.ProviderCatalog, error) {
	out := []modelcatalog.ProviderCatalog{}
	available := s.admin.availableEngines(ctx)
	for _, engine := range modelcatalog.Engines() {
		if !slices.Contains(available, engine) {
			continue
		}
		p, err := s.providerCatalog(ctx, engine)
		if err != nil {
			return nil, err
		}
		p.Available = true
		if visible := p.Visible(s.restrictions); len(visible.Models) > 0 {
			out = append(out, visible)
		}
	}
	return out, nil
}
