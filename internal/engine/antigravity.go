package engine

import (
	"encoding/json"
	"io"
	"iter"
	"strings"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

type Antigravity struct{}

func (Antigravity) Kind() contract.EngineKind { return contract.EngineAntigravity }

// The prompt travels on stdin. Neither the lease nor user input enters argv.
const antigravityRequest = `
import { readFileSync } from "node:fs";
import { pipeline } from "node:stream/promises";
const { GATEWAY_URL, ANTIGRAVITY_MODEL: model, ANTIGRAVITY_EFFORT: effort, ANTIGRAVITY_LEASE } = process.env;
const response = await fetch(GATEWAY_URL + "/antigravity/v1/turns", {
  method: "POST", redirect: "error",
  headers: {"Content-Type":"application/json", "Accept":"text/event-stream", Authorization:"Bearer " + ANTIGRAVITY_LEASE},
  body: JSON.stringify({model, effort, prompt:readFileSync(0,"utf8")})
});
if (!response.ok) process.exit(1);
await pipeline(response.body, process.stdout);
`

func (Antigravity) BuildRunSpec(in contract.RunBuildInput) (contract.RunSpec, error) {
	in.WorkDir = "" // Text-only gateway requests have no Cloud Workspace.
	spec, err := runSpec(in, "node", "--input-type=module", "-e", antigravityRequest)
	if err != nil {
		return spec, err
	}
	spec.Stdin = in.Prompt
	spec.Env["GATEWAY_URL"] = strings.TrimRight(in.GatewayURL, "/")
	spec.Env["ANTIGRAVITY_LEASE"] = in.Lease.Token
	spec.Env["ANTIGRAVITY_MODEL"] = in.Turn.Model
	spec.Env["ANTIGRAVITY_EFFORT"] = in.Turn.Effort
	return spec, nil
}

func (Antigravity) ParseStream(id string, chunks iter.Seq2[contract.RunChunk, error]) iter.Seq2[contract.TurnEvent, error] {
	return func(yield func(contract.TurnEvent, error) bool) {
		terminal := false
		decode := func(s *stream, line []byte) error {
			data := string(line)
			if strings.HasPrefix(data, ":") || strings.HasPrefix(data, "event:") {
				return nil
			}
			var e struct{ Type, Text string }
			if err := json.Unmarshal([]byte(strings.TrimPrefix(data, "data:")), &e); err != nil {
				return err
			}
			switch e.Type {
			case "summary":
				s.detail(contract.WorkDetail{Kind: "reasoning", Phase: "succeeded"}, e.Text)
			case "answer":
				s.send(contract.EventAnswer, e.Text)
			case "error":
				terminal = true
				s.fail()
			case "done":
				terminal = true
				s.done = true
			default:
				return io.ErrUnexpectedEOF
			}
			return nil
		}
		for e, err := range parseLines(id, chunks, decode) {
			if !yield(e, err) || err != nil {
				return
			}
		}
		if !terminal {
			yield(contract.TurnEvent{TurnID: id}, io.ErrUnexpectedEOF)
		}
	}
}
