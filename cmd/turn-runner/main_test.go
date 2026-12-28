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
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

const auth = "Bearer test-secret"

type client struct {
	*httptest.Server
	dir string
}

func setup(t *testing.T) client {
	t.Helper()
	dir := t.TempDir()
	srv := httptest.NewServer(newHandler(dir, "test-secret"))
	srv.Client().Timeout = 5 * time.Second
	t.Cleanup(srv.Close)
	return client{srv, dir}
}

func (c client) request(t *testing.T, method, path, authorization string, body io.Reader, status int) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, c.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", authorization)
	resp, err := c.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != status {
		t.Fatalf("%s %s: got %d, want %d", method, path, resp.StatusCode, status)
	}
	return resp
}

func (c client) start(t *testing.T, spec contract.RunSpec) {
	t.Helper()
	body, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	resp := c.request(t, "POST", "/runs", auth, bytes.NewReader(body), http.StatusCreated)
	defer resp.Body.Close()
	var handle contract.RunHandle
	if err := json.NewDecoder(resp.Body).Decode(&handle); err != nil || handle.TurnID != spec.TurnID {
		t.Fatalf("run handle: %v, %v", handle, err)
	}
}

func readChunk(t *testing.T, scanner *bufio.Scanner) contract.RunChunk {
	t.Helper()
	if !scanner.Scan() || scanner.Text() != "event: chunk" || !scanner.Scan() || !strings.HasPrefix(scanner.Text(), "data: ") {
		t.Fatalf("invalid SSE event %q: %v", scanner.Text(), scanner.Err())
	}
	var chunk contract.RunChunk
	if err := json.Unmarshal(scanner.Bytes()[6:], &chunk); err != nil {
		t.Fatal(err)
	}
	if !scanner.Scan() || scanner.Text() != "" {
		t.Fatal("missing SSE separator")
	}
	return chunk
}

func (c client) collect(t *testing.T, id string) []contract.RunChunk {
	t.Helper()
	resp := c.request(t, "GET", "/runs/"+id+"/stream", auth, nil, 200)
	defer resp.Body.Close()
	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("stream type %q", got)
	}
	scanner := bufio.NewScanner(resp.Body)
	var chunks []contract.RunChunk
	for {
		chunk := readChunk(t, scanner)
		chunks = append(chunks, chunk)
		if chunk.ExitCode != nil {
			if chunk.Stream != "" || chunk.Data != nil || scanner.Scan() || scanner.Err() != nil {
				t.Fatalf("invalid exit event or trailing content: %+v, %v", chunk, scanner.Err())
			}
			return chunks
		}
		if chunk.Stream != "stdout" && chunk.Stream != "stderr" {
			t.Fatalf("unexpected stream: %q", chunk.Stream)
		}
	}
}

func TestAuthAndHealth(t *testing.T) {
	c := setup(t)
	resp := c.request(t, "GET", "/health", "", nil, 200)
	b, err := io.ReadAll(resp.Body)
	if err != nil || string(b) != `{"status":"ok"}` || resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("health: %q, %v", b, err)
	}
	for _, token := range []string{"", "test-secret", "Bearer test-secrex", "Basic test-secret"} {
		c.request(t, "POST", "/runs", token, nil, 401)
		c.request(t, "GET", "/runs/x/stream", token, nil, 401)
		c.request(t, "POST", "/runs/kill-tree/x", token, nil, 401)
	}
	c.request(t, "GET", "/runs/x/stream", auth, nil, 404)
	for _, input := range []string{"{", "{}", `{"turn_id":"x","command":"/missing"}`, `{"turn_id":"x/y","command":"true"}`} {
		c.request(t, "POST", "/runs", auth, strings.NewReader(input), 400)
	}
}

