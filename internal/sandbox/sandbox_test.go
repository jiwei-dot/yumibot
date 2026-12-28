package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
)

type fakeDocker struct {
	mu               sync.Mutex
	calls            [][]string
	states, networks map[string]string
	addr, vnc, fail  string
}

func values(args []string, flag string) []string {
	var out []string
	for i, arg := range args {
		if arg == flag && i+1 < len(args) {
			out = append(out, args[i+1])
		}
	}
	return out
}

func secrets(args []string) (token, password string) {
	for _, kv := range values(args, "--env") {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "RUNNER_TOKEN":
			token = v
		case "VNC_PASSWORD":
			password = v
		}
	}
	return
}

func (f *fakeDocker) commands(prefix ...string) [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var calls [][]string
	for _, args := range f.calls {
		if len(args) >= len(prefix) && slices.Equal(args[:len(prefix)], prefix) {
			calls = append(calls, args)
		}
	}
	return calls
}

func (f *fakeDocker) Run(ctx context.Context, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, slices.Clone(args))
	if args[0] == f.fail {
		return nil, errors.New("sensitive Docker failure")
	}
	last := args[len(args)-1]
	switch args[0] {
	case "ps":
		name := strings.TrimSuffix(strings.TrimPrefix(values(args, "--filter")[0], "name=^/"), "$")
		name = strings.ReplaceAll(name, `\.`, ".")
		if state, ok := f.states[name]; ok {
			return []byte(strings.TrimPrefix(name, "yumibot-") + " " + state + "\n"), nil
		}
	case "network":
		switch args[1] {
		case "inspect":
			if f.networks[last] == "" {
				return nil, errors.New("network missing")
			}
			return []byte(f.networks[last]), nil
		case "create":
			f.networks[last] = "bridge false"
		}
	case "run":
		name := values(args, "--name")[0]
		if f.states[name] != "" {
			return nil, errors.New("duplicate container")
		}
		f.states[name] = "running"
	case "port":
		if last == "8080/tcp" {
			return []byte(f.addr + "\n"), nil
		}
		if last == "5900/tcp" {
			return []byte(f.vnc + "\n"), nil
		}
		return nil, errors.New("unknown port")
	case "pause":
		f.states[last] = "paused"
	case "unpause":
		f.states[last] = "running"
	case "stop":
		f.states[last] = "exited"
	case "rm":
		delete(f.states, last)
	default:
		return nil, fmt.Errorf("unexpected command %s", args[0])
	}
	return nil, ctx.Err()
}

func setup(t *testing.T, cfg Config) (*Manager, *fakeDocker) {
	t.Helper()
	f := &fakeDocker{states: map[string]string{}, networks: map[string]string{}, vnc: "127.0.0.1:43199"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			t.Errorf("unexpected URL %s", r.URL.Path)
		}
		for _, args := range f.commands("run") {
			token, _ := secrets(args)
			if token != "" && r.Header.Get("Authorization") == "Bearer "+token {
				w.WriteHeader(http.StatusOK)
				return
			}
		}
		t.Error("missing runner bearer")
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	f.addr = srv.Listener.Addr().String()
	cfg.DockerBin = f
	if cfg.DataDir == "" {
		cfg.DataDir = t.TempDir()
	}
	return NewManager(cfg), f
}

