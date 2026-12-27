package engine

import (
	"encoding/json"
	"iter"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

// Antigravity uses the Node runtime already present in the image. The script is
// constant. The prompt arrives on stdin and the lease stays out of argv.
type Antigravity struct{}

func (Antigravity) Kind() contract.EngineKind { return contract.EngineAntigravity }

const geminiRequest = `
import { readFileSync } from "node:fs";
const { GEMINI_BASE_URL, GEMINI_MODEL, GEMINI_API_KEY } = process.env;
const url = GEMINI_BASE_URL + "/v1beta/models/" + encodeURIComponent(GEMINI_MODEL) + ":streamGenerateContent?alt=sse";
const response = await fetch(url, {
  method: "POST", redirect: "error",
  headers: {"Content-Type":"application/json", "Accept":"text/event-stream", "X-Goog-Api-Key":GEMINI_API_KEY},
  body: JSON.stringify({contents:[{role:"user",parts:[{text:readFileSync(0,"utf8")}]}]})
});
if (!response.ok) process.exit(1);
for await (const chunk of response.body) process.stdout.write(chunk);
`

func (Antigravity) BuildRunSpec(in contract.RunBuildInput) (contract.RunSpec, error) {
	spec, err := runSpec(in, "node", "--input-type=module", "-e", geminiRequest)
	if err != nil {
		return spec, err
	}
	spec.Stdin = in.Prompt
	spec.Env["GEMINI_BASE_URL"] = strings.TrimRight(in.GatewayURL, "/") + "/gemini"
	spec.Env["GEMINI_API_KEY"] = in.Lease.Token
	spec.Env["GEMINI_MODEL"] = first(in.Turn.Model, "gemini-2.5-flash")
	return spec, nil
}

func (Antigravity) ParseStream(id string, chunks iter.Seq2[contract.RunChunk, error]) iter.Seq2[contract.TurnEvent, error] {
	return parseLines(id, chunks, geminiJSON)
}

func geminiJSON(s *stream, line []byte) error {
	data := string(line)
	if strings.HasPrefix(data, ":") || strings.HasPrefix(data, "event:") {
		return nil
	}
	data = strings.TrimSpace(strings.TrimPrefix(data, "data:"))
	if data == "[DONE]" {
		return nil
	}
	var msg struct {
		Error          json.RawMessage
		PromptFeedback struct{ BlockReason string }
		Candidates     []struct {
			Content struct {
				Parts []struct {
					Text    string
					Thought bool
				}
			}
			FinishReason string
		}
	}
	if err := json.Unmarshal([]byte(data), &msg); err != nil {
		return err
	}
	if msg.Error != nil || msg.PromptFeedback.BlockReason != "" {
		s.fail()
	} else if len(msg.Candidates) > 0 {
		c := msg.Candidates[0]
		for _, p := range c.Content.Parts {
			if !p.Thought {
				s.send(contract.EventAnswer, p.Text)
			}
		}
		if c.FinishReason != "" && c.FinishReason != "STOP" && c.FinishReason != "MAX_TOKENS" {
			s.fail()
		}
	}
	return nil
}
