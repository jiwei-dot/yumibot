package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"math/big"
	"net/http"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/pool"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
)

// Only known provider usage envelopes are inspected. Never interpret arbitrary
// model text as a bill. Bound buffering to one event or one JSON response.
type counts struct {
	Input         *int64 `json:"input_tokens"`
	CacheRead     *int64 `json:"cache_read_input_tokens"`
	CacheCreation *int64 `json:"cache_creation_input_tokens"`
	Output        *int64 `json:"output_tokens"`
	Prompt        *int64 `json:"prompt_tokens"`
	Completion    *int64 `json:"completion_tokens"`
	GeminiIn      *int64 `json:"promptTokenCount"`
	GeminiOut     *int64 `json:"candidatesTokenCount"`
	Cost          *int64 `json:"cost_micros"`
}

type envelope struct {
	Usage  counts `json:"usage"`
	Gemini counts `json:"usageMetadata"`
}

type meter struct {
	event                         []byte
	skipping                      bool
	sse                           bool
	input, output, cost           *int64
	cacheRead, cacheCreation      int64
	eventType                     string
	stopped, failed, unauthorized bool
}

func (m *meter) consume(b []byte) {
	for len(b) > 0 {
		part, rest, end := b, []byte(nil), false
		if m.sse {
			part, rest, end = bytes.Cut(b, []byte("\n"))
		}
		if len(m.event)+len(part) > 2<<20 {
			m.skipping = true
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
		case "message_stop":
			m.stopped = true
		case "error":
			m.failed = true
			m.unauthorized = m.unauthorized || pool.ClassifyDSH(http.StatusOK, data) == pool.Unauthorized
		}
	}
	var message, response envelope
	// Only message_start and response.completed use nested usage objects.
	if len(e.Message) > 0 && e.Message[0] == '{' {
		_ = json.Unmarshal(e.Message, &message)
	}
	if len(e.Response) > 0 && e.Response[0] == '{' {
		_ = json.Unmarshal(e.Response, &response)
	}
	for _, usage := range []counts{e.Usage, e.Gemini, message.Usage, response.Usage} {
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

func (m *meter) bill(a store.Account, r *store.Result) {
	m.parse()
	if m.input != nil {
		r.InputTokens = *m.input
	}
	if a.Engine == contract.EngineDSH || a.Engine == contract.EngineClaude {
		if m.sse {
			switch {
			case m.unauthorized && a.Engine == contract.EngineDSH:
				r.Status = string(pool.Unauthorized)
			case m.failed:
				r.Status = "failed"
			case !m.stopped:
				r.Status = "interrupted"
			}
		}
		for _, cached := range []int64{m.cacheRead, m.cacheCreation} {
			if cached > math.MaxInt64-r.InputTokens {
				// Unusable counts must not wrap or release a reservation.
				m.input, r.InputTokens = nil, 0
				break
			}
			r.InputTokens += cached
		}
	}
	if m.output != nil {
		r.OutputTokens = *m.output
	}
	r.Exact = m.cost != nil
	if a.Auth != contract.AuthAPIKey {
		return
	}
	price := a.Metadata
	// No reported bill (including an interrupted stream): retain the configured
	// upper bound unless complete counts and both prices are available.
	r.CostMicros = price.ReserveMicros
	if m.cost != nil {
		r.CostMicros = *m.cost
		return
	}
	if r.Status != "succeeded" || m.input == nil || m.output == nil || price.InputMicrosPerMillion == 0 || price.OutputMicrosPerMillion == 0 {
		return
	}
	in := new(big.Int).Mul(big.NewInt(r.InputTokens), big.NewInt(price.InputMicrosPerMillion))
	out := new(big.Int).Mul(big.NewInt(r.OutputTokens), big.NewInt(price.OutputMicrosPerMillion))
	total := in.Add(in, out)
	total.Add(total, big.NewInt(999999)).Quo(total, big.NewInt(1000000))
	if total.IsInt64() {
		r.CostMicros = total.Int64()
	}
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
