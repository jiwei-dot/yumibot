package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

var liveSpec = contract.LiveCodexSpec{
	TurnID: "live", RootTurnID: "root", Model: "gpt-5.4", Effort: "high",
	GatewayURL: "http://127.0.0.1:1/openai/v1", ProxyLease: "test-lease",
	RealtimeURL: "ws://127.0.0.1:1/internal/live/realtime/ticket", WSTicket: "ticket",
	MCPURL: "http://127.0.0.1:1/internal/live/mcp", MCPToken: "test-desktop",
}

func TestLiveCodexDesktopApprovals(t *testing.T) {
	args := liveCodexArgs(liveSpec)
	for _, tool := range []string{"desktop_inspect", "desktop_act", "desktop_annotate"} {
		config := `mcp_servers.yumibot_desktop.tools.` + tool + `.approval_mode="approve"`
		if i := slices.Index(args, config); i < 1 || args[i-1] != "-c" {
			t.Errorf("missing -c %s", config)
		}
	}
	spec := liveSpec
	spec.MCPURL = ""
	for _, arg := range liveCodexArgs(spec) {
		if strings.HasPrefix(arg, "mcp_servers.yumibot_desktop.") {
			t.Errorf("unexpected desktop configuration without MCP URL: %s", arg)
		}
	}
}

type codexReady struct {
	PID, Child int
	Home       string
}

// The test executable doubles as the app-server. Its child holds stdout
// open even after the leader exits, as an MCP subprocess might.
func TestMain(m *testing.M) {
	if len(os.Args) < 2 || os.Args[1] != "app-server" {
		os.Exit(m.Run())
	}
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "PATH", "HOME", "CODEX_HOME", "CODEX_API_KEY", "CODEX_MCP_TOKEN", "NO_PROXY", "LANG", "DISPLAY":
		default:
			os.Exit(2)
		}
	}
	home := os.Getenv("CODEX_HOME")
	files, err := os.ReadDir(home)
	if err != nil || len(files) != 0 || os.Getenv("CODEX_API_KEY") != liveSpec.ProxyLease ||
		os.Getenv("CODEX_MCP_TOKEN") != liveSpec.MCPToken ||
		!slices.Contains(os.Args, `experimental_realtime_ws_base_url="`+liveSpec.RealtimeURL+`"`) ||
		strings.Contains(strings.Join(os.Args, " "), liveSpec.ProxyLease) {
		os.Exit(3)
	}
	child := exec.Command("sleep", "60")
	child.Stdout = os.Stdout
	if child.Start() != nil {
		os.Exit(4)
	}
	fmt.Fprint(os.Stderr, strings.Repeat("private", 1<<16))
	json.NewEncoder(os.Stdout).Encode(codexReady{os.Getpid(), child.Process.Pid, home})
	sc := codexFrames(os.Stdin)
	for sc.Scan() {
		if sc.Text() == `{"method":"exit"}` {
			os.Exit(0)
		}
		fmt.Println(sc.Text())
	}
	os.Exit(0)
}

func liveClient(t *testing.T, binary string) client {
	t.Helper()
	t.Setenv("RUNNER_TOKEN", "test-secret")
	t.Setenv("XAUTHORITY", "private")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	s := &runner{workspace: t.TempDir(), codexBinary: binary, runs: make(map[string]*run)}
	srv := httptest.NewServer(s.handler("test-secret", &desktop{}))
	srv.Client().Timeout = 10 * time.Second
	t.Cleanup(srv.Close)
	return client{srv, s.workspace}
}

func openLive(t *testing.T, c client) (*io.PipeWriter, *http.Response) {
	t.Helper()
	reader, writer := io.Pipe()
	t.Cleanup(func() { writer.Close() })
	go func() { json.NewEncoder(writer).Encode(liveSpec) }()
	resp := c.request(t, "POST", "/live/codex", auth, reader, 200)
	if resp.Header.Get("Content-Type") != "application/x-ndjson" {
		t.Fatal("wrong live content type")
	}
	return writer, resp
}

