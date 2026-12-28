package sandbox

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
)

// DockerBin runs Docker subcommands, returning stdout. Implementations must
// support concurrent callers and must never log arguments or environment.
type DockerBin interface {
	Run(ctx context.Context, args ...string) ([]byte, error)
}

type dockerCLI struct{}

func (dockerCLI) Run(ctx context.Context, args ...string) ([]byte, error) {
	// Pass env values to Docker via inheritance, keeping them out of ps.
	env := os.Environ()
	for i, arg := range args {
		if i > 0 && args[i-1] == "--env" {
			env = append(env, arg)
			args[i], _, _ = strings.Cut(arg, "=")
		}
	}
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = env
	return cmd.Output()
}

func (m *Manager) run(ctx context.Context, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	out, err := m.cfg.DockerBin.Run(ctx, args...)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("docker %s failed", args[0])
	}
	return strings.TrimSpace(string(out)), nil
}

// Query state without retrieving Config.Env. Never replace a container that
// merely happens to have the expected name.
func (m *Manager) refresh(ctx context.Context, d *desktop) error {
	out, err := m.run(ctx, "ps", "-a", "--filter", "name=^/"+regexp.QuoteMeta(d.name())+"$",
		"--format", `{{.Label "yumibot.user"}} {{.State}}`)
	if err != nil {
		return err
	}
	state := contract.SandboxStopped
	if out != "" {
		owner, status, _ := strings.Cut(out, " ")
		if owner != d.user {
			return errors.New("sandbox ownership mismatch")
		}
		switch status {
		case "running":
			state = contract.SandboxRunning
		case "paused":
			state = contract.SandboxPaused
		case "created", "exited", "dead":
		default:
			return errors.New("unexpected sandbox state")
		}
	}
	d.exists, d.state = out != "", state
	return nil
}

func (m *Manager) wake(ctx context.Context, d *desktop, reset bool) error {
	if d.activeRefs > 0 {
		if reset {
			return errors.New("sandbox is active")
		}
		if d.state != contract.SandboxRunning {
			return errors.New("active sandbox unavailable")
		}
		return ctx.Err()
	}
	if err := m.refresh(ctx, d); err != nil {
		return err
	}
	if reset || d.runner == nil || d.state == contract.SandboxStopped {
		// On a cold start (including controller restart), rotate both secrets.
		if d.exists {
			if _, err := m.run(ctx, "rm", "-f", d.name()); err != nil {
				return err
			}
			d.exists, d.state = false, contract.SandboxStopped
		}
		d.runner, d.password, d.vncAddr = nil, "", ""
		if err := m.start(ctx, d); err != nil {
			if d.exists {
				// Docker accepted the run, but publishing ports or starting
				// the runner failed. Clean up even if the caller disconnected.
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer cancel()
				if _, removeErr := m.run(cleanup, "rm", "-f", d.name()); removeErr != nil {
					return errors.Join(err, removeErr)
				}
				d.exists, d.state = false, contract.SandboxStopped
			}
			return err
		}
	} else if d.state == contract.SandboxPaused {
		if _, err := m.run(ctx, "unpause", d.name()); err != nil {
			return err
		}
		d.state = contract.SandboxRunning
	}
	d.lastUsed = m.now()
	return nil
}

func (m *Manager) stop(ctx context.Context, d *desktop) error {
	if _, err := m.run(ctx, "stop", d.name()); err != nil {
		return err
	}
	d.state, d.runner, d.password, d.vncAddr = contract.SandboxStopped, nil, "", ""
	return nil
}

func (m *Manager) network(ctx context.Context, name string) error {
	const icc = "com.docker.network.bridge.enable_icc"
	out, err := m.run(ctx, "network", "inspect", "--format", `{{.Driver}} {{index .Options "`+icc+`"}}`, name)
	if err != nil {
		_, err = m.run(ctx, "network", "create", "--driver", "bridge", "--opt", icc+"=false", name)
		return err
	}
	if out != "bridge false" {
		return errors.New("unsafe sandbox network")
	}
	return nil
}

