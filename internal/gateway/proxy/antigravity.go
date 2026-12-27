package proxy

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/acp"
	"github.com/jiwei-dot/yumibot/internal/gateway/pool"
	"github.com/jiwei-dot/yumibot/internal/gateway/store"
)

// SetACPWorker configures both C1 discovery and C3 turns before serving.
func (s *Server) SetACPWorker(worker *acp.Runner) { s.worker = worker }

func (s *Server) workerReady(a store.Account) bool {
	return s.worker != nil && (s.worker.Image != "" || s.worker.Command != nil) && s.flows.AntigravityReady(a)
}

func (s *Server) slotDir(a store.Account) string {
	return filepath.Join(s.db.Dir(), "antigravity", a.ID)
}

func decodeTurn(body []byte) *acp.Request {
	d := json.NewDecoder(bytes.NewReader(body))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	var req acp.Request
	fields := map[string]*string{"prompt": &req.Prompt, "model": &req.Model, "effort": &req.Effort}
	for d.More() {
		name, err := d.Token()
		if err != nil {
			return nil
		}
		key, ok := name.(string)
		dst := fields[key]
		if !ok || dst == nil {
			return nil
		}
		delete(fields, key) // also reject duplicate keys
		tok, err := d.Token()
		value, ok := tok.(string)
		if err != nil || !ok {
			return nil
		}
		*dst = value
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') || d.Decode(new(any)) != io.EOF || !req.Valid() {
		return nil
	}
	return &req
}

func compatibleGemini(a store.Account, model string) bool {
	return strings.TrimRight(a.BaseURL, "/") == "https://generativelanguage.googleapis.com" &&
		(model == "" || strings.HasPrefix(model, "gemini-") && !nonGeminiChat.MatchString(model) && !strings.HasSuffix(model, "-neon"))
}

func writeEvent(w http.ResponseWriter, e acp.Event) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
		return err
	}
	return http.NewResponseController(w).Flush()
}

func endTurn(w http.ResponseWriter, success bool) {
	if success {
		writeEvent(w, acp.Event{Type: "done"})
	} else {
		writeEvent(w, acp.Event{Type: "error", Text: "Turn failed."})
	}
}

// Filter decoded text before framing, including secrets split across chunks.
// Keep separate suffixes so interleaved thought and answer text stay separate.
type turnStream struct {
	w       http.ResponseWriter
	filters map[string]*scrubber
	started bool
}

func (t *turnStream) redact(values ...string) {
	for _, f := range t.filters {
		for _, value := range values {
			if value != "" {
				f.secrets = append(f.secrets, []byte(value))
			}
		}
	}
}

func (t *turnStream) emit(e acp.Event) error {
	if e.Text == "" {
		return nil
	}
	t.started = true
	e.Text = string(t.filters[e.Type].filter([]byte(e.Text), false))
	if e.Text == "" {
		return nil
	}
	return writeEvent(t.w, e)
}

