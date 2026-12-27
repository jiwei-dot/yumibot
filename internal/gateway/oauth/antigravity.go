package oauth

import (
	"bufio"
	"cmp"
	"context"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/acp"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
)

type cliLogin struct {
	dir    string
	stdin  io.WriteCloser
	cancel context.CancelFunc
	done   chan struct{}
	err    error // read only after done closes
}

func (p *cliLogin) discard() {
	p.cancel()
	<-p.done
	os.RemoveAll(p.dir)
}

var (
	ansiEscape = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]")
	googleLink = regexp.MustCompile(`https://accounts\.google\.com/[^[:space:][:cntrl:]<>"']+`)
)

// Only the sign-in URL crosses the process boundary. Keep draining both
// streams after the prompt so diagnostics can never block the child.
func scanLogin(r io.Reader, links chan<- string) {
	defer io.Copy(io.Discard, r)
	scanner := bufio.NewScanner(r)
	scanner.Split(bufio.ScanWords)
	for scanner.Scan() {
		link := googleLink.FindString(ansiEscape.ReplaceAllString(scanner.Text(), ""))
		u, err := url.Parse(link)
		if err == nil && u.Host == "accounts.google.com" && u.Fragment == "" {
			links <- link
			return
		}
	}
}

func (m *FlowManager) startAntigravity(ctx context.Context, f *flow, out Started) (Started, error) {
	// Reserve capacity before starting a process. Its lifetime is independent
	// of the HTTP request once the prompt has been delivered.
	p := &cliLogin{done: make(chan struct{})}
	f.cli, f.busy = p, true
	if !m.register(out.FlowID, f) {
		return Started{}, ErrFlow
	}
	link, err := m.launchLogin(ctx, f)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		delete(m.flows, out.FlowID)
		return Started{}, err
	}
	f.busy = false
	go m.watchLogin(out.FlowID, f)
	out.AuthorizeURL, out.CallbackKind, out.ExpiresAt = link, "code", f.expires
	return out, nil
}

func (m *FlowManager) antigravityCommand(ctx context.Context, dir string, login bool) (*exec.Cmd, error) {
	settings, err := m.db.Network()
	if err != nil {
		return nil, ErrFlow
	}
	bin := cmp.Or(os.Getenv("GATEWAY_ANTIGRAVITY_BIN"), "antigravity")
	if strings.ContainsRune(bin, os.PathSeparator) {
		bin, err = filepath.Abs(bin)
		if err != nil {
			return nil, failure("antigravity_unavailable")
		}
	}
	args := []string{"acp"}
	if login {
		args = append(args, "--login")
	}
	args = append(args, "--gemini-dir", dir, "--app-data-dir", "antigravity-acp", "--cli_dir_name", "yumibot")
	cmd := m.command(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir, "PATH=/usr/local/bin:/usr/bin:/bin"}
	if proxy := settings.OutboundProxy; proxy != "" {
		cmd.Env = append(cmd.Env, "HTTPS_PROXY="+proxy, "HTTP_PROXY="+proxy, "https_proxy="+proxy, "http_proxy="+proxy)
	}
	cmd.WaitDelay = time.Second
	return cmd, nil
}

func (m *FlowManager) launchLogin(ctx context.Context, f *flow) (string, error) {
	p := f.cli
	root := filepath.Join(m.db.Dir(), "antigravity")
	if err := os.Mkdir(root, 0o700); err != nil && !os.IsExist(err) {
		return "", ErrFlow
	}
	if info, err := os.Lstat(root); err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return "", ErrFlow
	}
	p.dir = filepath.Join(root, f.account.ID)
	if os.Mkdir(p.dir, 0o700) != nil {
		return "", ErrFlow
	}
	lifetime, cancel := context.WithDeadline(context.Background(), f.expires)
	p.cancel = cancel
	cmd, err := m.antigravityCommand(lifetime, p.dir, true)
	if err != nil {
		cancel()
		os.RemoveAll(p.dir)
		return "", err
	}
	reader, writer := io.Pipe()
	cmd.Stdout, cmd.Stderr = writer, writer
	p.stdin, err = cmd.StdinPipe()
	if err != nil || cmd.Start() != nil {
		writer.Close()
		cancel()
		os.RemoveAll(p.dir)
		return "", failure("antigravity_unavailable")
	}
	links := make(chan string, 1)
	go scanLogin(reader, links)
	go func() {
		p.err = cmd.Wait()
		writer.Close()
		cancel()
		close(p.done)
	}()

	wait, stop := context.WithTimeout(ctx, 25*time.Second)
	defer stop()
	select {
	case link := <-links:
		if wait.Err() == nil && lifetime.Err() == nil {
			return link, nil
		}
		p.discard()
		return "", ErrFlow
	case <-wait.Done():
		p.discard()
		return "", failure("network_unreachable")
	case <-p.done:
		p.discard()
		return "", ErrFlow
	}
}

