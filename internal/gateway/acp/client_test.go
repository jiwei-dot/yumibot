package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const initReply = `{"id":1,"result":{"protocolVersion":1}}
{"id":2,"result":{"sessionId":"session"}}
`

func TestPrompt(t *testing.T) {
	input := initReply + `{"id":3,"result":{"configOptions":[{"id":"thought_level","options":[{"value":"low"},{"value":"high"}]}]}}
{"id":4,"result":{}}
{"method":"session/request_permission","id":"permission"}
{"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"summary"}}}}
{"method":"session/update","params":{"sessionId":"elsewhere","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"private"}}}}
{"method":"session/update","params":{"sessionId":"session","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"answer"}}}}
{"id":5,"result":{"stopReason":"end_turn","usage":{"inputTokens":2,"outputTokens":3,"thoughtTokens":4}}}
`
	var writes bytes.Buffer
	c := newClient(t.Context(), &writes, strings.NewReader(input))
	var events []Event
	usage, err := c.prompt(Request{"gemini-4-neon", "high", "Hello"}, func(e Event) error { events = append(events, e); return nil })
	if err != nil || usage == nil || *usage != (Usage{2, 3, 4}) || !slices.Equal(events, []Event{{"summary", "summary"}, {"answer", "answer"}}) {
		t.Fatal(err, usage, events)
	}
	lines := strings.Split(strings.TrimSpace(writes.String()), "\n")
	if len(lines) != 6 {
		t.Fatal(lines)
	}
	for i, want := range []string{`"clientCapabilities":{}`, `"cwd":"/scratch","mcpServers":[]`, `"configId":"model"`, `"configId":"thought_level"`, `"prompt":[{"text":"Hello","type":"text"}]`, `"result":{"outcome":{"outcome":"cancelled"}}`} {
		if !json.Valid([]byte(lines[i])) || !strings.Contains(lines[i], want) {
			t.Errorf("line %d: %s", i, lines[i])
		}
	}
}

func TestDiscoverEfforts(t *testing.T) {
	const replies = `{"id":1,"result":{"protocolVersion":1}}
{"id":2,"result":{"sessionId":"s","models":{"currentModelId":"first","availableModels":[{"modelId":"first"},{"modelId":"gemini-4-neon"}]},"configOptions":[{"id":"thought_level","currentValue":"low","options":[{"value":"low"}]}]}}
{"id":3,"result":{"configOptions":[{"id":"thought_level","currentValue":"high","options":[{"value":"--bad"},{"value":"high"},{"value":"high"}]}]}}
`
	var writes bytes.Buffer
	models, err := newClient(t.Context(), &writes, strings.NewReader(replies)).discover()
	if err != nil || len(models) != 2 || models[0].DefaultEffort != "low" || models[1].DefaultEffort != "high" || !slices.Equal(models[1].Efforts, []string{"high"}) || !strings.Contains(writes.String(), `"value":"gemini-4-neon"`) {
		t.Fatal(err, models, writes.String())
	}
}

func TestUnsupportedEffortAndErrors(t *testing.T) {
	for reply, want := range map[string]error{
		`{"id":3,"error":{"code":429,"message":"private"}}`: ErrRate,
		`{"id":3,"error":{"message":"RESOURCE_EXHAUSTED"}}`: ErrQuota,
		`{"id":3,"result":{"stopReason":"cancelled"}}`:      ErrProtocol,
		`{"method":"fs/read_text_file","id":"7"}`:           ErrProtocol,
		`{"id":3,"result":{"stopReason":"end_turn"}}`:       nil,
	} {
		var writes bytes.Buffer
		_, err := newClient(t.Context(), &writes, strings.NewReader(initReply+reply)).prompt(Request{Prompt: "a", Effort: "high"}, func(Event) error { return nil })
		if err != want || strings.Contains(writes.String(), "set_config_option") {
			t.Fatal(reply, err)
		}
	}
	used := 0
	got := BoundSummary(strings.Repeat("猫", 10000), &used)
	if !utf8.ValidString(got) || len(got) > 16<<10 || BoundSummary("猫", &used) != "" {
		t.Fatal("unbounded thought")
	}
}

