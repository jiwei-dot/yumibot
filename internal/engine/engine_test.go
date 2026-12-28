package engine

import (
	"encoding/json"
	"errors"
	"io"
	"iter"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jiwei-dot/yumibot/internal/contract"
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
			map[string]string{"GROK_XAI_API_BASE_URL": "http://gateway:9000/xai/v1", "XAI_API_KEY": "turn-lease"}},
		{Antigravity{}, "node", []string{"--input-type=module", "-e", antigravityRequest},
			map[string]string{"GATEWAY_URL": "http://gateway:9000", "ANTIGRAVITY_LEASE": "turn-lease", "ANTIGRAVITY_MODEL": "example", "ANTIGRAVITY_EFFORT": ""}},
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
			if strings.Contains(strings.Join(spec.Args, " "), in.Lease.Token) {
				t.Fatal("lease in argv")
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
						Type, URL     string
						HeadersHelper string
					}
				}
				if err := json.Unmarshal([]byte(spec.Args[len(spec.Args)-1]), &config); err != nil {
					t.Fatal(err)
				}
				server := config.MCPServers["yumibot"]
				if len(config.MCPServers) != 1 || server.Type != "http" || server.URL != in.DelegateURL || !strings.Contains(server.HeadersHelper, "process.env.CLAUDE_MCP_TOKEN") || spec.Env["CLAUDE_MCP_TOKEN"] != in.Lease.Token {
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
					"exec", "resume", "--json", "--dangerously-bypass-approvals-and-sandbox", "-c", `mcp_servers.yumibot.url="http://control:8081/mcp"`, "-c", `mcp_servers.yumibot.bearer_token_env_var="CODEX_MCP_TOKEN"`, "-c", "developer_instructions=" + strconv.Quote(mcpGuidance), "prior", "-",
				}
				if !slices.Equal(spec.Args, want) || spec.Stdin != in.Prompt || spec.Env["CODEX_MCP_TOKEN"] != "turn-lease" {
					t.Fatal(spec)
				}
			case contract.EngineGrok:
				if spec.Env["YUMIBOT_MCP_URL"] != in.DelegateURL || !slices.Equal(spec.Args[len(spec.Args)-2:], []string{"--resume", "prior"}) {
					t.Fatal(spec.Args)
				}
			case contract.EngineAntigravity:
				if spec.Env["ANTIGRAVITY_MODEL"] != "" || !strings.Contains(antigravityRequest, "/antigravity/v1/turns") {
					t.Fatal(spec)
				}
			}
		})
	}
}