func (t *turnStream) finish() error {
	for _, kind := range []string{"summary", "answer"} {
		if text := t.filters[kind].filter(nil, true); len(text) > 0 {
			if err := writeEvent(t.w, acp.Event{Type: kind, Text: string(text)}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Server) turn(w http.ResponseWriter, call inference, a store.Account, result *store.Result) (pool.Failure, string, bool) {
	ctx := call.r.Context()
	cred, _, err := s.db.Credential(a)
	if err != nil {
		return pool.Other, "", false
	}
	if _, err = s.ledger.VerifyLease(call.token, contract.ScopeGatewayProxy); err != nil || ctx.Err() != nil {
		result.Status = "canceled"
		return pool.Other, "", false
	}
	t := turnStream{w: w, filters: make(map[string]*scrubber)}
	for _, kind := range []string{"answer", "summary"} {
		t.filters[kind] = newScrubber(call.token, a.ID, cred.APIKey, cred.ClientSecret, cred.AccessToken, cred.RefreshToken, cred.ChatGPTAccountID)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	failure, after := pool.Other, ""
	var bill meter
	if a.Auth == contract.AuthOAuthSubscription {
		if !s.workerReady(a) {
			return pool.Other, "", false
		}
		var usage *acp.Usage
		tracked, sent := acp.TrackPrompt(ctx)
		usage, err = s.worker.Run(tracked, s.slotDir(a), *call.turn, acp.Output{Emit: t.emit, Redact: t.redact})
		if usage != nil && usage.InputTokens >= 0 && usage.OutputTokens >= 0 && usage.ThoughtTokens >= 0 && usage.ThoughtTokens <= math.MaxInt64-usage.OutputTokens {
			result.InputTokens = usage.InputTokens
			result.OutputTokens = usage.OutputTokens + usage.ThoughtTokens
			result.ReasoningTokens = usage.ThoughtTokens
			result.Exact = true
		}
		switch {
		case errors.Is(err, acp.ErrQuota):
			failure = pool.Exhausted
		case errors.Is(err, acp.ErrRate):
			failure = pool.RateLimited
		}
		result.Uncertain = *sent && (t.started || failure == pool.Other) && !result.Exact
	} else {
		failure, after, err = s.gemini(call, a, cred, &bill, t.emit)
		if !errors.Is(err, errGeminiRejected) && !preSendError(err) {
			defer bill.bill(a, result)
		}
	}
	if ctx.Err() != nil {
		result.Status = "canceled"
		return pool.Other, "", t.started
	}
	if failure != pool.Other && !t.started {
		result.Status = string(failure)
		w.Header().Del("Content-Type")
		return failure, after, false
	}
	if err == nil && t.started && t.finish() == nil {
		result.Status = "succeeded"
	} else if t.started {
		result.Status = "interrupted"
	}
	return pool.Other, "", true
}

// A provider rejection releases the hold. Ambiguous transport failures and
// interrupted streams retain the configured reservation.
var errGeminiRejected = errors.New("Gemini rejected request")

func (s *Server) gemini(call inference, a store.Account, cred store.Credential, bill *meter, emit func(acp.Event) error) (pool.Failure, string, error) {
	turn := call.turn
	model := cmp.Or(turn.Model, "gemini-2.5-flash")
	payload := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]string{"text": turn.Prompt}}}}}
	if (strings.HasPrefix(model, "gemini-3-") || strings.HasPrefix(model, "gemini-3.")) && (turn.Effort == "low" || turn.Effort == "high") {
		payload["generationConfig"] = map[string]any{"thinkingConfig": map[string]any{"thinkingLevel": strings.ToUpper(turn.Effort), "includeThoughts": true}}
	}
	body, _ := json.Marshal(payload)
	endpoint := upstreamURL(a, "/v1beta/models/"+model+":streamGenerateContent?alt=sse")
	req, err := http.NewRequestWithContext(call.r.Context(), "POST", endpoint, bytes.NewReader(body))
	if err != nil {
		return pool.Other, "", errGeminiRejected
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	applyCredential(req, a, cred)
	resp, err := s.client.Do(req)
	if err != nil {
		return pool.Other, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout {
		return pool.Other, "", acp.ErrProtocol
	}
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
		return pool.Classify(resp.StatusCode, b), resp.Header.Get("Retry-After"), errGeminiRejected
	}
	return pool.Other, "", geminiEvents(resp.Body, bill, emit)
}

func geminiEvents(body io.Reader, bill *meter, emit func(acp.Event) error) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(nil, maxMeterEvent)
	finished := false
	summary := 0
	for scanner.Scan() {
		line, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		if strings.TrimSpace(line) == "[DONE]" {
			finished = true
			break
		}
		var chunk struct {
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
			UsageMetadata counts
		}
		if json.Unmarshal([]byte(line), &chunk) != nil || chunk.Error != nil || chunk.PromptFeedback.BlockReason != "" {
			return acp.ErrProtocol
		}
		usage := chunk.UsageMetadata
		if n := usage.GeminiIn; n != nil && *n >= 0 {
			bill.input = n
		}
		if n := usage.GeminiOut; n != nil && *n >= 0 {
			bill.output = n
		}
		bill.cacheRead = max(bill.cacheRead, usage.GeminiCache)
		bill.reasoning = max(bill.reasoning, usage.Thoughts)
		if len(chunk.Candidates) == 0 {
			continue
		}
		c := chunk.Candidates[0]
		for _, part := range c.Content.Parts {
			e := acp.Event{Type: "answer", Text: part.Text}
			if part.Thought {
				e.Type = "summary"
				e.Text = acp.BoundSummary(e.Text, &summary)
			}
			if err := emit(e); err != nil {
				return err
			}
		}
		switch c.FinishReason {
		case "":
		case "STOP", "MAX_TOKENS":
			finished = true
		default:
			return acp.ErrProtocol
		}
	}
	if scanner.Err() != nil || !finished {
		return acp.ErrProtocol
	}
	return nil
}
