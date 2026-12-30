package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/acp"
	"github.com/jiwei-dot/yumibot/internal/gateway/ledger"
	"github.com/jiwei-dot/yumibot/internal/gateway/netguard"
	"github.com/jiwei-dot/yumibot/internal/gateway/oauth"
	"github.com/jiwei-dot/yumibot/internal/gateway/pool"
	"github.com/jiwei-dot/yumibot/internal/gateway/store"
)

const MaxBodyBytes = 16 << 20

// UpstreamPolicy couples account URL validation with the transport enforcing it.
type UpstreamPolicy interface {
	Validate(string) error
	Client() *http.Client
}

type Server struct {
	db        *store.Store
	ledger    *ledger.Ledger
	pool      *pool.Scheduler
	oauth     *oauth.Manager
	guard     UpstreamPolicy
	client    *http.Client
	networkMu sync.Mutex
	flows     *oauth.FlowManager
	worker    *acp.Runner
	models    *modelCache
}

func New(db *store.Store, l *ledger.Ledger, p *pool.Scheduler, o *oauth.Manager, g UpstreamPolicy) *Server {
	s := &Server{db: db, ledger: l, pool: p, oauth: o, guard: g, client: g.Client(), flows: oauth.NewFlowManager(db, g)}
	ctx, cancel := context.WithCancel(context.Background())
	s.models = &modelCache{server: s, ctx: ctx, cancel: cancel}
	return s
}

// Close drains background model discovery and stops pending sign-ins.
func (s *Server) Close() {
	s.models.close()
	s.flows.Close()
}

// A sandbox has inference authority only. In particular it must not gain
// access to account management, files, conversations or arbitrary URL paths.
var geminiPath = regexp.MustCompile(`^/v1(beta)?/models/[A-Za-z0-9._-]+:(streamGenerateContent|generateContent|countTokens)$`)

func route(path string) (contract.EngineKind, string) {
	prefix, suffix, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if !ok {
		return "", ""
	}
	suffix = "/" + suffix
	switch prefix {
	case "deepseek":
		if suffix == "/anthropic/v1/messages" {
			return contract.EngineDSH, suffix
		}
	case "anthropic":
		if suffix == "/v1/messages" || suffix == "/v1/messages/count_tokens" {
			return contract.EngineClaude, suffix
		}
	case "openai", "xai":
		if suffix == "/v1/responses" || suffix == "/v1/chat/completions" || suffix == "/v1/responses/compact" {
			if prefix == "xai" {
				return contract.EngineGrok, suffix
			}
			return contract.EngineCodex, suffix
		}
	case "antigravity":
		if suffix == "/v1/turns" {
			return contract.EngineAntigravity, suffix
		}
	case "gemini":
		if geminiPath.MatchString(suffix) {
			return contract.EngineAntigravity, suffix
		}
	}
	return "", ""
}