func TestStreamReplayAndStdin(t *testing.T) {
	t.Setenv("RUNNER_TOKEN", "hidden")
	t.Setenv("VNC_PASSWORD", "hidden")
	t.Setenv("PRIVATE_TEST_VAR", "hidden")
	c := setup(t)
	spec := contract.RunSpec{
		TurnID: "run", RootTurnID: "run", Command: "/bin/sh",
		Args:  []string{"-c", `cat; printf '%s' "$PWD:$FOO:$RUNNER_TOKEN$VNC_PASSWORD$PRIVATE_TEST_VAR"; printf 'diagnostic' >&2`},
		Stdin: strings.Repeat("abc\x00é", 32000), Env: map[string]string{"FOO": "merged"},
	}
	c.start(t, spec)
	chunks := c.collect(t, "run")
	if code := *chunks[len(chunks)-1].ExitCode; code != 0 {
		t.Fatalf("exit code %d", code)
	}
	var out, diag bytes.Buffer
	for _, chunk := range chunks {
		if chunk.Stream == "stdout" {
			out.Write(chunk.Data)
		} else {
			diag.Write(chunk.Data)
		}
	}
	if out.String() != spec.Stdin+c.dir+":merged:" || diag.String() != "diagnostic" {
		t.Fatalf("incorrect stdin, workspace, environment or output: stdout size %d, stderr %q", out.Len(), diag.String())
	}
	if !reflect.DeepEqual(chunks, c.collect(t, "run")) {
		t.Fatal("replay differed after exit")
	}
	c.request(t, "POST", "/runs", auth, strings.NewReader(`{"turn_id":"run","command":"true"}`), 409)
}

func TestNonzeroExit(t *testing.T) {
	c := setup(t)
	c.start(t, contract.RunSpec{TurnID: "fail", Command: "/bin/sh", Args: []string{"-c", "exit 17"}})
	if chunks := c.collect(t, "fail"); len(chunks) != 1 || *chunks[0].ExitCode != 17 {
		t.Fatalf("unexpected events: %+v", chunks)
	}
}

func TestKillTree(t *testing.T) {
	c := setup(t)
	// The shell reaps its own child on TERM. The leaf ignores TERM, requiring
	// escalation. Reading each PID before cancellation also checks live flush.
	start := func(id, parent, root, script string) (int, int) {
		t.Helper()
		c.start(t, contract.RunSpec{TurnID: id, ParentTurnID: parent, RootTurnID: root,
			Command: "/bin/sh", Args: []string{"-c", script}})
		t.Cleanup(func() {
			c.request(t, "POST", "/runs/kill-tree/"+id, auth, nil, 200)
		})
		resp := c.request(t, "GET", "/runs/"+id+"/stream", auth, nil, 200)
		defer resp.Body.Close()
		first := readChunk(t, bufio.NewScanner(resp.Body))
		var pid, child int
		if _, err := fmt.Sscanf(string(first.Data), "%d %d", &pid, &child); err != nil || pid <= 0 {
			t.Fatalf("PID notification: %q, %v", first.Data, err)
		}
		if group, err := syscall.Getpgid(pid); err != nil || group != pid {
			t.Fatalf("group for %d: %d, %v", pid, group, err)
		}
		return pid, child
	}
	const waiting = `echo "$$ 0"; exec sleep 30`
	const subprocess = `sleep 30 & kid=$!; trap 'wait "$kid"; exit 42' TERM; echo "$$ $kid"; wait "$kid"`
	const stubborn = `trap '' TERM; echo "$$ 0"; exec sleep 30`
	root, _ := start("root", "", "root", waiting)
	parent, kid := start("parent", "root", "root", subprocess)
	child, _ := start("child", "parent", "root", waiting)
	leaf, _ := start("leaf", "child", "root", stubborn)
	other, _ := start("other", "missing", "root", waiting)
	if group, err := syscall.Getpgid(kid); err != nil || group != parent {
		t.Fatalf("subprocess not in parent group: %d, %v", group, err)
	}
	c.request(t, "POST", "/runs/kill-tree/parent", auth, nil, 200)
	for id, want := range map[string]int{"parent": 42, "child": -1, "leaf": -1} {
		chunks := c.collect(t, id)
		if got := *chunks[len(chunks)-1].ExitCode; got != want {
			t.Errorf("exit code for %s: got %d, want %d", id, got, want)
		}
	}
	for _, pid := range []int{parent, kid, child, leaf} {
		if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
			t.Errorf("process %d survived: %v", pid, err)
		}
	}
	for _, pid := range []int{root, other} {
		if err := syscall.Kill(pid, 0); err != nil {
			t.Errorf("unrelated process %d killed: %v", pid, err)
		}
	}
	c.request(t, "POST", "/runs/kill-tree/root", auth, nil, 200)
	for _, id := range []string{"root", "other"} {
		chunks := c.collect(t, id)
		if *chunks[len(chunks)-1].ExitCode != -1 {
			t.Fatalf("root cancellation missed %s", id)
		}
	}
}

