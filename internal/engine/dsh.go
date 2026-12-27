package engine

import (
	"encoding/json"
	"iter"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

type DSH struct{}

func (DSH) Kind() contract.EngineKind { return contract.EngineDSH }

func (DSH) BuildRunSpec(in contract.RunBuildInput) (contract.RunSpec, error) {
	spec, err := runSpec(in, "dsh", "headless", "--json", "--permission-mode", "danger-full-access", "--approval-policy", "never")
	if err != nil {
		return spec, err
	}
	if in.SessionID != "" {
		spec.Args = append(spec.Args, "--session-id", in.SessionID)
	}
	spec.Args = append(spec.Args, "-")
	spec.Stdin = in.Prompt
	spec.Env["DEEPSEEK_BASE_URL"] = strings.TrimRight(in.GatewayURL, "/") + "/deepseek/anthropic"
	spec.Env["DEEPSEEK_API_KEY"] = in.Lease.Token
	spec.Env["YUMIBOT_DSH_MODEL"] = first(in.Turn.Model, "deepseek-flash")
	spec.Env["YUMIBOT_DSH_EFFORT"] = first(in.Turn.Effort, "high")
	spec.Env["DSH_TELEMETRY_DISABLED"] = "1"
	if in.DelegateURL != "" {
		spec.Env["YUMIBOT_MCP_URL"] = in.DelegateURL
	}
	return spec, nil
}

func (DSH) ParseStream(id string, chunks iter.Seq2[contract.RunChunk, error]) iter.Seq2[contract.TurnEvent, error] {
	return parseLines(id, chunks, dshJSON)
}

func dshJSON(s *stream, line []byte) error {
	var msg struct {
		Type, SessionID, CallID, Tool, Text, Status string
		Reason                                      struct{ Kind string }
		Input                                       json.RawMessage
	}
	if err := json.Unmarshal(line, &msg); err != nil {
		return err
	}
	switch msg.Type {
	case "session":
		s.session(msg.SessionID)
	case "thinking":
		s.detail(contract.WorkDetail{Kind: "reasoning", Phase: "succeeded"}, msg.Text)
	case "tool_call":
		w := contract.WorkDetail{ID: msg.CallID, Kind: toolKind(msg.Tool), Name: msg.Tool, Phase: "running"}
		var input struct {
			Command, Pattern string
			FilePath         string `json:"file_path"`
		}
		// Only surface the field relevant to this tool, never arbitrary arguments.
		json.Unmarshal(msg.Input, &input)
		switch msg.Tool {
		case "bash":
			w.Kind, w.Name, w.Target = "command", "Ran command", input.Command
		case "read", "read_image":
			w.Kind, w.Name, w.Target = "file", "Read", relativePath(input.FilePath)
		case "write", "edit":
			w.Kind, w.Name, w.Target = "file", "Edited", relativePath(input.FilePath)
		case "grep", "glob":
			w.Name, w.Target = "Searched", input.Pattern
		}
		s.detail(w, "")
	case "tool_result":
		s.toolResult(msg.CallID, msg.Status == "error")
	case "text":
		// DSH repeats the answer in final. Keep deltas only as a fallback.
		s.delta(msg.Text)
	case "final":
		if msg.Reason.Kind == "error" {
			s.fail()
			return nil
		}
		s.session(msg.SessionID)
		s.send(contract.EventAnswer, first(msg.Text, s.deltas.String()))
		s.done = true
	case "error":
		s.fail()
	}
	return nil
}
