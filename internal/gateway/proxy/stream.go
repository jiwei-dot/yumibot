package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strings"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/pool"
	"github.com/jiwei-dot/yumibot/internal/gateway/pricing"
	"github.com/jiwei-dot/yumibot/internal/gateway/store"
)

// Only known provider usage envelopes are inspected. Never interpret arbitrary
// model text as a bill. Bound buffering to one event or one JSON response.
const maxMeterEvent = 8 << 20

type details struct {
	Cached    int64 `json:"cached_tokens"`
	Reasoning int64 `json:"reasoning_tokens"`
}

type counts struct {
	InputDetails      details     `json:"input_tokens_details"`
	OutputDetails     details     `json:"output_tokens_details"`
	PromptDetails     details     `json:"prompt_tokens_details"`
	CompletionDetails details     `json:"completion_tokens_details"`
	GeminiCache       int64       `json:"cachedContentTokenCount"`
	Thoughts          int64       `json:"thoughtsTokenCount"`
	Ticks             json.Number `json:"cost_in_usd_ticks"`
	Input             *int64      `json:"input_tokens"`
	CacheRead         *int64      `json:"cache_read_input_tokens"`
	CacheCreation     *int64      `json:"cache_creation_input_tokens"`
	Output            *int64      `json:"output_tokens"`
	Prompt            *int64      `json:"prompt_tokens"`
	Completion        *int64      `json:"completion_tokens"`
	GeminiIn          *int64      `json:"promptTokenCount"`
	GeminiOut         *int64      `json:"candidatesTokenCount"`
	Cost              *int64      `json:"cost_micros"`
}

type envelope struct {
	Ticks  json.Number `json:"cost_in_usd_ticks"`
	Usage  counts      `json:"usage"`
	Gemini counts      `json:"usageMetadata"`
}

type meter struct {
	event                               []byte
	skipping, lostEvent                 bool
	sse                                 bool
	input, output, cost                 *int64
	cacheRead, cacheCreation, reasoning int64
	detected                            bool
	eventType                           string
	stopped, failed, unauthorized       bool
}

func (m *meter) consume(b []byte) {
	if !m.sse && !m.detected {
		// Some subscription backends omit the event-stream media type. Detect
		// line framing even when the first read contains only part of "data:".
		if first := bytes.TrimSpace(b); len(first) > 0 {
			m.detected = true
			m.sse = first[0] == 'd' || first[0] == 'e' || first[0] == ':'
		}
	}
	for len(b) > 0 {
		part, rest, end := b, []byte(nil), false
		if m.sse {
			part, rest, end = bytes.Cut(b, []byte("\n"))
		}
		if len(m.event)+len(part) > maxMeterEvent {
			m.skipping, m.lostEvent = true, true
		}
		if !m.skipping {
			m.event = append(m.event, part...)
		}
		if end {
			m.parse()
		}
		b = rest
	}
}

func (m *meter) parse() {
	data := bytes.TrimSpace(m.event)
	m.event = m.event[:0]
	if m.skipping {
		m.skipping = false
		return
	}
	if m.sse {
		if len(data) == 0 {
			m.eventType = ""
			return
		}
		if event, ok := bytes.CutPrefix(data, []byte("event:")); ok {
			m.eventType = string(bytes.TrimSpace(event))
			m.failed = m.failed || m.eventType == "error"
			return
		}
		if !bytes.HasPrefix(data, []byte("data:")) {
			return
		}
		data = data[5:]
	}
	var e struct {
		envelope
		Type     string          `json:"type"`
		Message  json.RawMessage `json:"message"`
		Response json.RawMessage `json:"response"`
	}
	if len(data) == 0 || json.Unmarshal(data, &e) != nil {
		return
	}
	if m.sse {
		if e.Type == "" {
			e.Type = m.eventType
		}
		switch e.Type {
		case "message_stop", "response.completed", "response.incomplete", "response.done":
			m.stopped = true
		case "error", "response.failed":
			m.failed = true
			m.unauthorized = m.unauthorized || pool.ClassifyDSH(http.StatusOK, data) == pool.Unauthorized
		}
	}
	var message, response envelope
	// Anthropic message_start and OpenAI Responses terminal events nest usage.
	if len(e.Message) > 0 && e.Message[0] == '{' {
		_ = json.Unmarshal(e.Message, &message)
	}
	if len(e.Response) > 0 && e.Response[0] == '{' {
		_ = json.Unmarshal(e.Response, &response)
	}
	m.ticks(e.Ticks)
	m.ticks(response.Ticks)
	for _, usage := range []counts{e.Usage, e.Gemini, message.Usage, response.Usage} {
		if usage.Input != nil && usage.Output != nil && (e.Type == "response.completed" || e.Type == "response.incomplete" || e.Type == "response.done") {
			m.lostEvent = false
		}
		m.ticks(usage.Ticks)
		m.cacheRead = max(m.cacheRead, usage.InputDetails.Cached, usage.PromptDetails.Cached, usage.GeminiCache)
		m.reasoning = max(m.reasoning, usage.OutputDetails.Reasoning, usage.CompletionDetails.Reasoning, usage.Thoughts)
		// Anthropic reports cumulative counters. Deltas may omit or repeat
		// components, so retain each counter separately until settlement.
		if usage.CacheRead != nil {
			m.cacheRead = max(m.cacheRead, *usage.CacheRead)
		}
		if usage.CacheCreation != nil {
			m.cacheCreation = max(m.cacheCreation, *usage.CacheCreation)
		}
		for _, in := range []*int64{usage.Input, usage.Prompt, usage.GeminiIn} {
			if in != nil && *in >= 0 && (m.input == nil || e.Type != "message_delta" || *in >= *m.input) {
				m.input = in
			}
		}
		for _, out := range []*int64{usage.Output, usage.Completion, usage.GeminiOut} {
			if out != nil && *out >= 0 && (m.output == nil || e.Type != "message_delta" || *out >= *m.output) {
				m.output = out
			}
		}
		if usage.Cost != nil && *usage.Cost >= 0 {
			m.cost = usage.Cost
		}
	}
}

