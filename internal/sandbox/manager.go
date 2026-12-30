// Package sandbox manages one isolated desktop per user.
package sandbox

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
)

type Config struct {
	Image, DataDir, SkillsDir     string
	SkillsRoot                    string // optional operator-controlled boundary for host bind mounts
	MemoryMB                      int
	CPUs                          float64
	PidsLimit                     int
	LogMaxSize, LogMaxFile        string
	IdlePauseAfter, IdleStopAfter time.Duration // both measured from last activity
	MaxWarm                       int           // maximum number of idle paused desktops, zero for unlimited
	GatewayHost, DelegateHost     string        // optional DNS aliases for Docker's host-gateway
	DockerBin                     DockerBin
}

type Manager struct {
	cfgMu sync.RWMutex
	cfg   Config
	users sync.Map // user ID -> *desktop
	now   func() time.Time
}

type desktop struct {
	mu                sync.Mutex // protects all activity and Docker transitions for this user
	user              string
	state             contract.SandboxState
	exists            bool
	activeRefs        int
	lastUsed          time.Time
	runner            *control.RunnerClient
	vncAddr, password string
}

func NewManager(cfg Config) *Manager {
	if cfg.Image == "" {
		cfg.Image = "yumibot-sandbox:latest"
	}
	if cfg.MemoryMB <= 0 {
		cfg.MemoryMB = 4096
	}
	if cfg.CPUs <= 0 {
		cfg.CPUs = 2
	}
	if cfg.PidsLimit <= 0 {
		cfg.PidsLimit = 1024
	}
	if cfg.LogMaxSize == "" {
		cfg.LogMaxSize = "10m"
	}
	if cfg.LogMaxFile == "" {
		cfg.LogMaxFile = "3"
	}
	if cfg.IdlePauseAfter <= 0 {
		cfg.IdlePauseAfter = 10 * time.Minute
	}
	if cfg.IdleStopAfter <= 0 {
		cfg.IdleStopAfter = time.Hour
	}
	if cfg.DockerBin == nil {
		cfg.DockerBin = dockerCLI{}
	}
	if cfg.DataDir != "" {
		cfg.DataDir, _ = filepath.Abs(cfg.DataDir)
	}
	return &Manager{cfg: cfg, now: time.Now}
}

// UpdateRuntime publishes the mutable settings together. Existing Docker
// containers retain their original mounts and limits until a cold start.
func (m *Manager) UpdateRuntime(cfg Config) {
	m.cfgMu.Lock()
	defer m.cfgMu.Unlock()
	m.cfg.SkillsDir = cfg.SkillsDir
	m.cfg.MemoryMB, m.cfg.CPUs = cfg.MemoryMB, cfg.CPUs
	m.cfg.IdlePauseAfter, m.cfg.IdleStopAfter = cfg.IdlePauseAfter, cfg.IdleStopAfter
}

func (m *Manager) snapshot() Config {
	m.cfgMu.RLock()
	defer m.cfgMu.RUnlock()
	return m.cfg
}

var userIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func (m *Manager) WorkspaceDir(userID string) string {
	if !userIDPattern.MatchString(userID) || m.cfg.DataDir == "" {
		return ""
	}
	return filepath.Join(m.cfg.DataDir, "users", userID, "workspace")
}

func (m *Manager) lookup(userID string) (*desktop, error) {
	if m.WorkspaceDir(userID) == "" {
		return nil, errors.New("invalid sandbox user or data directory")
	}
	d, _ := m.users.LoadOrStore(userID, &desktop{user: userID, state: contract.SandboxStopped, lastUsed: m.now()})
	return d.(*desktop), nil
}

func (d *desktop) name() string { return "yumibot-" + d.user }

func (d *desktop) info() contract.SandboxInfo {
	return contract.SandboxInfo{ID: d.name(), UserID: d.user, State: d.state}
}

