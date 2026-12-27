package engine

import (
	"encoding/json"
	"errors"
	"io"
	"iter"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

func buildInput() contract.RunBuildInput {
	return contract.RunBuildInput{
		Turn:   contract.Turn{ID: "child", ParentTurnID: "parent", RootTurnID: "root", Model: "example"},
		Prompt: "line one\n\"$(echo hello)\"", GatewayURL: "http://gateway:9000/",
		Lease: contract.Lease{Token: "turn-lease"},
	}
}

func TestBuildRunSpec(t *testing.T) {
	for _, k := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "XAI_API_KEY", "GEMINI_API_KEY", "RUNNER_TOKEN"} {
		t.Setenv(k, "host-only-secret")
	}
	for _, tc := range []struct {
		r       contract.EngineRunner
		command string
		args    []string
		env     map[string]string
	}{
		{Claude{}, "claude", []string{"-p", "--bare", "--verbose", "--output-format", "stream-json", "--include-partial-messages", "--dangerously-skip-permissions", "--model", "example"},
			map[string]string{"ANTHROPIC_BASE_URL": "http://gateway:9000/anthropic", "ANTHROPIC_API_KEY": "turn-lease"}},
		{Codex{}, "codex", []string{
			"-c", `model_provider="yumibot"`,
			"-c", `model_providers.yumibot.name="YumiBot"`,
			"-c", `model_providers.yumibot.base_url="http://gateway:9000/openai/v1"`,
			"-c", `model_providers.yumibot.env_key="CODEX_API_KEY"`,
			"-c", `model_providers.yumibot.wire_api="responses"`,
			"-c", "model_providers.yumibot.supports_websockets=false",
			"exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "--no-subagents", "--no-read-memories", "-C", "/workspace", "-m", "example", "-",
		}, map[string]string{"CODEX_API_KEY": "turn-lease"}},
		{Grok{}, "grok", []string{"-p", buildInput().Prompt, "--output-format", "stream-json", "--include-partial-messages", "--always-approve", "--sandbox", "disabled", "--no-memory", "--no-subagents", "--cwd", "/workspace", "-m", "example"},
			map[string]string{"XAI_BASE_URL": "http://gateway:9000/xai/v1", "XAI_API_KEY": "turn-lease", "OPENAI_BASE_URL": "http://gateway:9000/xai/v1", "OPENAI_API_KEY": "turn-lease"}},
		{Antigravity{}, "node", []string{"--input-type=module", "-e", geminiRequest},
			map[string]string{"GEMINI_BASE_URL": "http://gateway:9000/gemini", "GEMINI_API_KEY": "turn-lease", "GEMINI_MODEL": "example"}},
	} {
		t.Run(string(tc.r.Kind()), func(t *testing.T) {
			in := buildInput()
			spec, err := tc.r.BuildRunSpec(in)
			if err != nil {
				t.Fatal(err)
			}
			if spec.Command != tc.command || !slices.Equal(spec.Args, tc.args) || !maps.Equal(spec.Env, tc.env) {
				t.Fatalf("wrong spec: %+v", spec)
			}
			if spec.TurnID != "child" || spec.ParentTurnID != "parent" || spec.RootTurnID != "root" || (tc.command != "grok" && spec.Stdin != in.Prompt) {
				t.Fatal("lost attribution or prompt")
			}
			data, _ := json.Marshal(spec)
			if strings.Contains(string(data), "host-only-secret") || slices.Contains(spec.Args, "--strict-mcp-config") {
				t.Fatal("inherited credentials or delegation")
			}
			in.Turn.Model = ""
			in.SessionID = "prior"
			in.DelegateURL = "http://control:8081/mcp"
			spec, err = tc.r.BuildRunSpec(in)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(spec.Args, "--model") || slices.Contains(spec.Args, "-m") {
				t.Fatal("empty model override")
			}
			switch tc.r.Kind() {
			case contract.EngineClaude:
				i := slices.Index(spec.Args, "--resume")
				if i < 0 || !slices.Equal(spec.Args[i:len(spec.Args)-1], []string{"--resume", "prior", "--strict-mcp-config", "--mcp-config"}) {
					t.Fatal(spec.Args)
				}
				var config struct {
					MCPServers map[string]struct {
						Type, URL string
						Headers   map[string]string
					}
				}
				if err := json.Unmarshal([]byte(spec.Args[len(spec.Args)-1]), &config); err != nil {
					t.Fatal(err)
				}
				server := config.MCPServers["yumibot"]
				if len(config.MCPServers) != 1 || server.Type != "http" || server.URL != in.DelegateURL || server.Headers["Authorization"] != "Bearer turn-lease" {
					t.Fatal(config)
				}
			case contract.EngineCodex:
				want := []string{
					"-c", `model_provider="yumibot"`,
					"-c", `model_providers.yumibot.name="YumiBot"`,
					"-c", `model_providers.yumibot.base_url="http://gateway:9000/openai/v1"`,
					"-c", `model_providers.yumibot.env_key="CODEX_API_KEY"`,
					"-c", `model_providers.yumibot.wire_api="responses"`,
					"-c", "model_providers.yumibot.supports_websockets=false",
					"exec", "resume", "--json", "--dangerously-bypass-approvals-and-sandbox", "-c", `mcp_servers.yumibot.url="http://control:8081/mcp"`, "-c", `mcp_servers.yumibot.bearer_token_env_var="CODEX_MCP_TOKEN"`, "prior", "-",
				}
				if !slices.Equal(spec.Args, want) || spec.Stdin != in.Prompt || spec.Env["CODEX_MCP_TOKEN"] != "turn-lease" {
					t.Fatal(spec)
				}
			case contract.EngineGrok:
				if !slices.Equal(spec.Args[len(spec.Args)-2:], []string{"--resume", "prior"}) {
					t.Fatal(spec.Args)
				}
			case contract.EngineAntigravity:
				if spec.Env["GEMINI_MODEL"] == "" || !strings.Contains(geminiRequest, ":streamGenerateContent?alt=sse") {
					t.Fatal(spec)
				}
			}
		})
	}
}