func TestIsolatedGrokConfig(t *testing.T) {
	home, tmp, bin := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", tmp)
	t.Setenv("PATH", bin)
	cli := filepath.Join(bin, "grok")
	const script = `#!/bin/sh
set -eu
echo "$GROK_HOME"
if test -n "${YUMIBOT_MCP_URL:-}"; then
  test "$(stat -c %a "$GROK_HOME/config.toml")" = 600
  cat "$GROK_HOME/config.toml"
  echo session > "$GROK_HOME/sessions/checkpoint"
else
  test ! -e "$GROK_HOME/config.toml"
  cat "$GROK_HOME/sessions/checkpoint"
fi
`
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	c := setup(t)
	spec := contract.RunSpec{Command: "grok", TurnID: "first", Env: map[string]string{"YUMIBOT_MCP_URL": "http://control/mcp", "XAI_API_KEY": "unique-fake-lease"}}
	run := func() (string, string) {
		c.start(t, spec)
		chunks := c.collect(t, spec.TurnID)
		var output strings.Builder
		for _, chunk := range chunks {
			output.Write(chunk.Data)
		}
		if *chunks[len(chunks)-1].ExitCode != 0 {
			t.Fatal("Grok setup failed", output.String())
		}
		dir, body, ok := strings.Cut(output.String(), "\n")
		if !ok || filepath.Dir(dir) != tmp {
			t.Fatal("unexpected Grok home", dir)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("temporary config retained", err)
		}
		return dir, body
	}
	first, config := run()
	if strings.Contains(config, spec.Env["XAI_API_KEY"]) || !strings.Contains(config, `Authorization = "Bearer ${XAI_API_KEY}"`) || !strings.Contains(config, `url = "${YUMIBOT_MCP_URL}"`) || !strings.Contains(config, "[mcp_servers.yumibot]") {
		t.Fatal("expected secret-free config template")
	}
	spec.TurnID = "second"
	delete(spec.Env, "YUMIBOT_MCP_URL")
	second, body := run()
	if second == first || body != "session\n" {
		t.Fatal("lost session or reused config")
	}
	if err := os.Remove(cli); err != nil {
		t.Fatal(err)
	}
	c.request(t, "POST", "/runs", auth, strings.NewReader(`{"turn_id":"third","command":"grok","env":{"YUMIBOT_MCP_URL":"http://control/mcp"}}`), 400)
	if files, err := os.ReadDir(tmp); err != nil || len(files) != 0 {
		t.Fatal("failed launch left config files", files, err)
	}
}

