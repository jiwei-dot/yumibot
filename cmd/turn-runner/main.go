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
	workspace string
	mu        sync.Mutex
	runs      map[string]*run
}

type run struct {
	parent, root string
	pgid         int
	first, size  int
	chunks       []contract.RunChunk
	changed      chan struct{}
}

func newHandler(workspace, token string) http.Handler {
	s := &runner{workspace: workspace, runs: make(map[string]*run)}
	mux := http.NewServeMux()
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
func prepareSessions(dir, name string, private bool) error {
	if private {
		return os.Mkdir(filepath.Join(dir, "sessions"), 0700)
	}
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

func prepareGrok(cmd *exec.Cmd, spec contract.RunSpec) (func(), error) {
	dir, err := os.MkdirTemp("", "yumibot-grok-")
	if err != nil {
		return nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	if err = prepareSessions(dir, "grok-sessions", spec.Ephemeral); err == nil && spec.Env["YUMIBOT_MCP_URL"] != "" {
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
	err = prepareSessions(dir, "dsh-sessions", spec.Ephemeral || spec.ParentTurnID != "")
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

func (s *runner) openWorkDir(workDir string) (*os.File, error) {
	// Some CLIs also receive the original path in argv. Don't let ".."
	// resolve differently there when a component is a symlink.
	rel, err := filepath.Rel(s.workspace, filepath.Clean(workDir))
	if err != nil || !filepath.IsLocal(rel) || slices.Contains(strings.Split(workDir, "/"), "..") {
		return nil, os.ErrInvalid
	}
	root, err := os.OpenRoot(s.workspace)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := root.MkdirAll(rel, 0700); err != nil {
		return nil, err
	}
	return root.OpenFile(rel, os.O_RDONLY|syscall.O_DIRECTORY, 0)
}

func (s *runner) start(w http.ResponseWriter, r *http.Request) {
	var spec contract.RunSpec
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
	if err != nil || json.Unmarshal(body, &spec) != nil || spec.Command == "" ||
		(spec.Ephemeral && spec.WorkDir != "") ||
		spec.TurnID == "" || spec.TurnID == "." || spec.TurnID == ".." || strings.Contains(spec.TurnID, "/") {
		http.Error(w, "invalid run", http.StatusBadRequest)
		return
	}
	id := spec.TurnID
	p := &run{parent: spec.ParentTurnID, root: spec.RootTurnID, changed: make(chan struct{})}
	cmd := exec.Command(spec.Command, spec.Args...)
	cmd.Dir, cmd.Stdin = s.workspace, strings.NewReader(spec.Stdin)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8"}
	for _, key := range []string{"HOME", "DISPLAY", "XAUTHORITY", "XDG_RUNTIME_DIR"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	for key, value := range spec.Env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	switch {
	case spec.Ephemeral:
		cmd.Dir, err = os.MkdirTemp("", "yumibot-ephemeral-")
		if err != nil {
			http.Error(w, "cannot prepare temporary directory", http.StatusBadRequest)
			return
		}
		cmd.Env = slices.DeleteFunc(cmd.Env, func(entry string) bool {
			return strings.HasPrefix(entry, "DISPLAY=") || strings.HasPrefix(entry, "XAUTHORITY=")
		})
	case spec.WorkDir != "":
		dir, err := s.openWorkDir(spec.WorkDir)
		if err != nil {
			http.Error(w, "invalid working directory", http.StatusBadRequest)
			return
		}
		defer dir.Close()
		// Linux chdir runs before exec closes this descriptor. Pin the
		// validated directory through Start even if its name is replaced.
		cmd.Dir = fmt.Sprintf("/proc/self/fd/%d", dir.Fd())
	}
	cmd.Stdout, cmd.Stderr = output{s, p, "stdout"}, output{s, p, "stderr"}
	var cleanupCLI func()
	switch spec.Command {
	case "grok":
		cleanupCLI, err = prepareGrok(cmd, spec)
	case "dsh":
		cleanupCLI, err = prepareDSH(cmd, spec)
	}
	cleanup := func() {
		if cleanupCLI != nil {
			cleanupCLI()
		}
		if spec.Ephemeral {
			os.RemoveAll(cmd.Dir)
		}
	}
	if err != nil {
		cleanup()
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
	if p == nil {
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
