package oauth

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jiwei/agent-sandbox/internal/contract"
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
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return false
	}
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0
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

// ACPModel contains only session metadata, never the slot or ACP session ID.
type ACPModel struct {
	ID, Name      string
	Efforts       []string
	DefaultEffort string
}

// DiscoverModels opens an empty ACP session without prompting the agent.
// The saved login belongs to the slot and outlives this short-lived process.
func (m *FlowManager) DiscoverModels(ctx context.Context, a store.Account) ([]ACPModel, error) {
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
	scanner := bufio.NewScanner(io.LimitReader(out, 2<<20))
	scanner.Buffer(nil, 2<<20)
	enc := json.NewEncoder(in)
	call := func(id int, method string, params map[string]any, result any) error {
		if enc.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}) != nil {
			return ErrFlow
		}
		for scanner.Scan() {
			var msg struct {
				ID     int
				Method string
				Result json.RawMessage
				Error  json.RawMessage
			}
			if json.Unmarshal(scanner.Bytes(), &msg) != nil || msg.Method != "" || msg.ID != id {
				continue // Ignore diagnostics and asynchronous notifications.
			}
			if len(msg.Error) != 0 || len(msg.Result) == 0 || json.Unmarshal(msg.Result, result) != nil {
				return ErrFlow
			}
			return nil
		}
		return ErrFlow
	}
	var init struct{ ProtocolVersion int }
	if call(1, "initialize", map[string]any{
		"protocolVersion": 1, "clientCapabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "yumibot", "version": "1.0.0"},
	}, &init) != nil || init.ProtocolVersion != 1 {
		return nil, ErrFlow
	}
	var session acpSession
	if call(2, "session/new", map[string]any{"cwd": workspace, "mcpServers": []any{}}, &session) != nil {
		return nil, ErrFlow
	}
	return session.models()
}

type acpChoice struct {
	Value, Name string
	Options     []struct{ Value, Name string }
}

type acpSession struct {
	Models struct {
		CurrentModelID  string
		AvailableModels []struct{ ModelID, Name string }
	}
	ConfigOptions []struct {
		ID, Category, Type, CurrentValue string
		Options                          []acpChoice
	}
}

var acpEffort = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

func (s acpSession) models() ([]ACPModel, error) {
	var models []ACPModel
	current := s.Models.CurrentModelID
	var efforts []string
	var selected string
	seen := make(map[string]bool)
	for _, cfg := range s.ConfigOptions {
		if cfg.Type != "" && cfg.Type != "select" {
			continue
		}
		isModel := cfg.ID == "model" || cfg.Category == "model"
		if isModel {
			current = cmp.Or(cfg.CurrentValue, current)
		} else {
			switch strings.ToLower(cmp.Or(cfg.Category, cfg.ID)) {
			case "thought_level", "thinking", "thinking_level", "effort", "reasoning_effort":
				selected = cfg.CurrentValue
			default:
				continue
			}
		}
		add := func(value, name string) {
			if isModel {
				if value != "" {
					models = append(models, ACPModel{ID: value, Name: name})
				}
			} else if acpEffort.MatchString(value) && !seen[value] {
				seen[value] = true
				efforts = append(efforts, value)
			}
		}
		for _, entry := range cfg.Options {
			add(entry.Value, entry.Name)
			for _, child := range entry.Options {
				add(child.Value, child.Name)
			}
		}
	}
	if len(models) == 0 {
		if s.Models.AvailableModels == nil {
			return nil, ErrFlow
		}
		for _, m := range s.Models.AvailableModels {
			models = append(models, ACPModel{ID: m.ModelID, Name: m.Name})
		}
	}
	for i, m := range models {
		// A session's thought_level describes only its selected model.
		if m.ID == current || (current == "" && len(models) == 1) {
			models[i].Efforts = efforts
			if slices.Contains(efforts, selected) {
				models[i].DefaultEffort = selected
			}
		}
	}
	return models, nil
}