func TestLiveCodexLifecycle(t *testing.T) {
	for _, mode := range []string{"disconnect", "kill-tree", "exit", "malformed", "oversize"} {
		t.Run(mode, func(t *testing.T) {
			c := liveClient(t, os.Args[0])
			writer, resp := openLive(t, c)
			dec := json.NewDecoder(resp.Body)
			var ready codexReady
			if err := dec.Decode(&ready); err != nil {
				t.Fatalf("child failed environment/configuration checks: %v", err)
			}
			if ready.PID <= 0 || ready.Child <= 0 || filepath.Dir(ready.Home) != filepath.Join(os.Getenv("XDG_CACHE_HOME"), "yumibot-codex-live") {
				t.Fatal("invalid pid or cache directory")
			}
			for _, pid := range []int{ready.PID, ready.Child} {
				if group, err := syscall.Getpgid(pid); err != nil || group != ready.PID {
					t.Fatal("missing process in isolated group")
				}
			}
			if _, err := os.Stat(filepath.Join(ready.Home, "auth.json")); !os.IsNotExist(err) {
				t.Fatal("unexpected auth file")
			}
			for i := range 3 {
				msg := fmt.Sprintf(`{"id":%d,"method":"test"}`, i)
				fmt.Fprintln(writer, msg)
				var echo json.RawMessage
				if err := dec.Decode(&echo); err != nil || string(echo) != msg {
					t.Fatalf("echo %d: %v", i, err)
				}
			}
			c.request(t, "GET", "/runs/live/stream", auth, nil, 404)
			data, _ := json.Marshal(liveSpec)
			c.request(t, "POST", "/live/codex", auth, bytes.NewReader(data), 409)
			switch mode {
			case "disconnect":
				resp.Body.Close()
				writer.Close()
			case "kill-tree":
				c.request(t, "POST", "/runs/kill-tree/root", auth, nil, 200)
			case "exit":
				fmt.Fprintln(writer, `{"method":"exit"}`)
			case "malformed":
				fmt.Fprintln(writer, "{")
			case "oversize":
				fmt.Fprintln(writer, `{"data":"`+strings.Repeat("x", contract.LiveCodexMaxFrame)+`"}`)
			}
			deadline := time.Now().Add(4 * time.Second)
			for {
				_, err := os.Stat(ready.Home)
				if os.IsNotExist(err) && syscall.Kill(-ready.PID, 0) == syscall.ESRCH {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("group or CODEX_HOME survived: %v, %v", syscall.Kill(-ready.PID, 0), err)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if mode != "disconnect" && dec.Decode(new(any)) == nil {
				t.Fatal("unexpected trailing frame")
			}
		})
	}
}

func TestLiveCodexRejectsBadSpec(t *testing.T) {
	c := setup(t)
	c.request(t, "POST", "/live/codex", "", nil, 401)
	for _, change := range []func(*contract.LiveCodexSpec){
		func(s *contract.LiveCodexSpec) { s.ProxyLease = "" },
		func(s *contract.LiveCodexSpec) { s.RootTurnID = ".." },
		func(s *contract.LiveCodexSpec) { s.TurnID = "x/y" },
		func(s *contract.LiveCodexSpec) { s.Model = "gpt\n" },
		func(s *contract.LiveCodexSpec) { s.Effort = "high\x00" },
		func(s *contract.LiveCodexSpec) { s.WSTicket = "x\t" },
		func(s *contract.LiveCodexSpec) { s.MCPToken = "" },
		func(s *contract.LiveCodexSpec) { s.MCPURL = "http://user@host" },
		func(s *contract.LiveCodexSpec) { s.GatewayURL = "http://host:99999" },
		func(s *contract.LiveCodexSpec) { s.RealtimeURL = "https://host" },
		func(s *contract.LiveCodexSpec) { s.RealtimeURL = "ws://host/%0a" },
		func(s *contract.LiveCodexSpec) { s.RealtimeURL = "ws://host?secret=1" },
	} {
		bad := liveSpec
		change(&bad)
		data, _ := json.Marshal(bad)
		resp := c.request(t, "POST", "/live/codex", auth, bytes.NewReader(data), 400)
		body, _ := io.ReadAll(resp.Body)
		if bytes.Contains(body, []byte(liveSpec.ProxyLease)) {
			t.Fatal("lease in error")
		}
	}
	data, _ := json.Marshal(liveSpec)
	for _, suffix := range []string{`,"command":"sh"}`, `,"args":[]}`, `,"env":{}}`, `}{}`} {
		c.request(t, "POST", "/live/codex", auth, strings.NewReader(string(data[:len(data)-1])+suffix), 400)
	}
}

// Set YUMIBOT_TEST_CODEX_BINARY to the native Codex executable (or "codex"
// when the npm launcher's node is on the sandbox PATH). No model call.
func TestLiveCodexRealAppServer(t *testing.T) {
	binary := os.Getenv("YUMIBOT_TEST_CODEX_BINARY")
	if binary == "" {
		t.Skip("set YUMIBOT_TEST_CODEX_BINARY to smoke-test Codex")
	}
	c := liveClient(t, binary)
	writer, resp := openLive(t, c)
	fmt.Fprintln(writer, `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"yumibot","version":"1.0"}}}`)
	sc := bufio.NewScanner(resp.Body)
	var msg struct {
		ID     int
		Result struct{ UserAgent string }
	}
	if !sc.Scan() || json.Unmarshal(sc.Bytes(), &msg) != nil || msg.ID != 1 || msg.Result.UserAgent == "" {
		t.Fatalf("app-server initialize failed: %v", sc.Err())
	}
	homes, _ := filepath.Glob(filepath.Join(os.Getenv("XDG_CACHE_HOME"), "yumibot-codex-live", "session-*"))
	if len(homes) != 1 {
		t.Fatal("missing CODEX_HOME")
	}
	if _, err := os.Stat(filepath.Join(homes[0], "auth.json")); !os.IsNotExist(err) {
		t.Fatal("app-server wrote auth.json")
	}
}
