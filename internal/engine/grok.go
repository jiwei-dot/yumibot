package engine

import (
	"cmp"
	"iter"
	"strings"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

type Grok struct{}

func (Grok) Kind() contract.EngineKind { return contract.EngineGrok }

func (Grok) BuildRunSpec(in contract.RunBuildInput) (contract.RunSpec, error) {
	spec, err := runSpec(in, "grok", "-p", in.Prompt, "--output-format", "stream-json",
		"--include-partial-messages", "--always-approve", "--sandbox", "disabled",
		"--no-memory", "--no-subagents")
	if err != nil {
		return spec, err
	}
	if !in.Ephemeral {
		spec.Args = append(spec.Args, "--cwd", cmp.Or(in.WorkDir, "/workspace"))
	}
	spec.Env["GROK_XAI_API_BASE_URL"] = strings.TrimRight(in.GatewayURL, "/") + "/xai/v1"
	spec.Env["XAI_API_KEY"] = in.Lease.Token
	if in.DelegateURL != "" {
		// turn-runner supplies the isolated TOML template. Grok expands
		// both endpoint and Authorization header from this run's env.
		spec.Env["YUMIBOT_MCP_URL"] = in.DelegateURL
	}
	if in.Turn.Effort != "" {
		spec.Args = append(spec.Args, "--reasoning-effort", in.Turn.Effort)
	}
	if in.Turn.Model != "" {
		spec.Args = append(spec.Args, "-m", in.Turn.Model)
	}
	if in.SessionID != "" {
		spec.Args = append(spec.Args, "--resume", in.SessionID)
	}
	return spec, nil
}

func (Grok) ParseStream(id string, chunks iter.Seq2[contract.RunChunk, error]) iter.Seq2[contract.TurnEvent, error] {
	return parseLines(id, chunks, streamJSON)
}
