// Command turn-runner is the authenticated process supervisor inside one sandbox.
package main

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

func main() {
	addr := flag.String("listen", ":8080", "HTTP listen address")
	workspace := flag.String("workspace", "/workspace", "working directory for runs")
	flag.Parse()
	token := os.Getenv("RUNNER_TOKEN")
	if token == "" {
		log.Fatal("RUNNER_TOKEN required")
	}
	s := http.Server{Addr: *addr, Handler: newHandler(*workspace, token), ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(s.ListenAndServe())
}

type runner struct {
	codexBinary string
	workspace   string
	mu          sync.Mutex
	runs        map[string]*run
}

type run struct {
	parent, root string
	pgid         int
	first, size  int
	chunks       []contract.RunChunk
	changed      chan struct{}
}

func newHandler(workspace, token string) http.Handler {
	return newHandlerWithDesktop(workspace, token, x11Ops{})
}

func newHandlerWithDesktop(workspace, token string, ops desktopOps) http.Handler {
	return newRunnerHandler(workspace, token, &desktop{ops: ops, a11yHelper: "/usr/local/bin/yumi-a11y"})
}

func newRunnerHandler(workspace, token string, d *desktop) http.Handler {
	s := &runner{workspace: workspace, codexBinary: "codex", runs: make(map[string]*run)}
	return s.handler(token, d)
}

func (s *runner) handler(token string, d *desktop) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /desktop/frame", d.frame)
	mux.HandleFunc("GET /desktop/a11y", d.a11y)
	mux.HandleFunc("POST /desktop/act", d.act)
	mux.HandleFunc("POST /desktop/control", d.control)
	mux.HandleFunc("POST /live/codex", s.liveCodex)
	mux.HandleFunc("POST /runs", s.start)
	mux.HandleFunc("GET /runs/{id}/stream", s.stream)
	mux.HandleFunc("POST /runs/kill-tree/{id}", s.killTree)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/health" {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"status":"ok"}`)
			return
		}
		if token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// Grok reads MCP settings only from disk. Store references, never values.
// Keep only the session store across runs, including policy changes, so
// --resume works without sharing configuration, logs or a leader socket.
const grokMCP = `[mcp_servers.yumibot]
url = "${YUMIBOT_MCP_URL}"
enabled = true
[mcp_servers.yumibot.headers]
Authorization = "Bearer ${XAI_API_KEY}"
`

// Keep checkpoints outside credential directories and per-run configuration.
func linkSessions(dir, name string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	sessions := filepath.Join(home, ".local", "share", "yumibot", name)
	if err := os.MkdirAll(sessions, 0700); err != nil {
		return err
	}
	return os.Symlink(sessions, filepath.Join(dir, "sessions"))
}