func TestTigerVNCStartup(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		src, err := os.ReadFile(filepath.Join("..", "..", "docker", name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(src), "\\\n", " ")
	}
	image, entry := read("Dockerfile.sandbox"), read("entrypoint.sh")
	for _, pkg := range []string{"tigervnc-standalone-server", "tigervnc-tools", "x11-utils", "xfce4"} {
		if !slices.Contains(strings.Fields(image), pkg) {
			t.Errorf("missing package %s", pkg)
		}
	}
	if !strings.Contains(image, "\nUSER ubuntu\n") || strings.Contains(image, "VNC_PASSWORD") {
		t.Error("sandbox must run as ubuntu with a runtime-only VNC password")
	}
	for _, old := range []string{"xvfb", "x11vnc"} {
		if strings.Contains(strings.ToLower(image+entry), old) {
			t.Errorf("unexpected legacy server %s", old)
		}
	}

	// Keep the password on stdin and out of all desktop process environments.
	for _, step := range []string{
		`: "${VNC_PASSWORD:?VNC_PASSWORD required}"`,
		"export -n RUNNER_TOKEN VNC_PASSWORD", "umask 077", "XDG_RUNTIME_DIR=$(mktemp -d)",
		`passwd_file="$XDG_RUNTIME_DIR/passwd"`,
		`printf '%s\n' "$VNC_PASSWORD" | tigervncpasswd -f > "$passwd_file"`,
		"unset VNC_PASSWORD", `chmod 0600 "$passwd_file"`,
	} {
		before, after, found := strings.Cut(entry, step+"\n")
		if !found {
			t.Fatalf("missing or misplaced startup step %q", step)
		}
		if strings.Contains(before, "VNC_PASSWORD") {
			t.Fatalf("unexpected password reference before %q", step)
		}
		entry = after
	}
	if strings.Contains(entry, "VNC_PASSWORD") {
		t.Fatal("VNC password referenced after setup")
	}
	server, _, found := strings.Cut(strings.TrimSpace(entry), "\n")
	if !found || !strings.HasPrefix(server, `Xtigervnc "$DISPLAY" `) || !strings.HasSuffix(server, " &") {
		t.Fatal("expected Xtigervnc to start in the background")
	}
	for _, flag := range []string{
		"-geometry 1600x900", "-depth 24", "-nolisten tcp", "-noreset", "-rfbport 5900",
		"-localhost=0", "-SecurityTypes VncAuth", `-PasswordFile "$passwd_file"`,
		"-AlwaysShared=1", "-AcceptSetDesktopSize=1",
	} {
		if !strings.Contains(server, " "+flag+" ") {
			t.Errorf("missing Xtigervnc option %q", flag)
		}
	}
}

func TestTigerVNCResize(t *testing.T) {
	// TigerVNC offers only VncAuth. The browser must see only the local
	// no-auth handshake, with ClientInit as the first byte sent upstream.
	desktop, host := authenticateDesktop(t, "\x01\x02")
	browser := connectBrowser(t, host)
	if err := expect(desktop, "\x01"); err != nil {
		t.Fatal("missing ClientInit")
	}
	pass := func(from, to net.Conn, name, data string) {
		t.Helper()
		if _, err := io.WriteString(from, data); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		if err := expect(to, data); err != nil {
			t.Fatalf("%s did not pass through unchanged", name)
		}
	}
	const (
		initial     = "\x06\x40\x03\x84" // 1600x900
		resized     = "\x07\x80\x04\x38" // 1920x1080
		extended    = "\xff\xff\xfe\xcc" // ExtendedDesktopSize (-308)
		zero        = "\x00\x00\x00\x00"
		pixelFormat = "\x20\x18\x00\x01\x00\xff\x00\xff\x00\xff\x10\x08" + zero
		screen      = "\x00\x00\x00\x01" + zero + resized + zero // ID, origin, size, flags
	)
	pass(desktop, browser, "ServerInit", initial+pixelFormat+"\x00\x00\x00\x03VNC")
	pass(browser, desktop, "SetEncodings", "\x02\x00\x00\x01"+extended)
	pass(browser, desktop, "SetDesktopSize", "\xfb\x00"+resized+"\x01\x00"+screen)
	// One rectangle, reason 1 (client request), result 0 (success).
	pass(desktop, browser, "ExtendedDesktopSize", "\x00\x00\x00\x01\x00\x01\x00\x00"+resized+extended+"\x01\x00\x00\x00"+screen)
}