func (m *meter) ticks(v json.Number) {
	if n, err := v.Int64(); err == nil && n > 0 {
		micros := pricing.TicksToMicros(n)
		m.cost = &micros
	}
}

func (m *meter) bill(a store.Account, r *store.Result) {
	m.parse()
	if m.input != nil {
		r.InputTokens = *m.input
	}
	if m.output != nil {
		r.OutputTokens = *m.output
	}
	r.CachedInputTokens = m.cacheRead
	r.CacheCreationTokens = m.cacheCreation
	r.ReasoningTokens = m.reasoning
	if a.Engine == contract.EngineAntigravity {
		if m.reasoning > math.MaxInt64-r.OutputTokens {
			r.Status = "interrupted"
		} else {
			r.OutputTokens += m.reasoning
		}
	}
	if m.sse {
		switch {
		case m.unauthorized && a.Engine == contract.EngineDSH:
			r.Status = string(pool.Unauthorized)
		case m.failed:
			r.Status = "failed"
		case !m.stopped && (a.Engine == contract.EngineClaude || a.Engine == contract.EngineDSH):
			r.Status = "interrupted"
		}
	}
	if m.cost != nil && *m.cost > 0 {
		r.CostMicros = *m.cost
		r.Exact = true
	}
	r.Uncertain = !r.Exact && (m.lostEvent || r.Status != "succeeded" || m.input == nil || m.output == nil)
}

// scrubber retains only a suffix that might be the beginning of an echoed
// credential, even across arbitrary transport read boundaries.
type scrubber struct {
	secrets [][]byte
	pending []byte
}

func newScrubber(values ...string) *scrubber {
	s := &scrubber{}
	for _, v := range values {
		if v != "" {
			s.secrets = append(s.secrets, []byte(v))
		}
	}
	return s
}

func (s *scrubber) filter(chunk []byte, final bool) []byte {
	data := append(s.pending, chunk...)
	s.pending = nil
	var out []byte
	for len(data) > 0 {
		idx, n := len(data), 0
		for _, secret := range s.secrets {
			if i := bytes.Index(data, secret); i >= 0 && (i < idx || i == idx && len(secret) > n) {
				idx, n = i, len(secret)
			}
			if !final {
				// A partial match can start before a shorter complete match.
				for i := max(0, len(data)-len(secret)+1); i <= idx && i < len(data); i++ {
					if bytes.HasPrefix(secret, data[i:]) {
						idx, n = i, 0
						break
					}
				}
			}
		}
		out = append(out, data[:idx]...)
		if n == 0 {
			s.pending = append(s.pending, data[idx:]...)
			break
		}
		out = append(out, "[redacted]"...)
		data = data[idx+n:]
	}
	return out
}

func isSSE(resp *http.Response) bool {
	contentType, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	return strings.EqualFold(strings.TrimSpace(contentType), "text/event-stream")
}

func stream(w http.ResponseWriter, resp *http.Response, a store.Account, s *scrubber, result *store.Result) {
	contentType := "application/json"
	m := meter{sse: isSSE(resp)}
	if m.sse {
		contentType = "text/event-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(resp.StatusCode)
	controller := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	result.Status = "interrupted"
	for {
		n, err := resp.Body.Read(buf)
		m.consume(buf[:n])
		if data := s.filter(buf[:n], err == io.EOF); len(data) > 0 {
			if _, e := w.Write(data); e != nil {
				break
			}
			if m.sse && controller.Flush() != nil {
				break
			}
		}
		if err != nil {
			if err == io.EOF {
				result.Status = "succeeded"
			}
			break
		}
	}
	m.bill(a, result)
}