// Reap an abandoned login on expiry or early exit even without another request.
func (m *FlowManager) watchLogin(id string, f *flow) {
	<-f.cli.done
	m.mu.Lock()
	abandoned := m.flows[id] == f
	if abandoned {
		delete(m.flows, id)
	}
	m.mu.Unlock()
	if abandoned {
		f.cli.discard()
	}
}

func (m *FlowManager) finishAntigravity(ctx context.Context, f *flow, code string) (Completed, error) {
	p := f.cli
	saved := false
	defer func() {
		if !saved {
			p.discard()
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, p.cancel)
	defer stop()
	if _, err := io.WriteString(p.stdin, code+"\n"); err != nil {
		return Completed{}, ErrFlow
	}
	p.stdin.Close()
	<-p.done
	if !f.expires.After(time.Now()) {
		return Completed{}, failure("flow_expired")
	}
	if p.err != nil || ctx.Err() != nil {
		return Completed{}, failure("invalid_grant")
	}
	if err := m.db.PutAccount(f.account, &store.Credential{AntigravitySlot: f.account.ID}); err != nil {
		return Completed{}, ErrFlow
	}
	saved = true
	return Completed{AccountID: f.account.ID, Engine: f.account.Engine, Status: store.Healthy}, nil
}

func (m *FlowManager) AntigravityReady(a store.Account) bool {
	c, _, err := m.db.Credential(a)
	if err != nil || a.Engine != contract.EngineAntigravity || a.ID != c.AntigravitySlot || uuid.Validate(a.ID) != nil {
		return false
	}
	dir := filepath.Join(m.db.Dir(), "antigravity", a.ID)
	for _, path := range []string{filepath.Dir(dir), dir} {
		if info, err := os.Lstat(path); err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
			return false
		}
	}
	entries, err := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != "config" && e.Name() != ".acp-proxy.sock" {
			return err == nil
		}
	}
	return false
}

// Close is called after the control listener has drained.
func (m *FlowManager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, f := range m.flows {
		if f.cli != nil && !f.busy {
			delete(m.flows, id)
			f.cli.discard()
		}
	}
}

// DiscoverModels opens an empty ACP session without prompting the agent.
// The saved login belongs to the slot and outlives this short-lived process.
func (m *FlowManager) DiscoverModels(ctx context.Context, a store.Account) ([]acp.Model, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if a.Auth != contract.AuthOAuthSubscription || !m.AntigravityReady(a) {
		return nil, ErrFlow
	}
	dir := filepath.Join(m.db.Dir(), "antigravity", a.ID)
	cmd, err := m.antigravityCommand(ctx, dir, false)
	if err != nil {
		return nil, err
	}
	workspace, err := os.MkdirTemp("", "gateway-acp-*")
	if err != nil {
		return nil, ErrFlow
	}
	defer os.RemoveAll(workspace)
	// Resolve the relative app-data directory exactly as at login. Only the
	// session cwd and transient CLI files belong in the disposable workspace.
	cmd.Env = append(cmd.Env, "TMPDIR="+workspace)
	// A CLI launcher can leave descendants holding the stdio pipes open.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, ErrFlow
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, ErrFlow
	}
	defer out.Close()
	if cmd.Start() != nil {
		return nil, ErrFlow
	}
	defer func() {
		cmd.Cancel()
		cmd.Wait()
	}()
	stop := context.AfterFunc(ctx, func() { out.Close() })
	defer stop()
	return acp.DiscoverStdio(in, out, workspace)
}