func TestRuntimeIsolation(t *testing.T) {
	for _, skills := range []string{"", t.TempDir()} {
		t.Run(fmt.Sprintf("skills=%t", skills != ""), func(t *testing.T) {
			m, f := setup(t, Config{SkillsDir: skills, MemoryMB: 1536, CPUs: 1.25, GatewayHost: "gateway.local", DelegateHost: "delegate.local"})
			var _ control.Config = control.Config{Acquire: m.Acquire}
			ctx := t.Context()
			client, done, err := m.Acquire(ctx, "u1", "box")
			if err != nil {
				t.Fatal(err)
			}
			defer done()
			if err := client.Health(ctx); err != nil {
				t.Fatal(err)
			}
			addr, pw, closeVNC, err := m.AcquireVNC(ctx, "u1")
			if err != nil {
				t.Fatal(err)
			}
			defer closeVNC()
			if addr != f.vnc || pw == "" {
				t.Fatal("bad VNC endpoint")
			}
			net := f.commands("network", "create")
			if len(net) != 1 || !slices.Equal(net[0], []string{"network", "create", "--driver", "bridge", "--opt", "com.docker.network.bridge.enable_icc=false", "yumibot-net-u1"}) {
				t.Fatal(net)
			}
			runs := f.commands("run")
			if len(runs) != 1 {
				t.Fatal("expected one container")
			}
			token, password := secrets(runs[0])
			if len(token) < 32 || len(password) < 8 || token == password || password != pw {
				t.Fatal("missing or reused sandbox secret")
			}
			base := filepath.Join(m.cfg.DataDir, "users", "u1")
			want := []string{"run", "-d", "--name", "yumibot-u1", "--hostname", "yumibot-desktop", "--label", "yumibot.user=u1", "--network", "yumibot-net-u1",
				"--user", "ubuntu", "--security-opt", "no-new-privileges:true", "--cap-drop", "ALL",
				"--pids-limit", "1024", "--memory", "1536m", "--shm-size", "512m", "--cpus", "1.25", "--log-driver", "json-file", "--log-opt", "max-size=10m", "--log-opt", "max-file=3",
				"-p", "127.0.0.1:0:8080", "-p", "127.0.0.1:0:5900", "--env", "RUNNER_TOKEN=" + token, "--env", "VNC_PASSWORD=" + password,
				"--add-host", "gateway.local:host-gateway", "--add-host", "delegate.local:host-gateway",
				"-v", base + "/workspace:/workspace", "-v", base + "/home:/home/ubuntu"}
			if skills != "" {
				want = append(want, "-v", skills+":/opt/yumibot/skills:ro")
			}
			want = append(want, "yumibot-sandbox:latest")
			if !slices.Equal(runs[0], want) {
				t.Fatal("docker run differs from isolated configuration")
			}
			for _, mount := range values(runs[0], "-v") {
				if strings.Contains(mount, "docker.sock") || strings.Contains(mount, "/mnt/c") || strings.HasPrefix(mount, os.Getenv("HOME")+":") || strings.HasPrefix(mount, m.cfg.DataDir+":") {
					t.Fatal(mount)
				}
			}
			if _, err := m.Wake(ctx, "u2"); err != nil {
				t.Fatal(err)
			}
			second := f.commands("run")[1]
			token2, password2 := secrets(second)
			if token == token2 || password == password2 || values(second, "--network")[0] != "yumibot-net-u2" {
				t.Fatal("users share credentials or network")
			}
		})
	}
}

func TestRejectUnsafeMountsAndNetwork(t *testing.T) {
	ctx := t.Context()
	data := t.TempDir()
	for _, skills := range []string{data, "/", os.Getenv("HOME"), "/var/run/docker.sock", "/mnt/c", filepath.Join(data, "users", "u", "workspace")} {
		m, f := setup(t, Config{DataDir: data, SkillsDir: skills})
		if _, err := m.Wake(ctx, "u"); err == nil || len(f.commands("run")) != 0 {
			t.Fatalf("unsafe mount %q", skills)
		}
	}
	m, f := setup(t, Config{})
	for _, id := range []string{"", ".", "..", "../other", "u/../../outside", "u:/tmp", "bad\nuser"} {
		if _, err := m.Wake(ctx, id); err == nil || m.WorkspaceDir(id) != "" {
			t.Fatalf("unsafe id %q", id)
		}
	}
	if len(f.commands()) != 0 {
		t.Fatal("reached Docker")
	}
	f.networks["yumibot-net-u"] = "bridge true"
	if _, err := m.Wake(ctx, "u"); err == nil || len(f.commands("run")) != 0 {
		t.Fatal("unsafe network reused")
	}
}

func state(t *testing.T, m *Manager, user string, want contract.SandboxState) {
	t.Helper()
	info, err := m.Status(t.Context(), user)
	if err != nil || info.UserID != user || info.ID != "yumibot-"+user || info.State != want {
		t.Fatalf("wanted %s, got %+v, %v", want, info, err)
	}
}