func TestBuildRunSpecWorkspace(t *testing.T) {
	const project = "/workspace/.workspaces/proj-1"
	for _, runner := range []contract.EngineRunner{Claude{}, Codex{}, Grok{}, DSH{}, Antigravity{}} {
		for _, tc := range []struct {
			name, dir, flagValue string
			ephemeral            bool
		}{
			{"default", "", "/workspace", false},
			{"cloud", project, project, false},
			{"ephemeral", "", "", true},
		} {
			t.Run(string(runner.Kind())+"/"+tc.name, func(t *testing.T) {
				in := buildInput()
				in.WorkDir, in.Ephemeral = tc.dir, tc.ephemeral
				wantDir := tc.dir
				if runner.Kind() == contract.EngineAntigravity {
					wantDir = ""
				}
				for _, session := range []string{"", "prior"} {
					in.SessionID = session
					spec, err := runner.BuildRunSpec(in)
					if err != nil {
						t.Fatal(err)
					}
					if spec.WorkDir != wantDir || spec.Ephemeral != tc.ephemeral {
						t.Fatalf("session %q: WorkDir = %q, Ephemeral = %v", session, spec.WorkDir, spec.Ephemeral)
					}
					var got, want []string
					if !tc.ephemeral {
						switch {
						case runner.Kind() == contract.EngineCodex && session == "":
							want = []string{"-C", tc.flagValue}
						case runner.Kind() == contract.EngineGrok:
							want = []string{"--cwd", tc.flagValue}
						}
					}
					for i, arg := range spec.Args {
						if arg == "-C" || arg == "--cwd" {
							got = append(got, spec.Args[i:min(i+2, len(spec.Args))]...)
						}
					}
					if !slices.Equal(got, want) {
						t.Fatalf("session %q: directory flags %q, want %q", session, got, want)
					}
				}
			})
		}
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
		{Antigravity{}, `data: {"type":"answer","text":"one"}

data: {"type":"answer","text":" two"}

data: {"type":"done"}
`, "one two", ""},
	} {
		t.Run(string(tc.r.Kind()), func(t *testing.T) {
			var answer, session string
			kinds := map[contract.TurnEventKind]int{}
			for ev, err := range tc.r.ParseStream("turn", chunks(tc.data, 0)) {
				if err != nil || ev.TurnID != "turn" || strings.Contains(ev.Text, "sensitive") {
					t.Fatal(ev, err)
				}
				if (ev.Kind == contract.EventDetail) != (ev.Work != nil) || strings.Contains(ev.Text, "private") {
					t.Fatal(ev)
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
			if session == "" && (len(kinds) != 1 || kinds[contract.EventAnswer] != 2) {
				t.Fatal(kinds)
			}
			if session != "" && (kinds[contract.EventStatus] != 1 || kinds[contract.EventProgress] != 0 || kinds[contract.EventDetail] == 0) {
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

func parsed(t *testing.T, runner contract.EngineRunner, data string) []contract.TurnEvent {
	t.Helper()
	var events []contract.TurnEvent
	for ev, err := range runner.ParseStream("turn", chunks(data, 0)) {
		if err != nil || ev.Kind == contract.EventProgress || ev.Kind == contract.EventError {
			t.Fatal(ev, err)
		}
		events = append(events, ev)
	}
	return events
}

func TestCleanAnswerStreams(t *testing.T) {
	for _, tc := range []struct {
		r          contract.EngineRunner
		data, want string
	}{
		{Codex{}, `{"type":"thread.started","thread_id":"session"}
{"type":"turn.started"}
{"type":"item.started","item":{"id":"1","type":"agent_message"}}
{"type":"item.completed","item":{"id":"1","type":"agent_message","text":"answer"}}
{"type":"turn.completed"}`, "answer"},
		{Claude{}, `{"type":"system","subtype":"init","session_id":"session"}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"text":"partial"}}}
{"type":"assistant","message":{"content":[{"type":"text","text":"snapshot"}]}}
{"type":"result","result":"final"}`, "final"},
		{Grok{}, `{"type":"system","session_id":"session"}
{"type":"content_block_delta","delta":{"text":"partial"}}
{"type":"assistant","message":{"content":"snapshot"}}`, "snapshot"},
		{Claude{}, `{"type":"system","session_id":"session"}
{"type":"content_block_delta","delta":{"text":"part "}}
{"type":"content_block_delta","delta":{"text":"two"}}`, "part two"},
	} {
		events := parsed(t, tc.r, tc.data)
		if len(events) != 2 || events[0].ProviderThreadID != "session" || events[0].Kind != contract.EventStatus ||
			events[1].Kind != contract.EventAnswer || events[1].Text != tc.want || events[1].Work != nil {
			t.Fatal(tc.r.Kind(), events)
		}
	}
}

func TestCodexWork(t *testing.T) {
	data := `{"type":"item.started","item":{"type":"command_execution","id":"cmd","command":"ls"}}
{"type":"item.completed","item":{"type":"command_execution","id":"cmd","exit_code":2}}
{"type":"item.completed","item":{"type":"file_change","id":"files","changes":[{"path":"/workspace/main.go"},{"path":"main_test.go"}]}}
{"type":"item.completed","item":{"type":"patch","id":"patch","path":"/workspace/doc","status":"failed"}}
{"type":"item.started","item":{"type":"reasoning","id":"summary","text":"  "}}
{"type":"item.completed","item":{"type":"reasoning","id":"summary","text":"Checking tests"}}
{"type":"item.completed","item":{"type":"agent_message","id":"comment","phase":"commentary","text":"Looking up docs"}}
{"type":"item.completed","item":{"type":"mcp_tool_call","id":"delegate","tool":"delegate_task","arguments":{"engine_hint":"codex","prompt":"private"}}}
{"type":"item.completed","item":{"type":"tool_call","id":"wait","tool":"wait_task","arguments":{"task_ids":["1","2"]}}}
{"type":"item.completed","item":{"type":"tool_call","id":"cancel","tool":"cancel_task","arguments":{"task_id":"3"}}}
{"type":"item.completed","item":{"type":"mcp_tool_call","id":"lookup","tool":"lookup","arguments":{"query":"term"}}}
{"type":"item.started","item":{"type":"future_item"}}`
	want := []contract.WorkDetail{
		{ID: "cmd", Kind: "command", Phase: "running", Name: "Ran command", Target: "ls"},
		{ID: "cmd", Kind: "command", Phase: "failed", Name: "Ran command", Target: "ls"},
		{ID: "files", Kind: "file", Phase: "succeeded", Name: "Edited file", Target: "main.go, main_test.go"},
		{ID: "patch", Kind: "file", Phase: "failed", Name: "Edited file", Target: "doc"},
		{ID: "summary", Kind: "reasoning", Phase: "succeeded"},
		{ID: "comment", Kind: "commentary", Phase: "succeeded"},
		{ID: "delegate", Kind: "delegation", Phase: "succeeded", Name: "delegate_task", Target: "codex"},
		{ID: "wait", Kind: "delegation", Phase: "succeeded", Name: "wait_task", Target: "1, 2"},
		{ID: "cancel", Kind: "delegation", Phase: "succeeded", Name: "cancel_task", Target: "3"},
		{ID: "lookup", Kind: "tool", Phase: "succeeded", Name: "lookup", Target: "term"},
	}
	events := parsed(t, Codex{}, data)
	if len(events) != len(want) {
		t.Fatal(events)
	}
	texts := map[string]string{"summary": "Checking tests", "comment": "Looking up docs"}
	for i, e := range events {
		if e.Kind != contract.EventDetail || e.Work == nil || *e.Work != want[i] || e.Text != texts[want[i].ID] {
			t.Fatalf("item %d: %+v, work %+v", i, e, e.Work)
		}
	}
}

func TestStreamJSONToolLifecycle(t *testing.T) {
	data := `{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"tool_use","id":"cmd","name":"Bash","input":{}}}}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","id":"cmd","input":{"command":"ls"}},{"type":"tool_use","name":"Read","id":"doc","input":{"file_path":"/workspace/doc"}}]}}
{"type":"tool_progress","tool_use_id":"cmd","tool_name":"Bash"}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"doc","content":"private"},{"type":"tool_result","tool_use_id":"cmd","is_error":true}]}}
{"type":"tool_use","tool_use_id":"task","tool_name":"mcp__yumibot__delegate_task","tool_input":{"prompt":"private"}}
{"type":"tool_result","tool_use_id":"task","is_error":true}
{"type":"result","result":"done"}`
	want := []contract.WorkDetail{
		{ID: "cmd", Kind: "command", Phase: "running", Name: "Ran command"},
		{ID: "doc", Kind: "file", Phase: "running", Name: "Read", Target: "doc"},
		{ID: "doc", Kind: "file", Phase: "succeeded", Name: "Read", Target: "doc"},
		{ID: "cmd", Kind: "command", Phase: "failed", Name: "Ran command", Target: "ls"},
		{ID: "task", Kind: "delegation", Phase: "running", Name: "mcp__yumibot__delegate_task"},
		{ID: "task", Kind: "delegation", Phase: "failed", Name: "mcp__yumibot__delegate_task"},
	}
	for _, r := range []contract.EngineRunner{Claude{}, Grok{}} {
		events := parsed(t, r, data)
		if len(events) != len(want)+1 || events[len(want)].Kind != contract.EventAnswer || events[len(want)].Text != "done" {
			t.Fatal(events)
		}
		for i, work := range want {
			e := events[i]
			if e.Kind != contract.EventDetail || e.Work == nil || *e.Work != work || e.Text != "" {
				t.Fatalf("%s item %d: %+v, work %+v", r.Kind(), i, e, e.Work)
			}
		}
	}
}