func TestIsolatedDSHConfig(t *testing.T) {
	home, tmp, bin := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", tmp)
	t.Setenv("PATH", bin)
	cli := filepath.Join(bin, "dsh")
	const script = `#!/bin/sh
set -eu
test "$1" = headless && test "$2" = --patch || exit 1
test "$3" = "$DSH_HOME/runtime.yaml"
test "$4" = --json
test "$(stat -c %a "$DSH_HOME")" = 700
test "$(stat -c %a "$3")" = 600
echo "$DSH_HOME"
cat "$3"
case "$5" in
  --session-id)
    test "$6" = prior && test "$7" = - || exit 1
    test "$(cat "$DSH_HOME/sessions/checkpoint")" = saved ;;
  -)
    if test -n "${YUMIBOT_MCP_URL:-}"; then
      test "$(readlink "$DSH_HOME/sessions")" = "$HOME/.local/share/yumibot/dsh-sessions"
      echo saved > "$DSH_HOME/sessions/checkpoint"
    else
      test ! -L "$DSH_HOME/sessions"
      test ! -e "$DSH_HOME/sessions/checkpoint"
      echo child > "$DSH_HOME/sessions/checkpoint"
    fi ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	c := setup(t)
	spec := contract.RunSpec{Command: "dsh", TurnID: "root", Args: []string{"headless", "--json", "-"},
		Env: map[string]string{"YUMIBOT_MCP_URL": "http://control/mcp", "DEEPSEEK_API_KEY": "unique-fake-lease",
			"YUMIBOT_DSH_MODEL": "custom-model", "YUMIBOT_DSH_EFFORT": "custom-effort"}}
	run := func() string {
		t.Helper()
		c.start(t, spec)
		chunks := c.collect(t, spec.TurnID)
		var out strings.Builder
		for _, chunk := range chunks {
			out.Write(chunk.Data)
		}
		dir, patch, ok := strings.Cut(out.String(), "\n")
		if !ok || filepath.Dir(dir) != tmp || *chunks[len(chunks)-1].ExitCode != 0 {
			t.Fatal("unexpected DSH launch", spec.TurnID)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("DSH home retained", err)
		}
		for _, value := range spec.Env {
			if value != "" && strings.Contains(patch, value) {
				t.Fatal("environment value in DSH patch")
			}
		}
		for _, ref := range []string{"model: !!js process.env.YUMIBOT_DSH_MODEL", "reasoningEffort: !!js process.env.YUMIBOT_DSH_EFFORT", "provider: deepseek-official"} {
			if !strings.Contains(patch, ref) {
				t.Fatal("missing DSH configuration", ref)
			}
		}
		for _, id := range []string{"session-title-llm", "session-log-deepseek", "plugin-package-inventory-deepseek", "tool-workflow", "tool-agent-team", "tool-web", "tool-subagent", "tool-subagent-fork", "tool-subagent-control"} {
			if !strings.Contains(patch, "- id: "+id+"\n  disabled: true") {
				t.Fatal("plugin still enabled", id)
			}
		}
		return patch
	}
	patch := run()
	for _, ref := range []string{"mcp-yumibot", "transport: streamable-http", "url: !!js process.env.YUMIBOT_MCP_URL", `Authorization: !!js "'Bearer ' + process.env.DEEPSEEK_API_KEY"`} {
		if !strings.Contains(patch, ref) {
			t.Fatal("missing MCP configuration", ref)
		}
	}
	spec.TurnID, spec.ParentTurnID = "child", "root"
	delete(spec.Env, "YUMIBOT_MCP_URL")
	if patch := run(); strings.Contains(patch, "mcp") || strings.Contains(patch, "DEEPSEEK_API_KEY") {
		t.Fatal("MCP enabled without a delegate URL")
	}
	spec.TurnID, spec.ParentTurnID = "resume", ""
	spec.Args = []string{"headless", "--json", "--session-id", "prior", "-"}
	if strings.Contains(run(), "mcp") {
		t.Fatal("old MCP policy persisted across resume")
	}
	// Both a duplicate and an exec failure occur after the patch is written.
	body, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	c.request(t, "POST", "/runs", auth, bytes.NewReader(body), 409)
	if err := os.Remove(cli); err != nil {
		t.Fatal(err)
	}
	c.request(t, "POST", "/runs", auth, strings.NewReader(`{"turn_id":"missing","command":"dsh","args":["headless","-"]}`), 400)
	c.request(t, "POST", "/runs", auth, strings.NewReader(`{"turn_id":"invalid","command":"dsh"}`), 400)
	if files, err := os.ReadDir(tmp); err != nil || len(files) != 0 {
		t.Fatal("failed launch left DSH files", files, err)
	}
}

func (c client) runOutput(t *testing.T, spec contract.RunSpec) string {
	t.Helper()
	c.start(t, spec)
	chunks := c.collect(t, spec.TurnID)
	var out strings.Builder
	for _, chunk := range chunks {
		out.Write(chunk.Data)
	}
	if code := *chunks[len(chunks)-1].ExitCode; code != 0 {
		t.Fatalf("%s exited %d: %s", spec.TurnID, code, out.String())
	}
	return out.String()
}

func TestWorkDir(t *testing.T) {
	c := setup(t)
	t.Setenv("DISPLAY", ":1")
	t.Setenv("XAUTHORITY", "/tmp/auth")
	project := filepath.Join(c.dir, ".workspaces", "proj-1")
	for _, tc := range []struct{ id, dir, want string }{
		{"default", "", c.dir}, // setup substitutes a temp directory for /workspace.
		{"root", c.dir, c.dir},
		{"create", project, project},
		{"reuse", project + "/./", project},
	} {
		got := c.runOutput(t, contract.RunSpec{TurnID: tc.id, WorkDir: tc.dir,
			Command: "/bin/sh", Args: []string{"-c", `printf '%s' "$PWD:$DISPLAY:$XAUTHORITY"`}})
		if got != tc.want+"::1:/tmp/auth" {
			t.Fatalf("%s: unexpected workspace or desktop environment %q", tc.id, got)
		}
	}
}

func TestWorkDirRejectsEscape(t *testing.T) {
	c := setup(t)
	outside := t.TempDir()
	link := filepath.Join(c.dir, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../etc", c.dir + "/../etc", c.dir + "-sibling", outside, link, link + "/new", link + "/../new"} {
		body, err := json.Marshal(contract.RunSpec{TurnID: "escape", WorkDir: path, Command: "/bin/true"})
		if err != nil {
			t.Fatal(err)
		}
		c.request(t, "POST", "/runs", auth, bytes.NewReader(body), http.StatusBadRequest)
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("created files outside workspace: %v, %v", entries, err)
	}
}

func TestEphemeralWorkDir(t *testing.T) {
	c := setup(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("DISPLAY", ":1")
	t.Setenv("XAUTHORITY", "/tmp/auth")
	spec := contract.RunSpec{TurnID: "chat", Command: "/bin/sh", Ephemeral: true,
		Env: map[string]string{"DISPLAY": ":2", "XAUTHORITY": "override"},
		Args: []string{"-ec", `test -z "${DISPLAY+x}${XAUTHORITY+x}"
test "$(stat -c %a .)" = 700
echo temporary > output
printf %s "$PWD"`}}
	dir := c.runOutput(t, spec)
	if filepath.Dir(dir) != tmp || !strings.HasPrefix(filepath.Base(dir), "yumibot-ephemeral-") {
		t.Fatalf("unexpected temporary directory %q", dir)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("directory retained after exit: %v", err)
	}
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"turn_id":"both","ephemeral":true,"work_dir":"/workspace","command":"true"}`, 400},
		{`{"turn_id":"chat","ephemeral":true,"command":"true"}`, 409},
		{`{"turn_id":"missing","ephemeral":true,"command":"/missing"}`, 400},
		{`{"turn_id":"invalid","ephemeral":true,"command":"dsh"}`, 400},
	} {
		c.request(t, "POST", "/runs", auth, strings.NewReader(tc.body), tc.status)
	}
	if files, err := os.ReadDir(tmp); err != nil || len(files) != 0 {
		t.Fatalf("temporary files left behind: %v, %v", files, err)
	}
}