func (m *Manager) Status(ctx context.Context, userID string) (contract.SandboxInfo, error) {
	d, err := m.lookup(userID)
	if err != nil {
		return contract.SandboxInfo{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := m.refresh(ctx, d); err != nil {
		return contract.SandboxInfo{}, err
	}
	return d.info(), nil
}

func (m *Manager) Wake(ctx context.Context, userID string) (contract.SandboxInfo, error) {
	return m.ensure(ctx, userID, false)
}

// Reset replaces the runtime only. An active desktop cannot be reset.
func (m *Manager) Reset(ctx context.Context, userID string) (contract.SandboxInfo, error) {
	return m.ensure(ctx, userID, true)
}

func (m *Manager) ensure(ctx context.Context, userID string, reset bool) (contract.SandboxInfo, error) {
	d, err := m.lookup(userID)
	if err != nil {
		return contract.SandboxInfo{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := m.wake(ctx, d, reset); err != nil {
		return contract.SandboxInfo{}, err
	}
	return d.info(), nil
}

// The caller owns the logical sandbox ID for lease attribution. Only the
// authenticated user ID selects a physical container or a filesystem path.
func (m *Manager) Acquire(ctx context.Context, userID, sandboxID string) (contract.TurnRunnerClient, func(), error) {
	if sandboxID == "" {
		return nil, nil, errors.New("missing sandbox ID")
	}
	d, release, err := m.acquire(ctx, userID)
	if err != nil {
		return nil, nil, err
	}
	return d.runner, release, nil
}

func (m *Manager) AcquireDesktop(ctx context.Context, userID string) (contract.DesktopClient, func(), error) {
	d, release, err := m.acquire(ctx, userID)
	if err != nil {
		return nil, nil, err
	}
	if dc, ok := any(d.runner).(contract.DesktopClient); ok {
		return dc, release, nil
	}
	release()
	return nil, nil, errors.New("desktop control unavailable")
}

func (m *Manager) AcquireVNC(ctx context.Context, userID string) (addr, password string, release func(), err error) {
	d, release, err := m.acquire(ctx, userID)
	if err != nil {
		return "", "", nil, err
	}
	return d.vncAddr, d.password, release, nil
}

func (m *Manager) acquire(ctx context.Context, userID string) (*desktop, func(), error) {
	d, err := m.lookup(userID)
	if err != nil {
		return nil, nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := m.wake(ctx, d, false); err != nil {
		return nil, nil, err
	}
	d.activeRefs++
	return d, sync.OnceFunc(func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.activeRefs--
		if d.activeRefs == 0 {
			d.lastUsed = m.now()
		}
	}), nil
}

// Reap can be called by a scheduler. Busy desktops are skipped, including
// those still starting up. Recheck the idle generation before LRU eviction.
func (m *Manager) Reap(ctx context.Context) error {
	type candidate struct {
		d     *desktop
		since time.Time
	}
	var warm []candidate
	var errs []error
	cfg := m.snapshot()
	now := m.now()
	m.users.Range(func(_, v any) bool {
		d := v.(*desktop)
		if !d.mu.TryLock() {
			return true
		}
		defer d.mu.Unlock()
		if d.activeRefs != 0 || d.state == contract.SandboxStopped {
			return true
		}
		idle := now.Sub(d.lastUsed)
		if d.state == contract.SandboxRunning && idle >= cfg.IdlePauseAfter {
			if _, err := m.run(ctx, "pause", d.name()); err != nil {
				errs = append(errs, err)
				return true
			}
			d.state = contract.SandboxPaused
		}
		if d.state == contract.SandboxPaused {
			if idle >= cfg.IdleStopAfter {
				errs = append(errs, m.stop(ctx, d))
			} else {
				warm = append(warm, candidate{d, d.lastUsed})
			}
		}
		return ctx.Err() == nil
	})
	if limit := m.cfg.MaxWarm; limit > 0 && len(warm) > limit {
		sort.Slice(warm, func(i, j int) bool { return warm[i].since.Before(warm[j].since) })
		for _, c := range warm[:len(warm)-limit] {
			d := c.d
			if !d.mu.TryLock() {
				continue
			}
			if d.activeRefs == 0 && d.state == contract.SandboxPaused && d.lastUsed.Equal(c.since) {
				errs = append(errs, m.stop(ctx, d))
			}
			d.mu.Unlock()
		}
	}
	return errors.Join(errs...)
}