func TestRejectInvalidInputs(t *testing.T) {
	for _, modify := range []func(*contract.RunBuildInput){
		func(in *contract.RunBuildInput) { in.GatewayURL = "" }, func(in *contract.RunBuildInput) { in.Lease.Token = "" },
		func(in *contract.RunBuildInput) { in.GatewayURL = "http://secret@example.com" }, func(in *contract.RunBuildInput) { in.DelegateURL = "file:///tmp/endpoint" },
		func(in *contract.RunBuildInput) { in.SessionID = "--config" },
	} {
		in := buildInput()
		modify(&in)
		if _, err := (Claude{}).BuildRunSpec(in); err == nil {
			t.Fatal("accepted invalid input")
		}
	}
}

func chunks(data string, code int) iter.Seq2[contract.RunChunk, error] {
	return func(yield func(contract.RunChunk, error) bool) {
		if !yield(contract.RunChunk{Stream: "stdout", Data: []byte(data[:len(data)/2])}, nil) ||
			!yield(contract.RunChunk{Stream: "stderr", Data: []byte("sensitive diagnostics")}, nil) ||
			!yield(contract.RunChunk{Stream: "stdout", Data: []byte(data[len(data)/2:])}, nil) {
			return
		}
		yield(contract.RunChunk{ExitCode: &code}, nil)
	}
}

func TestParseStream(t *testing.T) {
	for _, tc := range []struct {
		r                     contract.EngineRunner
		data, answer, session string
	}{
		{Claude{}, `{"type":"system","subtype":"init","session_id":"s"}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read"},{"type":"text","text":"hi"}]}}
{"type":"result","subtype":"success","result":"hi","session_id":"s"}`, "hi", "s"},
		{Codex{}, `{"type":"thread.started","thread_id":"t"}
{"type":"turn.started"}
{"type":"item.started","item":{"type":"command_execution","command":"ls"}}
{"type":"item.completed","item":{"type":"agent_message","phase":"commentary","text":"Working"}}
{"type":"item.completed","item":{"type":"agent_message","text":"完成"}}
{"type":"turn.completed"}`, "完成", "t"},
		{Grok{}, `{"type":"system","session_id":"g"}
{"type":"tool_use","tool_name":"read_file"}
{"type":"content_block_delta","delta":{"type":"text_delta","text":"OK"}}
{"type":"assistant","message":{"content":"OK"}}
{"type":"result","result":"OK"}`, "OK", "g"},
		{Antigravity{}, `data: {"candidates":[{"content":{"parts":[{"thought":true,"text":"private"},{"text":"one"}]}}]}

data: {"candidates":[{"content":{"parts":[{"text":" two"}]},"finishReason":"STOP"}]}
`, "one two", ""},
	} {
		t.Run(string(tc.r.Kind()), func(t *testing.T) {
			var answer, session string
			kinds := map[contract.TurnEventKind]int{}
			for ev, err := range tc.r.ParseStream("turn", chunks(tc.data, 0)) {
				if err != nil || ev.TurnID != "turn" || strings.Contains(ev.Text, "sensitive") {
					t.Fatal(ev, err)
				}
				kinds[ev.Kind]++
				if ev.Kind == contract.EventAnswer {
					answer += ev.Text
				}
				if ev.Kind == contract.EventStatus {
					session = ev.ProviderThreadID
				}
			}
			if answer != tc.answer || session != tc.session {
				t.Fatal(answer, session)
			}
			if session != "" && (kinds[contract.EventStatus] != 1 || kinds[contract.EventProgress] == 0 || kinds[contract.EventDetail] == 0) {
				t.Fatal(kinds)
			}
		})
	}
}

