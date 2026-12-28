package engine

import (
	"cmp"
	"encoding/json"
	"iter"
	"strconv"
	"strings"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

type Codex struct{}

const mcpGuidance = "Search YumiBot MCP for available tools, including delegation, human handoff and local workspace tools. For cross-model subagents, call orchestrator_capabilities before delegate_task and use task_status, wait_task or cancel_task as needed. Never probe local CLIs, logins or credentials for provider availability. When request_human_handoff is available and the user must act, call it and end the turn after acknowledgement."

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
			"--no-subagents", "--no-read-memories")
		if !in.Ephemeral {
			spec.Args = append(spec.Args, "-C", cmp.Or(in.WorkDir, "/workspace"))
		}
	} else {
		// exec resume inherits the runner's working directory.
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
			"-c", `mcp_servers.yumibot.bearer_token_env_var="CODEX_MCP_TOKEN"`,
			"-c", "developer_instructions="+strconv.Quote(mcpGuidance))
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
		Item     struct {
			ID, Type, Text, Command         string
			Phase, Status, Tool, Name, Path string
			ExitCode                        int    `json:"exit_code"`
			FilePath                        string `json:"file_path"`
			Changes                         []struct{ Path string }
			Arguments, Input                json.RawMessage
		}
	}
	if err := json.Unmarshal(line, &msg); err != nil {
		return err
	}
	switch msg.Type {
	case "thread.started":
		s.session(msg.ThreadID)
	case "turn.failed", "error":
		s.fail()
	case "item.started", "item.completed":
		i := msg.Item
		w := contract.WorkDetail{ID: i.ID, Phase: "running"}
		if msg.Type == "item.completed" {
			w.Phase = "succeeded"
			if i.ExitCode != 0 || i.Status == "failed" || i.Status == "error" {
				w.Phase = "failed"
			} else if i.Status == "canceled" || i.Status == "cancelled" {
				w.Phase = "canceled"
			}
		}
		switch i.Type {
		case "agent_message":
			if msg.Type != "item.completed" {
				return nil
			}
			if i.Phase != "commentary" {
				s.send(contract.EventAnswer, i.Text)
				return nil
			}
			w.Kind = "commentary"
		case "reasoning":
			w.Kind = "reasoning"
		case "command_execution":
			w.Kind, w.Name, w.Target = "command", "Ran command", i.Command
		case "file_change", "patch":
			w.Kind, w.Name = "file", "Edited file"
			var paths []string
			for _, change := range i.Changes {
				if change.Path != "" {
					paths = append(paths, relativePath(change.Path))
				}
			}
			w.Target = first(strings.Join(paths, ", "), relativePath(first(i.Path, i.FilePath)))
		case "mcp_tool_call", "tool_call", "tool_use", "tool", "dynamic_tool_call":
			w.Name = first(i.Tool, i.Name)
			w.Kind = toolKind(w.Name)
			w.Target = first(toolTarget(i.Arguments), toolTarget(i.Input))
		case "error":
			s.fail()
			return nil
		default:
			return nil
		}
		var text string
		if w.Kind == "reasoning" || w.Kind == "commentary" {
			if strings.TrimSpace(i.Text) == "" {
				return nil
			}
			text = i.Text
		}
		s.detail(w, text)
	}
	return nil
}
