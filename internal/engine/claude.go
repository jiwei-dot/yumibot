package engine

import (
	"encoding/json"
	"iter"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

type Claude struct{}

func (Claude) Kind() contract.EngineKind { return contract.EngineClaude }

func (Claude) BuildRunSpec(in contract.RunBuildInput) (contract.RunSpec, error) {
	spec, err := runSpec(in, "claude", "-p", "--bare", "--verbose", "--output-format", "stream-json",
		"--include-partial-messages", "--dangerously-skip-permissions")
	if err != nil {
		return spec, err
	}
	spec.Stdin = in.Prompt
	spec.Env["ANTHROPIC_BASE_URL"] = strings.TrimRight(in.GatewayURL, "/") + "/anthropic"
	spec.Env["ANTHROPIC_API_KEY"] = in.Lease.Token
	if in.Turn.Effort != "" {
		spec.Args = append(spec.Args, "--effort", in.Turn.Effort)
	}
	if in.Turn.Model != "" {
		spec.Args = append(spec.Args, "--model", in.Turn.Model)
	}
	if in.SessionID != "" {
		spec.Args = append(spec.Args, "--resume", in.SessionID)
	}
	if in.DelegateURL != "" {
		spec.Env["CLAUDE_MCP_TOKEN"] = in.Lease.Token
		config, err := json.Marshal(map[string]any{"mcpServers": map[string]any{
			"yumibot": map[string]any{
				"type": "http", "url": in.DelegateURL,
				"headersHelper": `node -e 'console.log(JSON.stringify({Authorization:"Bearer "+process.env.CLAUDE_MCP_TOKEN}))'`,
			},
		}})
		if err != nil {
			return contract.RunSpec{}, err
		}
		spec.Args = append(spec.Args, "--strict-mcp-config", "--mcp-config", string(config))
	}
	return spec, nil
}

func (Claude) ParseStream(id string, chunks iter.Seq2[contract.RunChunk, error]) iter.Seq2[contract.TurnEvent, error] {
	return parseLines(id, chunks, streamJSON)
}