func leaseToken(r *http.Request) string {
	if len(r.Header.Values("Authorization")) > 0 {
		return bearer(r)
	}
	if v := r.Header.Get("X-Api-Key"); v != "" {
		return v
	}
	return r.Header.Get("X-Goog-Api-Key")
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && (r.URL.Path == "/realtime/session" || r.URL.Path == "/realtime/openai") {
		s.realtimeSession(w, r)
		return
	}
	token := leaseToken(r)
	ctx, cancel, c, err := s.ledger.Authorize(r.Context(), token)
	if err != nil {
		http.Error(w, "invalid lease", 401)
		return
	}
	defer cancel()
	if r.Method == http.MethodGet && r.URL.Path == "/xai/v1/models" {
		type item struct {
			ID     string `json:"id"`
			Object string `json:"object"`
		}
		discovered := s.models.get(ctx, contract.EngineGrok, false)
		data := make([]item, 0, len(discovered))
		for _, m := range discovered {
			data = append(data, item{ID: m.ID, Object: "model"})
		}
		reply(w, map[string]any{"object": "list", "data": data}, nil)
		return
	}
	engine, path := route(r.URL.Path)
	if engine == "" || r.Method != http.MethodPost {
		http.Error(w, "unsupported endpoint", 404)
		return
	}
	if r.Header.Get("Content-Encoding") != "" {
		http.Error(w, "unsupported encoding", 415)
		return
	}
	limit := int64(MaxBodyBytes)
	if path == "/v1/turns" {
		limit = 4 << 20
	}
	body, err := netguard.ReadBody(r, limit)
	if err != nil {
		http.Error(w, "invalid or oversized request", 413)
		return
	}
	req := store.Request{Claims: c, ID: uuid.NewString()}
	req.IdempotencyKey = req.ID
	if key := r.Header.Get("Idempotency-Key"); key != "" {
		digest := sha256.Sum256([]byte(key))
		req.IdempotencyKey = hex.EncodeToString(digest[:])
	}
	call := inference{r: r.WithContext(ctx), request: req, path: path, body: body, token: token}
	var ready func(store.Account) bool
	if path == "/v1/turns" {
		call.turn = decodeTurn(body)
		if call.turn == nil || r.URL.RawQuery != "" {
			http.Error(w, "invalid turn", 400)
			return
		}
		ready = s.workerReady
	}
	if !bindModel(&call, engine) {
		s.reject(w, c, contract.TurnDenial{Code: contract.ErrCodeModelNotAllowed})
		return
	}
	allowAPI, err := s.db.RoutingPolicy(call.request.Claims)
	if err != nil {
		if d, ok := errors.AsType[*store.Denied](err); ok {
			s.reject(w, c, d.TurnDenial)
		} else {
			http.Error(w, "ledger unavailable", 503)
		}
		return
	}
	tried := map[string]bool{}
	for ctx.Err() == nil {
		a, err := s.pool.NextFor(engine, tried, ready, c.UserRole, allowAPI)
		if err != nil {
			s.reject(w, c, call.capacity)
			return
		}
		tried[a.ID] = true
		if call.turn != nil && a.Auth == contract.AuthAPIKey && !compatibleGemini(a, call.turn.Model) {
			continue
		}
		if s.try(w, &call, a) {
			return
		}
	}
	http.Error(w, "lease ended", 401)
}

// Reject duplicate model keys, including case variants. Otherwise the gateway
// and upstream can apply different policies to the same JSON object.
type modelField struct {
	seen  bool
	value string
}

func (m *modelField) UnmarshalJSON(data []byte) error {
	if m.seen {
		return store.ErrInvalid
	}
	m.seen = true
	return json.Unmarshal(data, &m.value)
}

// Bind the actual route and provider model before pricing or evaluating a
// model allowlist. Legacy leases may omit both. Gemini uses a path parameter.
func bindModel(call *inference, engine contract.EngineKind) bool {
	c := &call.request.Claims
	if c.Engine != "" && c.Engine != engine {
		return false
	}
	c.Engine = engine
	var model, effort string
	switch {
	case call.turn != nil:
		if call.turn.Model == "" {
			call.turn.Model = c.Model
		}
		model, effort = call.turn.Model, call.turn.Effort
	case engine == contract.EngineAntigravity:
		model, _, _ = strings.Cut(call.path[strings.LastIndex(call.path, "/")+1:], ":")
	default:
		var body struct {
			Model     modelField
			Reasoning struct{ Effort string }
			Effort    string `json:"reasoning_effort"`
		}
		if err := json.Unmarshal(call.body, &body); err != nil && (c.Model != "" || bytes.HasPrefix(bytes.TrimSpace(call.body), []byte("{"))) {
			return false
		}
		model, effort = body.Model.value, body.Effort
		if effort == "" {
			effort = body.Reasoning.Effort
		}
	}
	if len(model) > 512 || len(effort) > 64 || (c.Model != "" && model != "" && c.Model != model) {
		return false
	}
	if c.Model == "" {
		c.Model = model
	}
	if c.Effort == "" {
		c.Effort = effort
	}
	return true
}