func prepareGrok(cmd *exec.Cmd, delegate bool) (func(), error) {
	dir, err := os.MkdirTemp("", "yumibot-grok-")
	if err != nil {
		return nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	if err = linkSessions(dir, "grok-sessions"); err == nil && delegate {
		err = os.WriteFile(filepath.Join(dir, "config.toml"), []byte(grokMCP), 0600)
	}
	if err != nil {
		cleanup()
		return nil, err
	}
	cmd.Env = append(cmd.Env, "GROK_HOME="+dir)
	return cleanup, nil
}

// Keep the patch static. DSH evaluates the expressions in the child process.
const dshPatch = `- id: agent-default-model
  config:
    provider: deepseek-official
    model: !!js process.env.YUMIBOT_DSH_MODEL
    reasoningEffort: !!js process.env.YUMIBOT_DSH_EFFORT
- id: session-title-llm
  disabled: true
- id: session-log-deepseek
  disabled: true
- id: plugin-package-inventory-deepseek
  disabled: true
- id: tool-workflow
  disabled: true
- id: tool-agent-team
  disabled: true
- id: tool-web
  disabled: true
- id: tool-subagent
  disabled: true
- id: tool-subagent-fork
  disabled: true
- id: tool-subagent-control
  disabled: true
`

const dshMCP = `- insert:
    - id: mcp-yumibot
      name: '@deepseek-ai/dsh-mcp-client'
      config:
        serverName: yumibot
        transport: streamable-http
        url: !!js process.env.YUMIBOT_MCP_URL
        headers:
          Authorization: !!js "'Bearer ' + process.env.DEEPSEEK_API_KEY"
        startupTimeoutMs: 8000
        toolCallTimeoutMs: 600000
`

func prepareDSH(cmd *exec.Cmd, spec contract.RunSpec) (func(), error) {
	if len(cmd.Args) < 2 || cmd.Args[1] != "headless" {
		return nil, fmt.Errorf("expected dsh headless")
	}
	dir, err := os.MkdirTemp("", "yumibot-dsh-")
	if err != nil {
		return nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	if spec.ParentTurnID == "" {
		err = linkSessions(dir, "dsh-sessions")
	} else {
		err = os.Mkdir(filepath.Join(dir, "sessions"), 0700)
	}
	patch := dshPatch
	if spec.Env["YUMIBOT_MCP_URL"] != "" {
		patch += dshMCP
	}
	path := filepath.Join(dir, "runtime.yaml")
	if err == nil {
		err = os.WriteFile(path, []byte(patch), 0600)
	}
	if err != nil {
		cleanup()
		return nil, err
	}
	cmd.Env = append(cmd.Env, "DSH_HOME="+dir)
	cmd.Args = slices.Insert(cmd.Args, 2, "--patch", path)
	return cleanup, nil
}

// Keep the runner token out of child processes, including the clipboard owner.
func childEnv() []string {
	env := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8"}
	for _, key := range []string{
		"HOME", "DISPLAY", "XAUTHORITY", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS",
		"ACCESSIBILITY_ENABLED", "GTK_MODULES", "QT_ACCESSIBILITY", "NO_AT_BRIDGE",
	} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func (s *runner) start(w http.ResponseWriter, r *http.Request) {
	var spec contract.RunSpec
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
	if err != nil || json.Unmarshal(body, &spec) != nil || spec.Command == "" ||
		spec.TurnID == "" || spec.TurnID == "." || spec.TurnID == ".." || strings.Contains(spec.TurnID, "/") {
		http.Error(w, "invalid run", http.StatusBadRequest)
		return
	}
	id := spec.TurnID
	p := &run{parent: spec.ParentTurnID, root: spec.RootTurnID, changed: make(chan struct{})}
	cmd := exec.Command(spec.Command, spec.Args...)
	cmd.Dir, cmd.Stdin = s.workspace, strings.NewReader(spec.Stdin)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = childEnv()
	for key, value := range spec.Env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	cmd.Stdout, cmd.Stderr = output{s, p, "stdout"}, output{s, p, "stderr"}
	cleanup := func() {}
	switch spec.Command {
	case "grok":
		cleanup, err = prepareGrok(cmd, spec.Env["YUMIBOT_MCP_URL"] != "")
	case "dsh":
		cleanup, err = prepareDSH(cmd, spec)
	}
	if err != nil {
		http.Error(w, "cannot prepare command", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	if s.runs[id] != nil {
		s.mu.Unlock()
		cleanup()
		http.Error(w, "duplicate turn", http.StatusConflict)
		return
	}
	if err := cmd.Start(); err != nil {
		s.mu.Unlock()
		cleanup()
		http.Error(w, "cannot start command", http.StatusBadRequest)
		return
	}
	p.pgid = cmd.Process.Pid
	s.runs[id] = p
	s.mu.Unlock()
	go func() {
		cmd.Wait() // os/exec drains both output writers before returning.
		code := cmd.ProcessState.ExitCode()
		s.mu.Lock()
		// A group can outlive its leader if children closed their stdio.
		syscall.Kill(-p.pgid, syscall.SIGKILL)
		p.pgid = 0
		s.mu.Unlock()
		cleanup()
		s.mu.Lock()
		defer s.mu.Unlock()
		p.append(contract.RunChunk{ExitCode: &code})
		time.AfterFunc(5*time.Minute, func() { s.expire(id) })
	}()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(contract.RunHandle{TurnID: id})
}

// Retain ancestry while a descendant can still be targeted by kill-tree.
func (s *runner) expire(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.runs {
		if p.parent == id {
			time.AfterFunc(5*time.Minute, func() { s.expire(id) })
			return
		}
	}
	delete(s.runs, id)
}

type output struct {
	s      *runner
	p      *run
	stream string
}

func (o output) Write(data []byte) (int, error) {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	o.p.append(contract.RunChunk{Stream: o.stream, Data: bytes.Clone(data)})
	return len(data), nil
}

// Bound replay memory independently of subprocess lifetime or reader speed.
func (p *run) append(chunk contract.RunChunk) {
	p.chunks = append(p.chunks, chunk)
	p.size += len(chunk.Data)
	for p.size > 4<<20 || len(p.chunks) > 4096 {
		p.size -= len(p.chunks[0].Data)
		p.chunks[0] = contract.RunChunk{}
		p.chunks = p.chunks[1:]
		p.first++
	}
	close(p.changed)
	p.changed = make(chan struct{})
}

func (s *runner) stream(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	p := s.runs[r.PathValue("id")]
	if p == nil || p.changed == nil { // Live streams have no replay history.
		s.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	next := p.first
	s.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	rc := http.NewResponseController(w)
	if rc.Flush() != nil {
		return
	}
	for {
		s.mu.Lock()
		i := next - p.first
		if i < 0 {
			s.mu.Unlock()
			return // A slow reader fell behind the replay window.
		}
		if i == len(p.chunks) {
			changed := p.changed
			s.mu.Unlock()
			select {
			case <-r.Context().Done():
				return
			case <-changed:
				continue
			}
		}
		chunk := p.chunks[i]
		s.mu.Unlock()
		data, _ := json.Marshal(chunk)
		if _, err := fmt.Fprintf(w, "event: chunk\ndata: %s\n\n", data); err != nil || rc.Flush() != nil || chunk.ExitCode != nil {
			return
		}
		next++
	}
}

func (s *runner) killTree(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	tree := map[string]bool{r.PathValue("id"): true}
	var groups []*run
	for prev := 0; prev != len(tree); {
		prev = len(tree)
		for id, p := range s.runs {
			if tree[p.parent] || tree[p.root] {
				tree[id] = true
			}
		}
	}
	for id := range tree {
		if p := s.runs[id]; p != nil && p.pgid != 0 {
			syscall.Kill(-p.pgid, syscall.SIGTERM)
			groups = append(groups, p)
		}
	}
	s.mu.Unlock()
	if len(groups) != 0 {
		time.Sleep(200 * time.Millisecond)
		s.mu.Lock()
		for _, p := range groups {
			if p.pgid != 0 {
				syscall.Kill(-p.pgid, syscall.SIGKILL)
			}
		}
		s.mu.Unlock()
	}
	w.WriteHeader(http.StatusOK)
}
