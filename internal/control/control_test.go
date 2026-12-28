package control

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/engine"
)

func TestCodexTracePersistenceAndProjection(t *testing.T) {
	f := setup(false)
	f.o.cfg.GatewayURL = "http://gateway:9000"
	f.o.cfg.DelegateURL = "http://control/internal/mcp"
	f.o.cfg.Policy = func() contract.ProductPolicy { return contract.ProductPolicy{ShowExecutionDetails: true} }
	f.o.cfg.Resolve = func(contract.EngineKind, string) (contract.EngineRunner, string, error) {
		return engine.Codex{}, "model", nil
	}
	v := f.root(t)
	id := v.spec.TurnID
	token := v.spec.Env["CODEX_API_KEY"]
	if token == "" {
		t.Fatal("missing lease")
	}
	v.output <- fmt.Sprintf(`{"type":"thread.started","thread_id":"checkpoint"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":%[1]q,"type":"mcp_tool_call","tool":%[1]q,"arguments":{"query":%[1]q}}}
{"type":"item.completed","item":{"id":"cmd","type":"command_execution","command":%[2]q}}
{"type":"item.completed","item":{"type":"agent_message","text":%[1]q}}`, token, strings.Repeat("界", 250))
	receive(t, f.released)
	events := f.s.events[id]
	if len(events) != 6 || events[1].ProviderThreadID != "checkpoint" || len(f.s.updates) != 5 {
		t.Fatal(events, f.s.updates)
	}
	want := contract.WorkDetail{ID: "[redacted]", Kind: "tool", Phase: "succeeded", Name: "[redacted]", Target: "[redacted]"}
	if events[2].Work == nil || *events[2].Work != want || events[4].Text != "[redacted]" {
		t.Fatal("unscrubbed trace")
	}
	if events[3].Work == nil || events[3].Work.Target != strings.Repeat("界", 240) {
		t.Fatal("target was not bounded on a rune boundary")
	}
	for i, seq := range []int64{1, 3, 4, 5, 6} {
		out := f.s.updates[i]
		if out.CreatedAt.IsZero() || out.CreatedAt != f.s.turns[id].CreatedAt || len(out.Events) != 1 ||
			out.Events[0].Sequence != seq || out.Events[0].Time.IsZero() || out.Events[0].Time != events[seq-1].Time {
			t.Fatal(out)
		}
	}
}

func TestLeaseAtTargetBoundary(t *testing.T) {
	const token = "opaque-example-lease"
	padding := strings.Repeat("界", contract.MaxWorkTargetRunes-12)
	for _, target := range []string{padding + token, contract.BriefTarget(padding + token)} {
		event := contract.TurnEvent{Work: &contract.WorkDetail{Target: target}}
		got := scrubEngineEvent(event, token)
		if got.Work.Target != padding+"[redacted]" || event.Work.Target != target {
			t.Fatal("lease prefix exposed or source modified")
		}
	}
}