func (s *Server) reject(w http.ResponseWriter, c contract.LeaseClaims, d contract.TurnDenial) {
	if d.Code == "" {
		d.Code = contract.ErrCodeCapacityUnavailable
	}
	if d.OccurredAt.IsZero() {
		d.OccurredAt = time.Now().UTC()
		if delay := d.NextReleaseAt.Sub(d.OccurredAt); delay > 0 {
			d.RetryAfterSeconds = int((delay + time.Second - 1) / time.Second)
		}
	}
	if err := s.db.RecordDenial(c, d); err != nil {
		http.Error(w, "ledger unavailable", 503)
		return
	}
	status := http.StatusTooManyRequests
	switch d.Code {
	case contract.ErrCodeUserDisabled, contract.ErrCodeModelNotAllowed:
		status = http.StatusForbidden
	case contract.ErrCodeCapacityUnavailable:
		status = http.StatusServiceUnavailable
	}
	if d.RetryAfterSeconds > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(d.RetryAfterSeconds))
	}
	http.Error(w, d.Code, status)
}

type inference struct {
	capacity contract.TurnDenial
	r        *http.Request
	request  store.Request
	path     string
	body     []byte
	token    string
	turn     *acp.Request
}

// Report the earliest known account release only after exhausting retries.
func (call *inference) noteCapacity(d contract.TurnDenial) {
	if call.capacity.NextReleaseAt.IsZero() || (!d.NextReleaseAt.IsZero() && d.NextReleaseAt.Before(call.capacity.NextReleaseAt)) {
		call.capacity = d
	}
}

// try returns true once a response is committed or retry is unsafe. Only
// explicit provider rejections are replayable, never ambiguous network errors.
func (s *Server) try(w http.ResponseWriter, call *inference, a store.Account) bool {
	rejected := ""
	for {
		hold, err := s.ledger.Reserve(call.request, a)
		if err != nil {
			d, denied := errors.AsType[*store.Denied](err)
			switch {
			case errors.Is(err, store.ErrCapacity):
				if denied {
					call.noteCapacity(d.TurnDenial)
				}
				return false
			case denied:
				s.reject(w, call.request.Claims, d.TurnDenial)
			case errors.Is(err, store.ErrDuplicate):
				http.Error(w, "duplicate request", 409)
			default:
				http.Error(w, "ledger unavailable", 503)
			}
			return true
		}
		result := store.Result{Status: "failed"}
		var failure pool.Failure
		var retryAfter, used string
		var committed bool
		if call.turn != nil {
			failure, retryAfter, committed = s.turn(w, *call, a, &result)
		} else {
			failure, retryAfter, used, committed = s.forward(w, *call, a, rejected, &result)
		}
		if err = s.ledger.Settle(hold.ID, result); err != nil {
			s.ledger.RevokeTree(call.request.Claims.RootTurnID)
			if errors.Is(err, store.ErrOverrun) {
				s.db.MarkUnhealthy(a.ID)
			}
			if !committed {
				http.Error(w, "ledger unavailable", 503)
			} else if call.turn != nil {
				endTurn(w, false)
			}
			return true
		}
		if committed {
			if call.turn != nil {
				endTurn(w, result.Status == "succeeded" && call.r.Context().Err() == nil)
			}
			return true
		}
		if call.r.Context().Err() != nil {
			http.Error(w, "lease ended", 401)
			return true
		}
		if failure == pool.Unauthorized && a.Engine != contract.EngineDSH && a.Auth == contract.AuthOAuthSubscription && rejected == "" && used != "" {
			rejected = used
			continue
		}
		if failure == pool.Other {
			if result.Status == "refresh_failed" {
				// No inference was sent on this attempt. Try another account
				// without cooling this one down for subsequent requests.
				return false
			}
			http.Error(w, "upstream request failed", 502)
			return true
		}
		if err = s.pool.Fail(a, failure, retryAfter); err != nil {
			s.reject(w, call.request.Claims, call.capacity)
			return true
		}
		if failure == pool.RateLimited || failure == pool.Exhausted {
			if cooled, e := s.db.Account(a.ID); e == nil && cooled.CooldownUntil.After(time.Now()) {
				call.noteCapacity(contract.TurnDenial{Code: contract.ErrCodeCapacityUnavailable, NextReleaseAt: cooled.CooldownUntil})
			}
		}
		return false
	}
}

