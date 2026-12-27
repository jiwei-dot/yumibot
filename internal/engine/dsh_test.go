package engine

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

func TestDSHRunSpec(t *testing.T) {
	r, model, err := NewRegistry().Resolve("", "dsh:deepseek-pro")
	if err != nil || r.Kind() != contract.EngineDSH || model != "deepseek-pro" {
		t.Fatal("DSH resolution", model, err)
	}
	in := buildInput()
	in.Turn.Model = ""
	spec, err := r.BuildRunSpec(in)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"headless", "--json", "--permission-mode", "danger-full-access", "--approval-policy", "never"}
	env := map[string]string{
		"DEEPSEEK_BASE_URL": "http://gateway:9000/deepseek/anthropic", "DEEPSEEK_API_KEY": in.Lease.Token,
		"YUMIBOT_DSH_MODEL": "deepseek-flash", "YUMIBOT_DSH_EFFORT": "high", "DSH_TELEMETRY_DISABLED": "1",
	}
	if spec.Command != "dsh" || spec.Stdin != in.Prompt || !slices.Equal(spec.Args, append(args, "-")) ||
		!maps.Equal(spec.Env, env) || spec.TurnID != "child" || spec.ParentTurnID != "parent" || spec.RootTurnID != "root" {
		t.Fatal("incorrect DSH defaults, attribution or prompt transport")
	}
	in.Turn.ParentTurnID = ""
	in.SessionID, in.DelegateURL = "session-1", "http://control/mcp"
	in.Turn.Model, in.Turn.Effort = model, "max"
	env["YUMIBOT_DSH_MODEL"], env["YUMIBOT_DSH_EFFORT"], env["YUMIBOT_MCP_URL"] = model, "max", in.DelegateURL
	spec, err = r.BuildRunSpec(in)
	if err != nil || !slices.Equal(spec.Args, append(args, "--session-id", in.SessionID, "-")) ||
		spec.Stdin != in.Prompt || !maps.Equal(spec.Env, env) || strings.Contains(strings.Join(spec.Args, " "), in.Lease.Token) {
		t.Fatal("incorrect DSH resume or MCP configuration", err)
	}
	in.SessionID = "--patch"
	if _, err := r.BuildRunSpec(in); err == nil {
		t.Fatal("accepted a flag as a session ID")
	}
}

func TestDSHStream(t *testing.T) {
	const data = `{"type":"session","sessionId":"s"}
{"type":"status","phase":"turn_start"}
{"type":"thinking","text":"检查"}
{"type":"tool_call","callId":"a","tool":"bash","input":{"command":"ls","content":"private"}}
{"type":"tool_call","callId":"b","tool":"mcp__yumibot__delegate_task","input":{"task":"private"}}
{"type":"tool_result","callId":"b","status":"completed","result":"private"}
{"type":"tool_result","callId":"a","status":"error","error":"private"}
{"type":"tool_result","callId":"unknown","status":"error"}
{"type":"status","phase":"step_end"}
{"type":"text","text":"draft"}
{"type":"text","text":"完成"}
{"type":"final","sessionId":"s","reason":{"kind":"completed"},"text":"完成"}
{"type":"error","message":"ignored after final"}
`
	// Every byte boundary, including the middle of Unicode code points.
	feed := func(yield func(contract.RunChunk, error) bool) {
		for i := 0; i < len(data); i++ {
			if !yield(contract.RunChunk{Stream: "stdout", Data: []byte{data[i]}}, nil) ||
				!yield(contract.RunChunk{Stream: "stderr", Data: []byte("private")}, nil) {
				return
			}
		}
		t.Fatal("continued after final")
	}
	var events []contract.TurnEvent
	for e, err := range (DSH{}).ParseStream("turn", feed) {
		if err != nil || e.TurnID != "turn" {
			t.Fatal(e, err)
		}
		events = append(events, e)
	}
	want := []contract.WorkDetail{
		{Kind: "reasoning", Phase: "succeeded"},
		{Kind: "command", ID: "a", Name: "Ran command", Phase: "running", Target: "ls"},
		{Kind: "delegation", ID: "b", Name: "mcp__yumibot__delegate_task", Phase: "running"},
		{Kind: "delegation", ID: "b", Name: "mcp__yumibot__delegate_task", Phase: "succeeded"},
		{Kind: "command", ID: "a", Name: "Ran command", Phase: "failed", Target: "ls"},
	}
	if len(events) != len(want)+2 || events[0].Kind != contract.EventStatus || events[0].ProviderThreadID != "s" ||
		events[1].Text != "检查" || events[len(events)-1].Kind != contract.EventAnswer || events[len(events)-1].Text != "完成" {
		t.Fatal(events)
	}
	for i, w := range want {
		e := events[i+1]
		if e.Kind != contract.EventDetail || e.Work == nil || *e.Work != w || (i > 0 && e.Text != "") {
			t.Fatal(i, e, e.Work)
		}
	}
}

func TestDSHToolLabels(t *testing.T) {
	for _, tc := range []struct{ tool, kind, name, target string }{
		{"read", "file", "Read", "a.go"}, {"read_image", "file", "Read", "a.go"},
		{"write", "file", "Edited", "a.go"}, {"edit", "file", "Edited", "a.go"},
		{"glob", "tool", "Searched", "*.go"}, {"grep", "tool", "Searched", "*.go"},
		{"delegate_task", "delegation", "delegate_task", ""}, {"custom", "tool", "custom", ""},
	} {
		line := `{"type":"tool_call","callId":"c","tool":"` + tc.tool + `","input":{"file_path":"/workspace/a.go","pattern":"*.go","command":"private"}}`
		want := contract.WorkDetail{ID: "c", Kind: tc.kind, Name: tc.name, Phase: "running", Target: tc.target}
		count := 0
		for e, err := range (DSH{}).ParseStream("turn", chunks(line, 0)) {
			if err != nil || e.Work == nil || *e.Work != want || e.Text != "" {
				t.Fatal(tc.tool, e, err)
			}
			count++
		}
		if count != 1 {
			t.Fatal(tc.tool, count)
		}
	}
}

func TestDSHTerminalEvents(t *testing.T) {
	for _, tc := range []struct {
		last string
		kind contract.TurnEventKind
		text string
	}{
		{`{"type":"error","message":"private"}`, contract.EventError, "Engine reported an error."},
		{`{"type":"final","reason":{"kind":"error","message":"private"},"text":"private"}`, contract.EventError, "Engine reported an error."},
		{`{"type":"final","reason":{"kind":"completed"},"text":"authoritative"}`, contract.EventAnswer, "authoritative"},
		{`{"type":"text","text":" answer"}`, contract.EventAnswer, "candidate answer"},
	} {
		count := 0
		for e, err := range (DSH{}).ParseStream("turn", chunks("{\"type\":\"text\",\"text\":\"candidate\"}\n"+tc.last, 0)) {
			if err != nil || e.Kind != tc.kind || e.Text != tc.text {
				t.Fatal(e, err)
			}
			count++
		}
		if count != 1 {
			t.Fatal(tc, count)
		}
	}
}
