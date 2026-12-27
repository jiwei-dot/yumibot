package server

import (
	"context"
	"net/http"
	"slices"
	"sync"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/control"
	"github.com/jiwei/agent-sandbox/internal/modelcatalog"
	"github.com/jiwei/agent-sandbox/internal/store"
)

func (s *Server) providerCatalog(ctx context.Context, engine contract.EngineKind, discovered []modelcatalog.ModelOption) (modelcatalog.ProviderCatalog, error) {
	cfg, err := s.db.ProviderModels(ctx, engine)
	if err != nil {
		return modelcatalog.ProviderCatalog{}, err
	}
	return modelcatalog.Compose(engine, discovered, cfg)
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
		p, err = modelcatalog.ComposeReplacement(engine, s.admin.models(ctx, engine, false), *cfg)
		if err != nil {
			return err
		}
		saved, err := s.db.SaveProviderModels(ctx, engine, *cfg)
		if err != nil {
			return err
		}
		p.Revision = saved.Revision
	} else {
		discovered := s.admin.models(ctx, engine, r.URL.Query().Get("refresh") == "1")
		p, err = s.providerCatalog(ctx, engine, discovered)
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
	snapshot := s.admin.availability(ctx, true)
	// Discover independent providers concurrently on a cold gateway cache.
	engines := modelcatalog.Engines()
	catalogs := make([]modelcatalog.ProviderCatalog, len(engines))
	errs := make([]error, len(engines))
	var wg sync.WaitGroup
	for i, engine := range engines {
		if !slices.Contains(snapshot.Engines, engine) {
			continue
		}
		wg.Go(func() {
			models, ok := snapshot.Cached[engine]
			if !ok {
				models = s.admin.models(ctx, engine, false)
			}
			catalogs[i], errs[i] = s.providerCatalog(ctx, engine, models)
			catalogs[i].Available = true
		})
	}
	wg.Wait()
	for i, p := range catalogs {
		if errs[i] != nil {
			return nil, errs[i]
		}
		if visible := p.Visible(s.restrictions); len(visible.Models) > 0 {
			out = append(out, visible)
		}
	}
	return out, nil
}
