package engine

import (
	"encoding/json"
	"iter"
	"strconv"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

type Codex struct{}

func (Codex) Kind() contract.EngineKind { return contract.EngineCodex }

func (Codex) BuildRunSpec(in contract.RunBuildInput) (contract.RunSpec, error) {
	baseURL := strings.TrimRight(in.GatewayURL, "/") + "/openai/v1"
	spec, err := runSpec(in, "codex",
		"-c", `model_provider="yumibot"`,
		"-c", `model_providers.yumibot.name="YumiBot"`,
		"-c", "model_providers.yumibot.base_url="+strconv.Quote(baseURL),
		"-c", `model_providers.yumibot.env_key="CODEX_API_KEY"`,
		"-c", `model_providers.yumibot.wire_api="responses"`,
		"-c", "model_providers.yumibot.supports_websockets=false",
		"exec",
	)
	if err != nil {
		return spec, err
	}
	spec.Stdin = in.Prompt
	spec.Env["CODEX_API_KEY"] = in.Lease.Token
	if in.SessionID == "" {
		spec.Args = append(spec.Args, "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox",
			"--no-subagents", "--no-read-memories", "-C", "/workspace")
	} else {
		spec.Args = append(spec.Args, "resume", "--json", "--dangerously-bypass-approvals-and-sandbox")
	}
	if in.Turn.Effort != "" {
		spec.Args = append(spec.Args, "--effort", in.Turn.Effort)
	}
	if in.Turn.Model != "" {
		spec.Args = append(spec.Args, "-m", in.Turn.Model)
	}
	if in.DelegateURL != "" {
		spec.Env["CODEX_MCP_TOKEN"] = in.Lease.Token
		spec.Args = append(spec.Args, "-c", "mcp_servers.yumibot.url="+strconv.Quote(in.DelegateURL),
			"-c", `mcp_servers.yumibot.bearer_token_env_var="CODEX_MCP_TOKEN"`)
	}
	if in.SessionID != "" {
		spec.Args = append(spec.Args, in.SessionID)
	}
	spec.Args = append(spec.Args, "-")
	return spec, nil
}

func (Codex) ParseStream(id string, chunks iter.Seq2[contract.RunChunk, error]) iter.Seq2[contract.TurnEvent, error] {
	return parseLines(id, chunks, codexJSON)
}

func codexJSON(s *stream, line []byte) error {
	var msg struct {
		Type     string
		ThreadID string `json:"thread_id"`
		Item     struct{ Type, Text, Command, Phase, Tool string }
	}
	if err := json.Unmarshal(line, &msg); err != nil {
		return err
	}
	switch msg.Type {
	case "thread.started":
		s.session(msg.ThreadID)
	case "turn.started":
		s.send(contract.EventProgress, "Working…")
	case "item.started":
		s.send(contract.EventProgress, msg.Item.Type)
		s.send(contract.EventDetail, msg.Item.Command)
	case "item.completed":
		i := msg.Item
		switch i.Type {
		case "agent_message":
			if i.Phase == "commentary" {
				s.send(contract.EventProgress, i.Text)
			} else {
				s.send(contract.EventAnswer, i.Text)
			}
		case "error":
			s.fail()
		default:
			s.send(contract.EventDetail, first(i.Text, i.Command, i.Tool, i.Type))
		}
	case "turn.failed", "error":
		s.fail()
	}
	return nil
}