func TestPersistenceAndLimits(t *testing.T) {
	ctx := t.Context()
	m, f := setup(t, Config{PidsLimit: 192, LogMaxSize: "2m", LogMaxFile: "5", IdlePauseAfter: time.Minute, IdleStopAfter: 3 * time.Minute})
	now := time.Now()
	m.now = func() time.Time { return now }
	step := func(elapsed time.Duration, want contract.SandboxState) {
		t.Helper()
		now = now.Add(elapsed)
		if err := m.Reap(ctx); err != nil {
			t.Fatal(err)
		}
		state(t, m, "alice", want)
	}
	state(t, m, "alice", contract.SandboxStopped)
	_, release, err := m.Acquire(ctx, "alice", "box")
	if err != nil {
		t.Fatal(err)
	}
	run := f.commands("run")[0]
	if !slices.Equal(values(run, "--pids-limit"), []string{"192"}) || !slices.Equal(values(run, "--log-opt"), []string{"max-size=2m", "max-file=5"}) {
		t.Fatal("custom limits ignored")
	}
	files := []string{filepath.Join(m.WorkspaceDir("alice"), "report"), filepath.Join(m.cfg.DataDir, "users", "alice", "home", "settings")}
	for _, path := range files {
		if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	step(time.Hour, contract.SandboxRunning)
	_, _, disconnect, err := m.AcquireVNC(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	release()
	release()
	step(time.Hour, contract.SandboxRunning)
	if _, err := m.Reset(ctx, "alice"); err == nil {
		t.Fatal("reset interrupted VNC")
	}
	if len(f.commands("pause"))+len(f.commands("stop")) != 0 {
		t.Fatal("reaped active session")
	}
	disconnect()
	disconnect()
	step(time.Minute-time.Second, contract.SandboxRunning)
	step(time.Second, contract.SandboxPaused)
	_, release, err = m.Acquire(ctx, "alice", "box")
	if err != nil {
		t.Fatal(err)
	}
	state(t, m, "alice", contract.SandboxRunning)
	if len(f.commands("unpause")) != 1 || len(f.commands("run")) != 1 {
		t.Fatal("warm wake recreated desktop")
	}
	release()
	step(time.Minute, contract.SandboxPaused)
	step(2*time.Minute, contract.SandboxStopped)
	if len(f.commands("stop")) != 1 {
		t.Fatal("did not stop idle desktop")
	}
	_, _, disconnect, err = m.AcquireVNC(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	state(t, m, "alice", contract.SandboxRunning)
	disconnect()
	if _, err := m.Reset(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	state(t, m, "alice", contract.SandboxRunning)
	runs := f.commands("run")
	if len(runs) != 3 {
		t.Fatal(len(runs))
	}
	seen := map[string]bool{}
	for _, args := range runs {
		token, pw := secrets(args)
		if seen[token] || seen[pw] || !slices.Equal(values(args, "-v"), values(run, "-v")) {
			t.Fatal("lost mounts or reused secrets")
		}
		seen[token], seen[pw] = true, true
	}
	for _, path := range files {
		if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
			t.Fatal(path, err)
		}
	}
}

func TestWarmLimitLRU(t *testing.T) {
	m, _ := setup(t, Config{IdlePauseAfter: time.Minute, IdleStopAfter: time.Hour, MaxWarm: 1})
	now := time.Now()
	m.now = func() time.Time { return now }
	for _, user := range []string{"one", "two", "one"} {
		if _, err := m.Wake(t.Context(), user); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	if err := m.Reap(t.Context()); err != nil {
		t.Fatal(err)
	}
	state(t, m, "one", contract.SandboxPaused)
	state(t, m, "two", contract.SandboxStopped)
}

func TestConcurrentAcquires(t *testing.T) {
	m, f := setup(t, Config{IdlePauseAfter: time.Nanosecond, IdleStopAfter: 2 * time.Nanosecond})
	ctx := t.Context()
	_, hold, err := m.Acquire(ctx, "user", "box")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			var release func()
			var err error
			if i%2 == 0 {
				_, release, err = m.Acquire(ctx, "user", "box")
			} else {
				_, _, release, err = m.AcquireVNC(ctx, "user")
			}
			if err != nil {
				t.Error(err)
				return
			}
			if err := m.Reap(ctx); err != nil {
				t.Error(err)
			}
			release()
			release()
		})
	}
	wg.Wait()
	if len(f.commands("run")) != 1 || len(f.commands("pause")) != 0 {
		t.Fatal("unexpected transition")
	}
	hold()
	if err := m.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	state(t, m, "user", contract.SandboxStopped)
}

func TestDockerFailureRecovery(t *testing.T) {
	m, f := setup(t, Config{IdlePauseAfter: time.Minute})
	ctx := t.Context()
	f.fail = "run"
	if _, err := m.Wake(ctx, "bob"); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatal(err)
	}
	f.fail = ""
	good := f.vnc
	f.vnc = "0.0.0.0:5900"
	if _, _, _, err := m.AcquireVNC(ctx, "bob"); err == nil {
		t.Fatal("non-loopback port accepted")
	}
	state(t, m, "bob", contract.SandboxStopped)
	if len(f.commands("rm", "-f", "yumibot-bob")) != 1 {
		t.Fatal("unusable container left running")
	}
	f.vnc = good
	if _, err := m.Wake(ctx, "bob"); err != nil {
		t.Fatal(err)
	}
	f.fail = "pause"
	m.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if err := m.Reap(ctx); err == nil {
		t.Fatal("pause failure lost")
	}
	state(t, m, "bob", contract.SandboxRunning)
	f.fail = ""
	if err := m.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	state(t, m, "bob", contract.SandboxPaused)
	// A new manager cannot reuse an unknown runner token.
	restarted := NewManager(m.cfg)
	if _, err := restarted.Wake(ctx, "bob"); err != nil {
		t.Fatal(err)
	}
	state(t, restarted, "bob", contract.SandboxRunning)
}