func TestEphemeralCleanupOnCancellation(t *testing.T) {
	c := setup(t)
	t.Setenv("TMPDIR", t.TempDir())
	c.start(t, contract.RunSpec{TurnID: "chat", Command: "/bin/sh", Ephemeral: true,
		Args: []string{"-c", `trap '' TERM; printf %s "$PWD"; exec sleep 30`}})
	resp := c.request(t, "GET", "/runs/chat/stream", auth, nil, 200)
	defer resp.Body.Close()
	stream := bufio.NewScanner(resp.Body)
	dir := string(readChunk(t, stream).Data)
	_, activeErr := os.Stat(dir)
	c.request(t, "POST", "/runs/kill-tree/chat", auth, nil, 200)
	exit := readChunk(t, stream)
	if exit.ExitCode == nil || *exit.ExitCode != -1 || activeErr != nil {
		t.Fatalf("unexpected cancellation: %+v, active directory error: %v", exit, activeErr)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("directory retained after cancellation: %v", err)
	}
}

func TestEphemeralSessions(t *testing.T) {
	c := setup(t)
	home, tmp, bin := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", tmp)
	t.Setenv("PATH", bin)
	const script = `#!/bin/sh
set -eu
sessions="${GROK_HOME:-${DSH_HOME}}/sessions"
test -d "$sessions"
test ! -L "$sessions"
echo private > "$sessions/checkpoint"
`
	for _, name := range []string{"grok", "dsh"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		c.runOutput(t, contract.RunSpec{TurnID: name, Command: name, Args: []string{"headless"}, Ephemeral: true,
			Env: map[string]string{"YUMIBOT_MCP_URL": "http://control/mcp"}})
	}
	for _, dir := range []string{home, tmp} {
		if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
			t.Fatalf("ephemeral sessions retained in %s: %v, %v", dir, files, err)
		}
	}
}