func (s *Server) forward(w http.ResponseWriter, call inference, a store.Account, rejected string, result *store.Result) (pool.Failure, string, string, bool) {
	ctx := call.r.Context()
	cred, err := s.oauth.Credential(ctx, a, rejected)
	if err != nil {
		if errors.Is(err, oauth.ErrRefresh) {
			result.Status = "refresh_failed"
			if errors.Is(err, oauth.ErrRefreshInvalid) {
				return pool.Unauthorized, "", "", false
			}
		}
		return pool.Other, "", "", false
	}
	if _, err = s.ledger.VerifyLease(call.token, contract.ScopeGatewayProxy); err != nil {
		result.Status = "canceled"
		return pool.Other, "", "", false
	}
	req, err := upstream(ctx, call, a, cred)
	if err != nil || ctx.Err() != nil {
		return pool.Other, "", "", false
	}
	resp, err := s.client.Do(req)
	if err != nil {
		result.Uncertain = !preSendError(err)
		if ctx.Err() != nil {
			result.Status = "canceled"
		}
		return pool.Other, "", "", false
	}
	defer resp.Body.Close()
	scrub := newScrubber(a.ID, cred.APIKey, cred.AccessToken, cred.RefreshToken, cred.ClientSecret, cred.ChatGPTAccountID, call.token)
	for _, name := range []string{"X-Request-Id", "Request-Id"} {
		if v := resp.Header.Get(name); v != "" && len(v) <= 256 {
			result.ProviderRequestID = string(scrub.filter([]byte(v), true))
			break
		}
	}
	// DeepSeek can report an invalid account grant inside an HTTP 200
	// envelope. Peek only at bounded JSON, never stall a live event stream.
	if a.Engine == contract.EngineDSH && resp.StatusCode == http.StatusOK && !isSSE(resp) {
		buf := bufio.NewReaderSize(resp.Body, 32<<10)
		b, err := buf.Peek(buf.Size())
		if err != nil && err != io.EOF {
			// Peek consumed the transport error. Keep the reservation and never
			// retry an ambiguous response as if the provider rejected it.
			result.Status = "interrupted"
			result.Uncertain = true
			return pool.Other, "", "", false
		}
		if err == io.EOF && pool.ClassifyDSH(resp.StatusCode, b) == pool.Unauthorized {
			result.Status = string(pool.Unauthorized)
			return pool.Unauthorized, "", "", false
		}
		resp.Body = io.NopCloser(buf)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
		classify := pool.Classify
		if a.Engine == contract.EngineDSH {
			classify = pool.ClassifyDSH
		}
		reason := classify(resp.StatusCode, b)
		result.Status = string(reason)
		if reason == pool.Other {
			status := resp.StatusCode
			result.Uncertain = status >= 500 || status == http.StatusRequestTimeout
			if status < 400 || status > 599 {
				status = 502
			}
			http.Error(w, "upstream request rejected", status)
			return reason, "", "", true
		}
		return reason, resp.Header.Get("Retry-After"), cred.AccessToken, false
	}
	stream(w, resp, a, scrub, result)
	if result.Status == string(pool.Unauthorized) {
		// A committed stream cannot be replayed, even on an expired grant.
		s.db.MarkUnhealthy(a.ID)
	}
	return "", "", "", true
}

func preSendError(err error) bool {
	op, ok := errors.AsType[*net.OpError](err)
	return errors.Is(err, netguard.ErrDestination) || ok && op.Op == "dial"
}

func upstream(ctx context.Context, call inference, a store.Account, c store.Credential) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, upstreamURL(a, call.path), bytes.NewReader(call.body))
	if err != nil {
		return nil, err
	}
	// Rebuild headers from scratch. Never relay sandbox auth, cookies,
	// forwarding metadata, alternate upstream hosts or user query credentials.
	req.Header.Set("Content-Type", "application/json")
	if call.r.Header.Get("Accept") == "text/event-stream" {
		req.Header.Set("Accept", "text/event-stream")
	}
	if a.Engine == contract.EngineClaude || a.Engine == contract.EngineDSH {
		for _, h := range []string{"Anthropic-Version", "Anthropic-Beta"} {
			if v := strings.Join(call.r.Header.Values(h), ","); v != "" {
				req.Header.Set(h, v)
			}
		}
		if a.Engine == contract.EngineDSH {
			if v := call.r.Header.Get("X-DeepSeek-Harness-Compact"); v != "" {
				req.Header.Set("X-DeepSeek-Harness-Compact", v)
			}
		} else if call.r.URL.Query().Get("beta") == "true" {
			req.URL.RawQuery = "beta=true"
		}
	}
	if a.Engine == contract.EngineAntigravity && call.r.URL.Query().Get("alt") == "sse" {
		req.URL.RawQuery = "alt=sse"
	}
	applyCredential(req, a, c)
	return req, nil
}