const shellInit = `set -e
read -r init
echo '{"id":1,"result":{"protocolVersion":1}}'
read -r session
echo '{"id":2,"result":{"sessionId":"s"}}'
read -r prompt
`

func testSlot(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestToolAbortAndCancellation(t *testing.T) {
	for _, kind := range []string{"tool_call", "tool_call_update", "stop"} {
		t.Run(kind, func(t *testing.T) {
			dir := testSlot(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r := Runner{Command: func(dir string) *exec.Cmd {
				script := shellInit + `echo '{"method":"session/update","params":{"update":{"sessionUpdate":"` + kind + `","content":{"type":"text","text":"stop"}}}}'
read -r cancel
echo "$cancel" >cancel.json`
				if kind == "stop" {
					script = strings.Replace(script, `"stop"`, `"agent_message_chunk"`, 1)
				}
				cmd := exec.Command("sh", "-c", script)
				cmd.Dir = dir
				return cmd
			}}
			_, err := r.Run(ctx, dir, Request{Prompt: "test"}, Output{Emit: func(Event) error { cancel(); return nil }})
			want := ErrTool
			if kind == "stop" {
				want = context.Canceled
			}
			if !errors.Is(err, want) {
				t.Fatal(err)
			}
			msg, err := os.ReadFile(filepath.Join(dir, "cancel.json"))
			if err != nil || !strings.Contains(string(msg), `"method":"session/cancel"`) {
				t.Fatal(err, string(msg))
			}
			pinPath := filepath.Join(dir, "config/agents/chat.md")
			data, err := os.ReadFile(pinPath)
			info, _ := os.Stat(pinPath)
			if err != nil || string(data) != chatAgent || info.Mode().Perm() != 0600 {
				t.Fatal(err, string(data))
			}
		})
	}
}

func TestSlotSerialization(t *testing.T) {
	a, b := testSlot(t), testSlot(t)
	entered := make(chan string, 3)
	release := make(chan struct{})
	r := Runner{Command: func(dir string) *exec.Cmd {
		entered <- dir
		<-release
		return exec.Command("sh", "-c", shellInit+`echo '{"id":3,"result":{"stopReason":"end_turn"}}'`)
	}}
	done := make(chan error, 3)
	run := func(dir string) {
		_, err := r.Run(t.Context(), dir, Request{Prompt: "hi"}, Output{})
		done <- err
	}
	go run(a)
	if <-entered != a {
		t.Fatal()
	}
	go run(a)
	go run(b)
	select {
	case dir := <-entered:
		if dir != b {
			t.Fatal("concurrent writers on one slot")
		}
	case <-time.After(time.Second):
		t.Fatal("unrelated slot blocked")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if _, err := r.Run(ctx, a, Request{Prompt: "hi"}, Output{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	close(release)
	for range 3 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestWorkerIsolation(t *testing.T) {
	dir := testSlot(t)
	r := Runner{Image: DefaultImage}
	cmd := r.docker(dir, "name", "per-turn-secret")
	args := strings.Join(cmd.Args, " ")
	for _, want := range []string{"--rm -i --init --read-only", "--network=none", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=128", "--memory=1g", "--cpus=1", "/tmp:rw,noexec,size=64m", "/scratch:rw,size=64m", "-w /scratch", "-v " + dir + ":/slot:rw", "--agent chat --sandbox", "--disable-telemetry", "--include-default-customizations=false", "--gemini-dir /slot --app-data-dir antigravity-acp --cli_dir_name yumibot"} {
		if !strings.Contains(args, want) {
			t.Fatal(want, args)
		}
	}
	if strings.Count(args, "-v ") != 1 || strings.Contains(args, "per-turn-secret") || !slices.Contains(cmd.Env, "HTTPS_PROXY=per-turn-secret") {
		t.Fatal("unexpected mounts or proxy settings")
	}
	if err := os.Symlink(testSlot(t), filepath.Join(dir, "config")); err != nil {
		t.Fatal(err)
	}
	if pin(dir) == nil {
		t.Fatal("followed config symlink")
	}
}