func TestReadinessCancellation(t *testing.T) {
	m, f := setup(t, Config{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cancel()
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	f.addr = srv.Listener.Addr().String()
	if _, _, err := m.Acquire(ctx, "waiting", "box"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled startup, got %v", err)
	}
	state(t, m, "waiting", contract.SandboxStopped)
}

func TestRuntimeUpdates(t *testing.T) {
	root := t.TempDir()
	m, f := setup(t, Config{SkillsRoot: root})
	now := time.Now()
	m.now = func() time.Time { return now }
	ctx := t.Context()
	if _, err := m.Wake(ctx, "user"); err != nil {
		t.Fatal(err)
	}
	if err := m.ValidateSkillsDir(t.TempDir()); err == nil {
		t.Fatal("allowed a directory outside the host skills root")
	}
	cfg := Config{MemoryMB: 2048, CPUs: 0.75, SkillsDir: root, IdlePauseAfter: time.Minute, IdleStopAfter: 2 * time.Minute}
	m.UpdateRuntime(cfg)
	now = now.Add(time.Minute)
	if err := m.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	state(t, m, "user", contract.SandboxPaused)
	now = now.Add(time.Minute)
	if err := m.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	state(t, m, "user", contract.SandboxStopped)
	if _, err := m.Wake(ctx, "user"); err != nil {
		t.Fatal(err)
	}
	run := f.commands("run")[1]
	if !slices.Equal(values(run, "--memory"), []string{"2048m"}) || !slices.Equal(values(run, "--cpus"), []string{"0.75"}) ||
		!slices.Contains(values(run, "-v"), root+":/opt/yumibot/skills:ro") {
		t.Fatal("cold start missed new configuration")
	}
	// Race publication against real start and reaping paths.
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			next := cfg
			if i%2 == 0 {
				next.MemoryMB, next.CPUs, next.SkillsDir = 1024, 1, ""
			}
			m.UpdateRuntime(next)
			if _, err := m.Wake(ctx, fmt.Sprintf("user%d", i)); err != nil {
				t.Error(err)
			}
			if err := m.Reap(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for _, run := range f.commands("run")[2:] {
		large := values(run, "--memory")[0] == "2048m"
		if large != (values(run, "--cpus")[0] == "0.75") || large != (len(values(run, "-v")) == 3) {
			t.Fatal("torn runtime snapshot")
		}
	}
}

func TestChromeWrapperDetachesInteractiveDesktop(t *testing.T) {
	wrapper, err := filepath.Abs(filepath.Join("..", "..", "docker", "chrome-wrapper.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "chrome.pid")
	fakeChrome := filepath.Join(dir, "fake-chrome")
	script := "#!/bin/sh\necho \"$$\" > " + pidFile + "\necho \"$*\"\nsleep 30\n"
	if err := os.WriteFile(fakeChrome, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	// Interactive launch must detach into its own session so killing the turn's
	// process group does not kill the desktop Chrome window.
	cmd := exec.Command("sh", wrapper, "https://www.baidu.com")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = append(os.Environ(), "YUMIBOT_CHROME_BIN="+fakeChrome)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pgid := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatalf("interactive wrapper exited with error: %v", err)
	}
	var chromePID int
	for range 40 {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && n > 0 {
				chromePID = n
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if chromePID == 0 {
		t.Fatal("detached fake chrome did not record pid")
	}
	t.Cleanup(func() { _ = syscall.Kill(chromePID, syscall.SIGKILL) })

	// Simulate turn-runner's end-of-turn process-group SIGKILL.
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	time.Sleep(50 * time.Millisecond)
	if err := syscall.Kill(chromePID, 0); err != nil {
		t.Fatalf("interactive chrome died after turn pgid SIGKILL: %v", err)
	}

	// Headless / CLI invocations must remain attached and return stdout cleanly.
	headlessChrome := filepath.Join(dir, "fake-headless")
	if err := os.WriteFile(headlessChrome, []byte("#!/bin/sh\necho \"attached:$*\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	hcmd := exec.Command("sh", wrapper, "--headless", "--dump-dom", "https://example.com")
	hcmd.Env = append(os.Environ(), "YUMIBOT_CHROME_BIN="+headlessChrome)
	out, err := hcmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "attached:") || !strings.Contains(string(out), "--headless") {
		t.Fatalf("headless chrome did not stay attached: err=%v out=%q", err, out)
	}
}