// Keep these in sync with the CLIs pinned in Dockerfile.sandbox.
const (
	codexVersion = "0.180.0"
	grokVersion  = "1.0.116"
)

func codexBackend(a store.Account) bool {
	return a.Engine == contract.EngineCodex && a.Auth == contract.AuthOAuthSubscription &&
		strings.TrimRight(a.BaseURL, "/") == "https://chatgpt.com/backend-api/codex"
}

// Older subscriptions stored the public API URL. Leave custom upstreams alone.
func grokBackend(a store.Account) bool {
	if a.Engine != contract.EngineGrok || a.Auth != contract.AuthOAuthSubscription {
		return false
	}
	switch strings.TrimRight(a.BaseURL, "/") {
	case "https://api.x.ai", "https://api.x.ai/v1", oauth.GrokProxyURL, oauth.GrokProxyURL + "/v1":
		return true
	}
	return false
}

func upstreamURL(a store.Account, path string) string {
	base := strings.TrimRight(a.BaseURL, "/")
	if grokBackend(a) {
		base = oauth.GrokProxyURL
	}
	if strings.HasSuffix(base, "/v1") && strings.HasPrefix(path, "/v1/") {
		path = strings.TrimPrefix(path, "/v1")
	}
	if codexBackend(a) {
		path = strings.TrimPrefix(path, "/v1")
	}
	return base + path
}

func applyCredential(req *http.Request, a store.Account, c store.Credential) {
	switch {
	case a.Engine == contract.EngineDSH && a.Auth == contract.AuthOAuthSubscription:
		req.Header.Set("X-DSH-Auth-Token", c.AccessToken)
	case a.Auth == contract.AuthOAuthSubscription:
		req.Header.Set("Authorization", "Bearer "+c.AccessToken)
		switch {
		case grokBackend(a):
			req.Header.Set("User-Agent", "grok-shell/"+grokVersion+" (linux; x86_64)")
			req.Header.Set("X-XAI-Token-Auth", "xai-grok-cli")
			req.Header.Set("X-Grok-Client-Version", grokVersion)
			req.Header.Set("X-Grok-Client-Mode", "headless")
			if req.Method == http.MethodPost {
				req.Header.Set("X-Grok-Client-Identifier", "grok-shell")
				req.Header.Set("X-AuthenticateResponse", "authenticate-response")
			} else {
				req.Header.Set("Accept", "*/*")
			}
		case codexBackend(a):
			if c.ChatGPTAccountID != "" {
				req.Header.Set("ChatGPT-Account-Id", c.ChatGPTAccountID)
			}
			req.Header.Set("Originator", "codex_cli_rs")
			req.Header.Set("User-Agent", "codex_cli_rs/"+codexVersion)
			req.Header.Set("OpenAI-Beta", "responses=experimental")
			if req.URL.Path == "/backend-api/codex/responses" {
				req.Header.Set("Accept", "text/event-stream")
			}
		case a.Engine == contract.EngineClaude:
			if req.Header.Get("Anthropic-Version") == "" {
				req.Header.Set("Anthropic-Version", "2023-06-01")
			}
			const beta = "oauth-2025-04-20"
			current := req.Header.Get("Anthropic-Beta")
			for item := range strings.SplitSeq(current, ",") {
				if strings.TrimSpace(item) == beta {
					return
				}
			}
			req.Header.Set("Anthropic-Beta", strings.Trim(current+","+beta, ","))
		}
	case a.Engine == contract.EngineClaude || a.Engine == contract.EngineDSH:
		req.Header.Set("X-Api-Key", c.APIKey)
	case a.Engine == contract.EngineAntigravity:
		req.Header.Set("X-Goog-Api-Key", c.APIKey)
	default:
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
}
