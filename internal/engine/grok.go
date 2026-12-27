package engine

import (
	"iter"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

type Grok struct{}

func (Grok) Kind() contract.EngineKind { return contract.EngineGrok }

func (Grok) BuildRunSpec(in contract.RunBuildInput) (contract.RunSpec, error) {
	spec, err := runSpec(in, "grok", "-p", in.Prompt, "--output-format", "stream-json",
		"--include-partial-messages", "--always-approve", "--sandbox", "disabled",
		"--no-memory", "--no-subagents", "--cwd", "/workspace")
	if err != nil {
		return spec, err
	}
	for _, prefix := range []string{"XAI", "OPENAI"} {
		spec.Env[prefix+"_BASE_URL"] = strings.TrimRight(in.GatewayURL, "/") + "/xai/v1"
		spec.Env[prefix+"_API_KEY"] = in.Lease.Token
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