func TestStreamFailures(t *testing.T) {
	for _, r := range []contract.EngineRunner{Claude{}, Codex{}, Grok{}, Antigravity{}} {
		var got error
		for ev, err := range r.ParseStream("turn", chunks("", 19)) {
			if ev.Kind != contract.EventError {
				t.Fatal(ev)
			}
			got = err
		}
		if got == nil || !strings.Contains(got.Error(), "19") {
			t.Fatal("missing exit error")
		}
		count := 0
		for ev, err := range r.ParseStream("turn", chunks(`{"type":"error","error":{"message":"private"}}`, 0)) {
			if err != nil || ev.Kind != contract.EventError || strings.Contains(ev.Text, "private") {
				t.Fatal(ev, err)
			}
			count++
		}
		if count != 1 {
			t.Fatal(count)
		}
	}
	for _, fail := range []error{nil, io.ErrClosedPipe} {
		source := func(yield func(contract.RunChunk, error) bool) { yield(contract.RunChunk{}, fail) }
		var got error
		for _, err := range (Codex{}).ParseStream("t", source) {
			got = err
		}
		if fail == nil {
			fail = io.ErrUnexpectedEOF
		}
		if !errors.Is(got, fail) {
			t.Fatal(got)
		}
	}
	for _, err := range (Claude{}).ParseStream("t", chunks("malformed", 0)) {
		if err == nil {
			t.Fatal("invalid response succeeded")
		}
	}
	for range (Claude{}).ParseStream("t", chunks("{\"type\":\"system\",\"session_id\":\"s\"}\n", 0)) {
		break
	}
}

func TestResolve(t *testing.T) {
	reg := NewRegistry()
	for _, tc := range []struct {
		hint  contract.EngineKind
		mode  string
		want  contract.EngineKind
		model string
	}{
		{"", "auto", "claude", ""}, {"", "", "claude", ""}, {"", "codex:large", "codex", "large"}, {"", "grok", "grok", ""},
		{"antigravity", "auto", "antigravity", ""}, {"", "antigravity:gemini-pro", "antigravity", "gemini-pro"}, {"grok", "claude:large", "grok", ""}, {"codex", "codex:large", "codex", "large"},
	} {
		r, model, err := reg.Resolve(tc.hint, tc.mode)
		if err != nil || r.Kind() != tc.want || model != tc.model {
			t.Fatal(tc, r, model, err)
		}
	}
	for _, bad := range []string{"unknown", "gemini", "claude:", ":thing", "auto:large", "codex:--config"} {
		if _, _, err := reg.Resolve("", bad); err == nil {
			t.Fatal(bad)
		}
	}
	subset := NewRegistry(Antigravity{}, Grok{}, Codex{})
	r, _, err := subset.Resolve("", "auto")
	if err != nil || r.Kind() != contract.EngineCodex {
		t.Fatal(r, err)
	}
	if _, _, err := subset.Resolve("claude", "auto"); err == nil {
		t.Fatal("missing hint accepted")
	}
}

func TestEffortFlags(t *testing.T) {
	for _, tc := range []struct {
		engine contract.EngineRunner
		flag   string
	}{{Claude{}, "--effort"}, {Codex{}, "--effort"}, {Grok{}, "--reasoning-effort"}} {
		for _, session := range []string{"", "session-id"} {
			in := buildInput()
			in.SessionID = session
			in.Turn.Effort = "high"
			spec, err := tc.engine.BuildRunSpec(in)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.Index(spec.Args, tc.flag)
			if i < 0 || i+1 >= len(spec.Args) || spec.Args[i+1] != "high" || slices.Contains(spec.Args[i+1:], tc.flag) {
				t.Fatal(spec.Args)
			}
			if tc.engine.Kind() == contract.EngineCodex {
				pos := slices.Index(spec.Args, "exec")
				if pos < 0 || pos >= i || (session != "" && (spec.Args[pos+1] != "resume" || spec.Args[len(spec.Args)-2] != session)) || spec.Args[len(spec.Args)-1] != "-" {
					t.Fatal(spec.Args)
				}
			}
		}
	}
	for _, bad := range []string{"--config", "hi gh", "high\n", "x\x00", "é", "a;b"} {
		in := buildInput()
		in.Turn.Effort = bad
		if _, err := (Claude{}).BuildRunSpec(in); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
