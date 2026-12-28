package server

import (
	"context"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
	"github.com/jiwei-dot/yumibot/internal/sandbox"
	"github.com/jiwei-dot/yumibot/internal/store"
)

// InitRuntime runs before admitting requests. An unavailable mount is checked
// again at launch so an admin can repair it without losing access to the UI.
func (s *Server) InitRuntime(ctx context.Context, initialSkillsDir string) error {
	if err := s.db.SeedRuntimeSettings(ctx, initialSkillsDir); err != nil {
		return err
	}
	cfg, err := s.db.RuntimeSettings(ctx)
	if err != nil {
		return err
	}
	s.applyRuntime(cfg)
	return nil
}

func (s *Server) applyRuntime(cfg store.RuntimeSettings) {
	s.sandbox.UpdateRuntime(sandbox.Config{
		SkillsDir: cfg.SkillsDir, MemoryMB: cfg.MemoryMB, CPUs: cfg.CPUs,
		IdlePauseAfter: time.Duration(cfg.IdlePauseMinutes) * time.Minute,
		IdleStopAfter:  time.Duration(cfg.IdleStopMinutes) * time.Minute,
	})
}

func validRuntime(cfg store.RuntimeSettings) bool {
	if cfg.MemoryMB < 512 || cfg.MemoryMB > 65536 || cfg.CPUs < 0.5 || cfg.CPUs > 32 ||
		cfg.IdlePauseMinutes < 1 || cfg.IdleStopMinutes < cfg.IdlePauseMinutes ||
		cfg.IdleStopMinutes > int(math.MaxInt64/time.Minute) || len(cfg.AutoEngineOrder) == 0 {
		return false
	}
	known := store.DefaultRuntimeSettings().AutoEngineOrder
	for i, name := range cfg.AutoEngineOrder {
		if !slices.Contains(known, name) || slices.Contains(cfg.AutoEngineOrder[:i], name) {
			return false
		}
	}
	return true
}

func (s *Server) runtime(w http.ResponseWriter, r *http.Request, _ store.User) error {
	ctx := r.Context()
	if r.Method == http.MethodGet {
		cfg, err := s.db.RuntimeSettings(ctx)
		if err != nil {
			return err
		}
		reply(w, 200, cfg)
		return nil
	}
	var cfg store.RuntimeSettings
	if err := decode(w, r, &cfg); err != nil {
		return err
	}
	if cfg.AutoEngineOrder == nil {
		cfg.AutoEngineOrder = store.DefaultRuntimeSettings().AutoEngineOrder
	}
	if !validRuntime(cfg) || s.sandbox.ValidateSkillsDir(cfg.SkillsDir) != nil {
		return control.ErrInvalidRequest
	}
	// Concurrent saves must reach the manager in commit order.
	s.runtimeMu.Lock()
	err := s.db.SaveRuntimeSettings(ctx, cfg)
	if err == nil {
		s.applyRuntime(cfg)
	}
	s.runtimeMu.Unlock()
	if err != nil {
		return err
	}
	reply(w, 200, cfg)
	return nil
}

type resolver = func(contract.EngineKind, string) (contract.EngineRunner, string, error)

// Keep explicit model selections and delegated engine hints authoritative.
// Auto prefers registered runners with a healthy account in the configured order.
func (s *Server) withAutoOrder(resolve resolver) resolver {
	return func(hint contract.EngineKind, mode string) (contract.EngineRunner, string, error) {
		if hint != "" || mode != "auto" {
			return resolve(hint, mode)
		}
		return s.resolveAuto(context.Background(), resolve, "", "")
	}
}

// Review auto-routing requires positive health information. Ordinary auto
// routing retains the configured fallback when discovery is unavailable.
func (s *Server) resolveAuto(ctx context.Context, resolve resolver, exclude contract.EngineKind, workspace contract.WorkspaceKind) (contract.EngineRunner, string, error) {
	cfg, err := s.db.RuntimeSettings(ctx)
	if err != nil {
		return nil, "", err
	}
	available := s.admin.availableEngines(ctx)
	for _, name := range cfg.AutoEngineOrder {
		kind := contract.EngineKind(name)
		if !control.SupportsWorkspace(kind, workspace) || kind == exclude || (available != nil || exclude != "") && !slices.Contains(available, kind) {
			continue
		}
		if runner, model, err := resolve("", name); err == nil && control.SupportsWorkspace(runner.Kind(), workspace) && (exclude == "" || runner.Kind() == kind) {
			return runner, model, nil
		}
	}
	if workspace == contract.WorkspaceLocal || workspace == contract.WorkspaceCloud {
		return nil, "", control.ErrWorkspaceEngine
	}
	if exclude != "" {
		return nil, "", control.ErrInvalidRequest
	}
	return nil, "", errors.New("no configured auto engine available")
}

func (s *Server) reviewResolver(resolve resolver) func(context.Context, contract.EngineKind, string) (contract.EngineRunner, string, error) {
	return func(ctx context.Context, source contract.EngineKind, mode string) (contract.EngineRunner, string, error) {
		if mode == "auto" {
			return s.resolveAuto(ctx, resolve, source, "")
		}
		// The orchestrator already checked the exact model and effort against
		// the live catalog. Also verify the engine returned by the registry.
		name, _, _ := strings.Cut(mode, ":")
		runner, model, err := resolve("", mode)
		if err != nil || runner.Kind() == source || string(runner.Kind()) != name {
			return nil, "", control.ErrInvalidRequest
		}
		return runner, model, nil
	}
}