func (m *Manager) start(ctx context.Context, d *desktop) error {
	cfg := m.snapshot()
	mounts, err := m.mounts(d.user, cfg.SkillsDir)
	if err != nil {
		return err
	}
	network := "yumibot-net-" + d.user
	if err := m.network(ctx, network); err != nil {
		return err
	}
	token, password := rand.Text()+rand.Text(), rand.Text()
	args := []string{"run", "-d", "--name", d.name(), "--hostname", "yumibot-desktop", "--label", "yumibot.user=" + d.user, "--network", network,
		"--user", "ubuntu", "--security-opt", "no-new-privileges:true", "--cap-drop", "ALL",
		"--pids-limit", strconv.Itoa(cfg.PidsLimit), "--memory", strconv.Itoa(cfg.MemoryMB) + "m", "--shm-size", "512m",
		"--cpus", strconv.FormatFloat(cfg.CPUs, 'f', -1, 64),
		"--log-driver", "json-file", "--log-opt", "max-size=" + cfg.LogMaxSize, "--log-opt", "max-file=" + cfg.LogMaxFile,
		"-p", "127.0.0.1:0:8080", "-p", "127.0.0.1:0:5900",
		"--env", "RUNNER_TOKEN=" + token, "--env", "VNC_PASSWORD=" + password}
	for _, host := range []string{cfg.GatewayHost, cfg.DelegateHost} {
		if host != "" {
			args = append(args, "--add-host", host+":host-gateway")
		}
	}
	args = append(args, mounts...)
	args = append(args, cfg.Image)
	if _, err := m.run(ctx, args...); err != nil {
		return err
	}
	d.exists, d.state = true, contract.SandboxRunning
	addr, err := m.port(ctx, d.name(), "8080")
	if err != nil {
		return err
	}
	vnc, err := m.port(ctx, d.name(), "5900")
	if err != nil {
		return err
	}
	client := control.NewRunnerClient("http://"+addr, token)
	// Docker returns before Xtigervnc and the runner have bound their sockets.
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for client.Health(ctx) != nil {
		select {
		case <-ctx.Done():
			return fmt.Errorf("sandbox startup: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	d.runner, d.vncAddr, d.password = client, vnc, password
	return nil
}

func (m *Manager) port(ctx context.Context, name, port string) (string, error) {
	addr, err := m.run(ctx, "port", name, port+"/tcp")
	if err != nil {
		return "", err
	}
	host, p, err := net.SplitHostPort(addr)
	n, parseErr := strconv.ParseUint(p, 10, 16)
	if err != nil || host != "127.0.0.1" || parseErr != nil || n == 0 {
		return "", errors.New("invalid sandbox port binding")
	}
	return addr, nil
}

// Only the two leaf directories are guest-writable. Their parents are
// host-controlled. Reject substituted links before handing paths to Docker.
func (m *Manager) prepareDirs(user string) error {
	root := m.cfg.DataDir
	if m.WorkspaceDir(user) == "" || contains("/mnt/c", root) || strings.Contains(root, ":") {
		return errors.New("unsafe sandbox data path")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	if err := checkDir(root); err != nil {
		return err
	}
	base := filepath.Join(root, "users", user)
	for _, dir := range []string{filepath.Join(root, "users"), base, filepath.Join(base, "workspace"), filepath.Join(base, "home")} {
		if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
			return err
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() {
			return errors.New("invalid sandbox directory")
		}
	}
	return nil
}

func (m *Manager) mounts(user, skills string) ([]string, error) {
	if err := m.prepareDirs(user); err != nil {
		return nil, err
	}
	root := m.cfg.DataDir
	base := filepath.Join(root, "users", user)
	mounts := []string{"-v", m.WorkspaceDir(user) + ":/workspace", "-v", filepath.Join(base, "home") + ":/home/ubuntu"}
	if err := m.ValidateSkillsDir(skills); err != nil {
		return nil, err
	}
	if skills != "" {
		mounts = append(mounts, "-v", skills+":/opt/yumibot/skills:ro")
	}
	return mounts, nil
}

// ValidateSkillsDir is called on both admin writes and cold starts. Docker
// resolves bind sources on the daemon host, so deployments can pin a root
// mounted at the same absolute path inside sandboxd.
func (m *Manager) ValidateSkillsDir(dir string) error {
	if dir == "" {
		return nil
	}
	if !filepath.IsAbs(dir) || strings.Contains(dir, "..") || (m.cfg.SkillsRoot != "" && !contains(m.cfg.SkillsRoot, dir)) {
		return errors.New("unsafe skills directory")
	}
	if err := checkDir(dir); err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	for _, protected := range []string{home, m.cfg.DataDir, "/var/run/docker.sock", "/run/docker.sock"} {
		if contains(dir, protected) {
			return errors.New("unsafe skills directory")
		}
	}
	if contains(m.cfg.DataDir, dir) {
		return errors.New("skills cannot be user data")
	}
	return nil
}

func contains(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

func checkDir(dir string) error {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir || strings.Contains(dir, ":") || contains("/mnt/c", dir) {
		return errors.New("unsafe mount path")
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return errors.New("invalid mount directory")
	}
	return nil
}
