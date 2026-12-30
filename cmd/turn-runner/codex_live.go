package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

func liveCodexHome() (string, error) {
	if cache, err := os.UserCacheDir(); err == nil {
		base := filepath.Join(cache, "yumibot-codex-live")
		if os.MkdirAll(base, 0700) == nil {
			if home, err := os.MkdirTemp(base, "session-"); err == nil {
				return home, nil
			}
		}
	}
	return os.MkdirTemp("", "yumibot-codex-live-")
}

func liveCodexEnv(home string, spec contract.LiveCodexSpec) []string {
	env := []string{"CODEX_HOME=" + home, "CODEX_API_KEY=" + spec.ProxyLease, "NO_PROXY=*"}
	for _, kv := range childEnv() {
		key, _, _ := strings.Cut(kv, "=")
		switch key {
		case "PATH", "HOME", "LANG", "DISPLAY":
			env = append(env, kv)
		}
	}
	if spec.MCPToken != "" {
		env = append(env, "CODEX_MCP_TOKEN="+spec.MCPToken)
	}
	return env
}

func liveCodexArgs(spec contract.LiveCodexSpec) []string {
	args := []string{"app-server", "--stdio", "--strict-config",
		"--disable", "multi_agent", "--disable", "multi_agent_v2", "--disable", "memories",
		"-c", "agents.enabled=false", "-c", "memories.use_memories=false",
		"-c", `model_provider="yumibot"`,
		"-c", `model_providers.yumibot.name="YumiBot"`,
		"-c", "model_providers.yumibot.base_url=" + strconv.Quote(spec.GatewayURL),
		"-c", `model_providers.yumibot.env_key="CODEX_API_KEY"`,
		"-c", `model_providers.yumibot.wire_api="responses"`,
		"-c", "model_providers.yumibot.supports_websockets=false",
		"-c", "experimental_realtime_ws_base_url=" + strconv.Quote(spec.RealtimeURL),
	}
	if spec.Model != "" {
		args = append(args, "-c", "model="+strconv.Quote(spec.Model))
	}
	if spec.Effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+strconv.Quote(spec.Effort))
	}
	if spec.MCPURL != "" {
		// With approvalPolicy=never, Codex needs explicit approval for each
		// desktop tool even in the read-only sandbox.
		args = append(args, "-c", "mcp_servers.yumibot_desktop.url="+strconv.Quote(spec.MCPURL),
			"-c", `mcp_servers.yumibot_desktop.bearer_token_env_var="CODEX_MCP_TOKEN"`,
			"-c", `mcp_servers.yumibot_desktop.tools.desktop_inspect.approval_mode="approve"`,
			"-c", `mcp_servers.yumibot_desktop.tools.desktop_act.approval_mode="approve"`,
			"-c", `mcp_servers.yumibot_desktop.tools.desktop_annotate.approval_mode="approve"`)
	}
	return args
}

func codexFrames(r io.Reader) *bufio.Scanner {
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, contract.LiveCodexMaxFrame+1)
	return sc
}

func (s *runner) liveCodex(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	if err := rc.EnableFullDuplex(); err != nil {
		http.Error(w, "full duplex unavailable", http.StatusInternalServerError)
		return
	}
	// The response can finish with an open upload, including on a bad spec.
	w.Header().Set("Connection", "close")
	in := codexFrames(r.Body)
	var spec contract.LiveCodexSpec
	if !in.Scan() || !decodeLiveSpec(in.Bytes(), &spec) {
		http.Error(w, "invalid live codex spec", http.StatusBadRequest)
		return
	}
	home, err := liveCodexHome()
	if err != nil {
		http.Error(w, "cannot prepare codex", http.StatusInternalServerError)
		return
	}
	defer os.RemoveAll(home)

	cmd := exec.Command(s.codexBinary, liveCodexArgs(spec)...)
	cmd.Dir, cmd.Env = s.workspace, liveCodexEnv(home, spec)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Nil stderr goes directly to the null device. Own the stdout pipe so
	// Wait can reap the leader even if a descendant inherited its descriptors.
	out, childOut, err := os.Pipe()
	if err != nil {
		http.Error(w, "cannot prepare stdout", http.StatusInternalServerError)
		return
	}
	defer out.Close()
	cmd.Stdout = childOut
	childIn, stdin, err := os.Pipe()
	if err != nil {
		childOut.Close()
		http.Error(w, "cannot prepare stdin", http.StatusInternalServerError)
		return
	}
	defer stdin.Close()
	cmd.Stdin = childIn

	p := &run{parent: spec.RootTurnID, root: spec.RootTurnID}
	s.mu.Lock()
	if s.runs[spec.TurnID] != nil {
		s.mu.Unlock()
		childOut.Close()
		childIn.Close()
		http.Error(w, "duplicate turn", http.StatusConflict)
		return
	}
	err = cmd.Start()
	childIn.Close()
	childOut.Close()
	if err != nil {
		s.mu.Unlock()
		http.Error(w, "cannot start codex", http.StatusInternalServerError)
		return
	}
	p.pgid = cmd.Process.Pid
	s.runs[spec.TurnID] = p
	s.mu.Unlock()

	stop := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if p.pgid != 0 {
			syscall.Kill(-p.pgid, syscall.SIGKILL)
			p.pgid = 0
		}
	}
	unregister := context.AfterFunc(r.Context(), stop)
	defer unregister()
	var wg sync.WaitGroup
	wg.Go(func() {
		cmd.Wait()
		stop() // Also kill descendants if the leader exited on its own.
	})
	defer func() {
		stop()
		rc.SetReadDeadline(time.Now()) // Interrupt a pending request-body read.
		wg.Wait()
		s.mu.Lock()
		delete(s.runs, spec.TurnID)
		s.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "application/x-ndjson")
	if rc.Flush() != nil {
		return
	}
	// Absorb short bursts. If Codex stops consuming stdin entirely, bound
	// the wait so an upload cannot hide a disconnect indefinitely.
	queue := make(chan []byte, 16)
	wg.Go(func() {
		defer close(queue)
		defer stop()
		for in.Scan() && json.Valid(in.Bytes()) {
			frame := make([]byte, len(in.Bytes())+1)
			copy(frame, in.Bytes())
			frame[len(frame)-1] = '\n'
			select {
			case queue <- frame:
			case <-r.Context().Done():
				return
			case <-time.After(2 * time.Second):
				return
			}
		}
	})
	wg.Go(func() {
		defer stop()
		for frame := range queue {
			if _, err := stdin.Write(frame); err != nil {
				return
			}
		}
	})
	sc := codexFrames(out)
	for sc.Scan() && json.Valid(sc.Bytes()) {
		rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
		if _, err := w.Write(sc.Bytes()); err != nil {
			return
		}
		if _, err := w.Write([]byte{'\n'}); err != nil || rc.Flush() != nil {
			return
		}
	}
}

func decodeLiveSpec(line []byte, spec *contract.LiveCodexSpec) bool {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	return json.Valid(line) && dec.Decode(spec) == nil && spec.Validate() == nil
}
