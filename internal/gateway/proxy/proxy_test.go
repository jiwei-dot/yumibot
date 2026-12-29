package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/acp"
	"github.com/jiwei-dot/yumibot/internal/gateway/ledger"
	"github.com/jiwei-dot/yumibot/internal/gateway/netguard"
	"github.com/jiwei-dot/yumibot/internal/gateway/oauth"
	"github.com/jiwei-dot/yumibot/internal/gateway/pool"
	"github.com/jiwei-dot/yumibot/internal/gateway/store"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func testServer(t *testing.T) (*Server, string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "gateway.db"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	l := ledger.New(db)
	s := New(db, l, pool.New(db), oauth.New(db, nil), netguard.New("up.example"))
	if err = db.PutPool(store.Pool{ID: "p", Name: "default"}); err != nil {
		t.Fatal(err)
	}
	if err = db.SyncUserQuota("u", contract.UserQuota{DailyAPIMicros: 10000, RootTurnAPIMicros: 10000, RequestsPerMinute: 500}); err != nil {
		t.Fatal(err)
	}
	v, err := l.IssueLease(contract.LeaseRequest{UserID: "u", SandboxID: "sandbox", ThreadID: "thread", TurnID: "root", RootTurnID: "root", Scopes: []contract.LeaseScope{contract.ScopeGatewayProxy}, TTLSeconds: 120})
	if err != nil {
		t.Fatal(err)
	}
	return s, v.Token
}

func add(t *testing.T, s *Server, id string, kind contract.EngineKind, auth contract.AuthKind, priority int) {
	t.Helper()
	a := store.Account{ID: id, PoolID: "p", Engine: kind, Auth: auth, Priority: priority, BaseURL: "https://up.example", Metadata: store.Metadata{ReserveMicros: 100, InputMicrosPerMillion: 1000000, OutputMicrosPerMillion: 2000000}}
	c := store.Credential{APIKey: "key-" + id}
	if auth == contract.AuthOAuthSubscription {
		c = store.Credential{AccessToken: "access-" + id, RefreshToken: "refresh-" + id}
	}
	if err := s.db.PutAccount(a, &c); err != nil {
		t.Fatal(err)
	}
}

func send(h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestControlAndCredentialHygiene(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	s, token := testServer(t)
	control := s.Control("control-secret")
	admin := func(method, path, body string) string {
		t.Helper()
		w := send(control, method, "/control/"+path, "control-secret", body)
		if w.Code/100 != 2 {
			t.Fatalf("%s %d %s", path, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "sensitive-value") {
			t.Fatal("provider secret in C1 response")
		}
		return w.Body.String()
	}
	if send(control, "GET", "/control/accounts", token, "").Code != 401 {
		t.Fatal("C1 accepted lease")
	}
	if send(s, "POST", "/openai/v1/responses", "control-secret", "").Code != 401 {
		t.Fatal("C3 accepted C1 secret")
	}
	if send(s, "GET", "/control/accounts", token, "").Code != 404 {
		t.Fatal("C1 exposed on C3")
	}
	admin("PUT", "pools/private", `{"name":"Codex"}`)
	admin("PUT", "accounts/internal-id", `{"engine_family":"codex","pool_id":"private","auth_kind":"api_key","credential":{"api_key":"sensitive-value"},"base_url":"https://up.example","metadata":{"reserve_micros":20}}`)
	admin("GET", "pools", "")
	if !strings.Contains(admin("GET", "accounts", ""), "internal-id") {
		t.Fatal("missing account")
	}
	if send(control, "PUT", "/control/accounts/internal-id", "control-secret", `{"base_url":"https://forbidden.example","credential":{"api_key":"sensitive-value"}}`).Code != 400 {
		t.Fatal("accepted untrusted host")
	}
	admin("PUT", "quotas/u", `{"daily_api_micros":100,"root_turn_api_micros":100,"requests_per_minute":5}`)
	var v contract.Lease
	if err := json.Unmarshal([]byte(admin("POST", "leases", `{"user_id":"u","sandbox_id":"sandbox","turn_id":"second","root_turn_id":"second","thread_id":"thread","scopes":["gateway_proxy"],"ttl_seconds":60}`)), &v); err != nil {
		t.Fatal(err)
	}
	admin("POST", "leases/verify", fmt.Sprintf(`{"token":%q,"required_scope":"gateway_proxy"}`, v.Token))
	for _, status := range []int{200, 400, 0} {
		s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Authorization") != "Bearer sensitive-value" {
				t.Error("wrong key")
			}
			if status == 0 {
				return nil, errors.New("sensitive-value internal-id")
			}
			res := response(status, `{"data":"sensitive-value internal-id"}`)
			res.Header.Set("Set-Cookie", "sensitive-value")
			res.Header.Set("X-Request-Id", "sensitive-value")
			return res, nil
		})
		w := send(s, "POST", "/openai/v1/responses", v.Token, "{}")
		if status != 0 && w.Code != status {
			t.Fatalf("unexpected status %d", w.Code)
		}
		if status == 0 && w.Code != 502 {
			t.Fatal("transport error ignored")
		}
		wire := fmt.Sprint(w.Header(), w.Body.String(), logs.String())
		if strings.Contains(wire, "sensitive-value") || strings.Contains(wire, "internal-id") {
			t.Fatal("provider secret or account ID leaked")
		}
	}
	admin("POST", "usage/query", "{}")
	admin("POST", "leases/revoke-tree", `{"turn_id":"second"}`)
	if send(s, "POST", "/openai/v1/responses", v.Token, "{}").Code != 401 {
		t.Fatal("revoked lease")
	}
	admin("DELETE", "accounts/internal-id", "")
	admin("DELETE", "pools/private", "")
}

func TestFailoverAndIdempotency(t *testing.T) {
	s, token := testServer(t)
	add(t, s, "private-one", contract.EngineCodex, contract.AuthOAuthSubscription, 2)
	add(t, s, "private-two", contract.EngineCodex, contract.AuthOAuthSubscription, 1)
	add(t, s, "private-api", contract.EngineCodex, contract.AuthAPIKey, 100)
	calls := 0
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		calls++
		b, _ := io.ReadAll(r.Body)
		if string(b) != "input" || r.URL.String() != "https://up.example/v1/responses" || strings.Contains(fmt.Sprint(r.Header), token) || r.Header.Get("Cookie") != "" {
			t.Error("unsanitized or changed request")
		}
		switch r.Header.Get("Authorization") {
		case "Bearer access-private-one":
			res := response(429, "private-one")
			res.Header.Set("Retry-After", "360")
			return res, nil
		case "Bearer access-private-two":
			return response(429, `{"error":{"code":"insufficient_quota"}}`), nil
		case "Bearer key-private-api":
			res := response(200, "data: {\"response\":{\"usage\":{\"input_tokens\":2,\"output_tokens\":5}}}\n\ndata: [DONE]\n\n")
			res.Header.Set("Content-Type", "text/event-stream")
			res.Header.Set("X-Request-Id", "req_123")
			return res, nil
		default:
			t.Fatal("wrong provider key")
			return nil, nil
		}
	})
	sendOne := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/openai/v1/responses?key="+token, strings.NewReader("input"))
		r.Header.Set("X-Api-Key", token)
		r.Header.Set("Cookie", "sandbox")
		r.Header.Set("Idempotency-Key", "same")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	w := sendOne()
	if calls != 3 || w.Code != 200 || !w.Flushed || !strings.Contains(w.Body.String(), "[DONE]") || strings.Contains(w.Body.String(), "private-") {
		t.Fatal(calls, w.Code, w.Body.String())
	}
	if sendOne().Code != 409 || calls != 3 {
		t.Fatal("duplicate replayed")
	}
	u, err := s.db.QueryUsage(contract.UsageFilter{UserID: "u"})
	if err != nil || len(u.Attempts) != 3 || u.CostMicros != 12 || u.InputTokens != 2 || u.OutputTokens != 5 {
		t.Fatal(u, err)
	}
	for i, a := range u.Attempts {
		if a.Status != []string{"succeeded", "window_exhausted", "rate_limited"}[i] || a.RequestID != u.Attempts[0].RequestID {
			t.Fatal(a)
		}
	}
	if u.Attempts[0].UsageSource != contract.UsageProviderExact || u.Attempts[0].ProviderRequestID != "req_123" {
		t.Fatal(u)
	}
}

type rotate struct{ calls atomic.Int32 }

func (f *rotate) Refresh(context.Context, string) (store.Credential, error) {
	f.calls.Add(1)
	return store.Credential{AccessToken: "renewed", RefreshToken: "rotated"}, nil
}

func TestUnauthorizedRefreshOnce(t *testing.T) {
	for _, success := range []bool{false, true} {
		s, token := testServer(t)
		add(t, s, "private-sub", contract.EngineClaude, contract.AuthOAuthSubscription, 1)
		add(t, s, "private-api", contract.EngineClaude, contract.AuthAPIKey, 2)
		f := new(rotate)
		s.oauth = oauth.New(s.db, map[contract.EngineKind]oauth.Refresher{contract.EngineClaude: f})
		calls := 0
		s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 3 {
				if success || r.Header.Get("X-Api-Key") != "key-private-api" {
					t.Fatal("expected API fallback")
				}
				return response(200, "{}"), nil
			}
			if calls == 2 && r.Header.Get("Authorization") != "Bearer renewed" {
				t.Fatal("missing refreshed token")
			}
			if calls == 2 && success {
				return response(200, "{}"), nil
			}
			return response(401, "invalid"), nil
		})
		w := send(s, "POST", "/anthropic/v1/messages", token, "{}")
		if w.Code != 200 || f.calls.Load() != 1 || (!success && calls != 3) || (success && calls != 2) {
			t.Fatal(w.Code, calls, f.calls.Load())
		}
		usage, err := s.db.QueryUsage(contract.UsageFilter{})
		// Attempts are ordered newest-first, so the second attempt is index len-2.
		if err != nil || len(usage.Attempts) != calls || usage.Attempts[calls-2].UsageSource != map[bool]contract.UsageSource{true: contract.UsageMissing, false: contract.UsageEstimated}[success] {
			t.Fatal(usage, err)
		}
	}
}

func TestUnauthorizedRefreshFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"timeout", 0, "", store.Healthy},
		{"unavailable", 503, "<html>unavailable</html>", store.Healthy},
		{"rate limited", 429, `{"error":"rate_limited"}`, store.Healthy},
		{"revoked", 400, `{"error":"invalid_grant"}`, store.Unhealthy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, lease := testServer(t)
			add(t, s, "sub", contract.EngineCodex, contract.AuthOAuthSubscription, 1)
			s.oauth = oauth.New(s.db, map[contract.EngineKind]oauth.Refresher{
				contract.EngineCodex: oauth.TokenEndpoint{
					Guard: loginPolicy{netguard.New("up.example"), s.client}, Endpoint: "https://up.example/token",
				},
			})
			rejections, refreshes := 0, 0
			s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/token" {
					refreshes++
					if rejections != refreshes || r.ParseForm() != nil || r.Form.Get("refresh_token") != "refresh-sub" {
						t.Fatal("expected one refresh per rejected access token")
					}
					if refreshes == 1 {
						if tc.status == 0 {
							return nil, context.DeadlineExceeded
						}
						return response(tc.status, tc.body), nil
					}
					return response(200, `{"access_token":"renewed","expires_in":3600}`), nil
				}
				switch r.Header.Get("Authorization") {
				case "Bearer access-sub":
					rejections++
					return response(401, ""), nil
				case "Bearer renewed":
					return response(200, "{}"), nil
				default:
					t.Fatal("unexpected credential")
					return nil, nil
				}
			})
			request := func() int { return send(s, "POST", "/openai/v1/responses", lease, "{}").Code }
			if code := request(); code != 503 || rejections != 1 || refreshes != 1 {
				t.Fatalf("first request returned %d, rejections=%d refreshes=%d", code, rejections, refreshes)
			}
			a, err := s.db.Account("sub")
			if err != nil || a.Status != tc.want {
				t.Fatalf("account status = %q, want %q, err=%v", a.Status, tc.want, err)
			}
			if tc.want == store.Healthy {
				if code := request(); code != 200 || refreshes != 2 {
					t.Fatalf("recovery returned %d, refreshes=%d", code, refreshes)
				}
			} else if code := request(); code != 503 || rejections != 1 || refreshes != 1 {
				t.Fatal("retried a revoked credential")
			}
		})
	}
}

func TestLiveStreamRevocation(t *testing.T) {
	s, token := testServer(t)
	add(t, s, "private-api", contract.EngineGrok, contract.AuthAPIKey, 1)
	stopped := make(chan struct{})
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		rd, wr := io.Pipe()
		go func() {
			defer close(stopped)
			defer wr.Close()
			io.WriteString(wr, "data: first\n\ndata: key-priv")
			io.WriteString(wr, "ate-api\n\n")
			<-r.Context().Done()
			wr.CloseWithError(context.Canceled)
		}()
		return &http.Response{Body: rd, StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}}, nil
	})
	live := httptest.NewServer(s)
	defer live.Close()
	defer s.ledger.RevokeTree("root")
	r, _ := http.NewRequest("POST", live.URL+"/xai/v1/chat/completions", strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer "+token)
	client := live.Client()
	client.Timeout = 5 * time.Second
	res, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	reader := bufio.NewReader(res.Body)
	for _, want := range []string{"data: first\n", "\n", "data: [redacted]\n"} {
		if line, err := reader.ReadString('\n'); err != nil || line != want {
			t.Fatalf("stream: %q %v", line, err)
		}
	}
	s.ledger.RevokeTree("root")
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("upstream still active")
	}
	io.ReadAll(reader)
	usage, err := s.db.QueryUsage(contract.UsageFilter{})
	if err != nil || len(usage.Attempts) != 1 || usage.Attempts[0].Status != "interrupted" || usage.CostMicros != 100 {
		t.Fatal(usage, err)
	}
}

func TestAntigravityAPIKeyAndPolicy(t *testing.T) {
	s, token := testServer(t)
	add(t, s, "private-api", contract.EngineAntigravity, contract.AuthAPIKey, 1)
	calls := 0
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.RawQuery != "alt=sse" || r.Header.Get("X-Goog-Api-Key") != "key-private-api" || r.Header.Get("Authorization") != "" {
			t.Error("incorrect Gemini credentials")
		}
		return response(200, `{"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":3}}`), nil
	})
	path := "/gemini/v1beta/models/gemini-pro:generateContent?alt=sse&key=untrusted"
	if send(s, "POST", path, token, "{}").Code != 200 {
		t.Fatal("gemini failed")
	}
	if send(s, "POST", "/gemini/v1/admin", token, "{}").Code != 404 {
		t.Fatal("unsupported path")
	}
	r := httptest.NewRequest("POST", path, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	r.ContentLength = MaxBodyBytes + 1
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 413 || calls != 1 {
		t.Fatal("oversized request forwarded")
	}
	u, err := s.db.QueryUsage(contract.UsageFilter{})
	if err != nil || u.CostMicros != 10 {
		t.Fatal(u, err)
	}
	s.db.Close()
	if send(s, "POST", path, token, "{}").Code != 503 || calls != 1 {
		t.Fatal("forwarded while store offline")
	}
}

func TestParallelSubscriptionRequests(t *testing.T) {
	s, token := testServer(t)
	a := store.Account{ID: "private-sub", PoolID: "p", Engine: contract.EngineCodex, Auth: contract.AuthOAuthSubscription, BaseURL: "https://up.example"}
	if err := s.db.PutAccount(a, &store.Credential{AccessToken: "expired", RefreshToken: "single-use", ExpiresAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	f := new(rotate)
	s.oauth = oauth.New(s.db, map[contract.EngineKind]oauth.Refresher{a.Engine: f})
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer renewed" {
			t.Error("stale provider token")
		}
		return response(200, `{"usage":{"input_tokens":1,"output_tokens":2},"message":"renewed rotated private-sub"}`), nil
	})
	const parallel = 40
	done := make(chan *httptest.ResponseRecorder, parallel)
	for range parallel {
		go func() { done <- send(s, "POST", "/openai/v1/chat/completions", token, "{}") }()
	}
	for range parallel {
		w := <-done
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"message":"[redacted] [redacted] [redacted]"`) {
			t.Error("credential hygiene failure", w.Code)
		}
	}
	u, err := s.db.QueryUsage(contract.UsageFilter{})
	if err != nil || len(u.Attempts) != parallel || u.CostMicros != 0 || u.InputTokens != parallel || u.OutputTokens != 2*parallel || f.calls.Load() != 1 {
		t.Fatal("parallel refresh or accounting failure", err)
	}
	for _, attempt := range u.Attempts {
		if attempt.UsageSource != contract.UsageEstimated {
			t.Fatal("missing subscription bill marked exact")
		}
	}
}

func TestAntigravityAccountsAndHTTPFallback(t *testing.T) {
	s, lease := testServer(t)
	control := s.Control("admin")
	const accounts = "/control/accounts"
	const base = "https://generativelanguage.googleapis.com"
	const path = "/gemini/v1beta/models/gemini-pro:streamGenerateContent?alt=sse"
	slot := store.Account{ID: "slot", PoolID: "p", Engine: contract.EngineAntigravity, Auth: contract.AuthOAuthSubscription, BaseURL: oauth.CodeAssistURL}
	for _, c := range []store.Credential{{AccessToken: "raw"}, {AntigravitySlot: "wrong"}, {AntigravitySlot: slot.ID, AccessToken: "raw"}} {
		if err := s.db.PutAccount(slot, &c); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("invalid slot credential returned %v", err)
		}
	}
	body := fmt.Sprintf(`{"pool_id":"p","engine_family":"antigravity","auth_kind":"oauth_subscription","base_url":%q,"credential":{"antigravity_slot":%q}}`, slot.BaseURL, slot.ID)
	if send(control, "PUT", accounts+"/"+slot.ID, "admin", body).Code != 400 {
		t.Fatal("manual slot creation accepted")
	}
	if err := s.db.PutAccount(slot, &store.Credential{AntigravitySlot: slot.ID}); err != nil {
		t.Fatal(err)
	}
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		t.Fatal("ACP slot used for HTTP")
		return nil, nil
	})
	if w := send(s, "POST", path, lease, "{}"); w.Code != 503 {
		t.Fatal("expected no HTTP account", w.Code)
	}
	const keyAccount = `{"id":"key","pool_id":"p","engine_family":"antigravity","auth_kind":"api_key","base_url":"https://generativelanguage.googleapis.com","metadata":{"reserve_micros":100},"credential":{"api_key":"original"}}`
	if w := send(control, "POST", accounts, "admin", keyAccount); w.Code != 204 {
		t.Fatal("create key", w.Code)
	}
	if w := send(control, "PUT", accounts+"/key", "admin", strings.Replace(keyAccount, "original", "updated", 1)); w.Code != 204 {
		t.Fatal("update key", w.Code)
	}
	const data = "data: " + `{"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2}}` + "\n\n"
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("X-Goog-Api-Key") != "updated" || r.Header.Get("Authorization") != "" {
			t.Fatal("incorrect API key headers")
		}
		if r.Method == "GET" && r.URL.String() == base+"/v1beta/models" {
			return response(200, "{}"), nil
		}
		if r.Method != "POST" || r.URL.String() != base+strings.TrimPrefix(path, "/gemini") {
			t.Fatal("unexpected inference URL", r.URL)
		}
		resp := response(200, data)
		resp.Header.Set("Content-Type", "text/event-stream")
		return resp, nil
	})
	if w := send(control, "POST", accounts+"/key/test", "admin", ""); !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatal(w.Body.String())
	}
	if w := send(s, "POST", path, lease, "{}"); w.Code != 200 || w.Body.String() != data {
		t.Fatal("expected API key stream", w.Code, w.Body.String())
	}
	usage, err := s.db.QueryUsage(contract.UsageFilter{UserID: "u"})
	if err != nil || len(usage.Attempts) != 1 || usage.InputTokens != 3 || usage.OutputTokens != 2 {
		t.Fatal("unexpected attempts or metering", usage, err)
	}
}

func TestAvailability(t *testing.T) {
	s, _ := testServer(t)
	h := s.Control("admin")
	const path = "/control/availability"
	if w := send(h, "GET", path, "bad", ""); w.Code != 401 {
		t.Fatal(w.Code)
	}
	check := func(want string) {
		t.Helper()
		w := send(h, "GET", path, "admin", "")
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	slot := store.Account{ID: "slot", PoolID: "p", Engine: contract.EngineAntigravity, Auth: contract.AuthOAuthSubscription, BaseURL: oauth.CodeAssistURL}
	if err := s.db.PutAccount(slot, &store.Credential{AntigravitySlot: slot.ID}); err != nil {
		t.Fatal(err)
	}
	check(`{"engines":[]}`)
	add(t, s, "one", contract.EngineCodex, contract.AuthAPIKey, 10)
	add(t, s, "two", contract.EngineCodex, contract.AuthOAuthSubscription, 20)
	add(t, s, "three", contract.EngineClaude, contract.AuthAPIKey, 5)
	check(`{"engines":["claude","codex"]}`)
	if err := s.db.MarkUnhealthy("one"); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Cooldown("two", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	check(`{"engines":["claude"]}`)
	add(t, s, "key", contract.EngineAntigravity, contract.AuthAPIKey, 10)
	check(`{"engines":["antigravity","claude"]}`)
}

const turnsPath = "/antigravity/v1/turns"
const slotID = "297bfc73-9f6f-4b15-a1ad-68320e80e517"

func addWorker(t *testing.T, s *Server, script string) string {
	t.Helper()
	a := store.Account{ID: slotID, PoolID: "p", Engine: contract.EngineAntigravity, Auth: contract.AuthOAuthSubscription, BaseURL: oauth.CodeAssistURL}
	if err := s.db.PutAccount(a, &store.Credential{AntigravitySlot: slotID}); err != nil {
		t.Fatal(err)
	}
	dir := s.slotDir(a)
	if err := os.MkdirAll(filepath.Join(dir, "initialized"), 0700); err != nil {
		t.Fatal(err)
	}
	s.SetACPWorker(&acp.Runner{Command: func(path string) *exec.Cmd {
		if path != dir {
			t.Error("wrong account")
		}
		cmd := exec.Command("sh", "-c", `set -e
read -r init
echo '{"id":1,"result":{"protocolVersion":1}}'
read -r session
echo '{"id":2,"result":{"sessionId":"s"}}'
read -r request
case "$request" in *set_config_option*)
 echo '{"id":3,"result":{"configOptions":[]}}'
 read -r request;;
esac
`+script)
		cmd.Dir = dir
		return cmd
	}})
	return dir
}

func geminiAccount(t *testing.T, s *Server) {
	t.Helper()
	a := store.Account{ID: "gemini-fallback", PoolID: "p", Engine: contract.EngineAntigravity, Auth: contract.AuthAPIKey, BaseURL: "https://generativelanguage.googleapis.com", Metadata: store.Metadata{ReserveMicros: 100, InputMicrosPerMillion: 1000000, OutputMicrosPerMillion: 2000000}}
	if err := s.db.PutAccount(a, &store.Credential{APIKey: "private-key"}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerTurn(t *testing.T) {
	s, token := testServer(t)
	h := s.Control("admin")
	dir := addWorker(t, s, fmt.Sprintf(`
echo '{"method":"session/update","params":{"update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"checking %s"}}}}'
echo '{"method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"answer %s"}}}}'
echo '{"method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"%s"}}}}'
echo '{"id":4,"result":{"stopReason":"end_turn","usage":{"inputTokens":5,"outputTokens":6,"thoughtTokens":7}}}'
`, slotID, token[:16], token[16:]))
	available := func(want bool) {
		t.Helper()
		w := send(h, "GET", "/control/availability", "admin", "")
		if w.Code != 200 || strings.Contains(w.Body.String(), "antigravity") != want {
			t.Fatal(w.Body.String())
		}
	}
	available(true)
	worker := s.worker
	s.SetACPWorker(nil)
	available(false)
	s.SetACPWorker(worker)
	if w := send(s, "POST", "/gemini/v1beta/models/gemini-pro:generateContent", token, "{}"); w.Code != 503 {
		t.Fatal("raw route selected ACP")
	}
	geminiAccount(t, s)
	s.client.Transport = transport(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected fallback"); return nil, nil })
	w := send(s, "POST", turnsPath, token, `{"model":"gemini-4-neon","effort":"high","prompt":"hello"}`)
	if w.Code != 200 || !w.Flushed || w.Header().Get("Content-Type") != "text/event-stream" || w.Body.String() != `data: {"type":"summary","text":"checking [redacted]"}

data: {"type":"answer","text":"answer "}

data: {"type":"answer","text":"[redacted]"}

data: {"type":"done"}

` {
		t.Fatal(w.Code, w.Body.String())
	}
	usage, err := s.db.QueryUsage(contract.UsageFilter{UserID: "u"})
	if err != nil || len(usage.Attempts) != 1 || usage.InputTokens != 5 || usage.OutputTokens != 13 || usage.ReasoningTokens != 7 || usage.Attempts[0].Status != "succeeded" {
		t.Fatal(err, usage)
	}
	if err := os.Remove(filepath.Join(dir, "initialized")); err != nil {
		t.Fatal(err)
	}
	available(true)
	if err := s.db.MarkUnhealthy("gemini-fallback"); err != nil {
		t.Fatal(err)
	}
	available(false)
}

func TestTurnsStrictAndLeaseBound(t *testing.T) {
	s, token := testServer(t)
	geminiAccount(t, s)
	if w := send(s, "POST", turnsPath, "wrong", `{"prompt":"ok"}`); w.Code != 401 {
		t.Fatal(w.Code)
	}
	for _, body := range []string{`{"prompt":"a","prompt":"b"}`, `{"prompt":"ok","model":null}`, `{"prompt":"ok","account_id":"other"}`, `{"prompt":"ok","slot":"/db"}`, `{"prompt":"ok","args":["--login"]}`, `{"prompt":"ok","url":"http://localhost"}`, `{"model":"../admin","prompt":"ok"}`, `{"prompt":"ok"}{}`, `{"prompt":" "}`, `{"prompt":"ok","effort":"--flag"}`} {
		if w := send(s, "POST", turnsPath, token, body); w.Code != 400 {
			t.Fatal(w.Code, body)
		}
	}
	if w := send(s, "POST", turnsPath, token, strings.Repeat("x", 4<<20+1)); w.Code != 413 {
		t.Fatal(w.Code)
	}
	if w := send(s, "POST", turnsPath, token, `{"model":"claude-foo","prompt":"a"}`); w.Code != 503 {
		t.Fatal(w.Code)
	}
	if err := s.db.SyncUserQuota("u", contract.UserQuota{}); err != nil {
		t.Fatal(err)
	}
	if w := send(s, "POST", turnsPath, token, `{"prompt":"hello"}`); w.Code != 429 {
		t.Fatal(w.Code)
	}
	if _, err := s.ledger.VerifyLease(token, contract.ScopeGatewayProxy); err == nil {
		t.Fatal("quota did not revoke lease")
	}
}

func TestTurnsFallback(t *testing.T) {
	for _, mode := range []string{"only-key", "quota", "partial", "tool"} {
		t.Run(mode, func(t *testing.T) {
			s, token := testServer(t)
			geminiAccount(t, s)
			if mode != "only-key" {
				script := `echo '{"id":4,"error":{"message":"RESOURCE_EXHAUSTED private"}}'`
				if mode == "partial" {
					script = `echo '{"method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"partial"}}}}'
` + script
				}
				if mode == "tool" {
					script = `echo '{"method":"session/update","params":{"update":{"sessionUpdate":"tool_call","title":"private"}}}'
read -r cancel`
				}
				addWorker(t, s, script)
			}
			calls := 0
			s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				calls++
				body, _ := io.ReadAll(r.Body)
				if r.URL.String() != "https://generativelanguage.googleapis.com/v1beta/models/gemini-3-pro:streamGenerateContent?alt=sse" || r.Header.Get("X-Goog-Api-Key") != "private-key" || r.Header.Get("Authorization") != "" || !bytes.Contains(body, []byte(`"thinkingLevel":"HIGH"`)) || !bytes.Contains(body, []byte(`"text":"hello"`)) {
					t.Fatal(r.URL, string(body))
				}
				return response(200, `data: {"candidates":[{"content":{"parts":[{"thought":true,"text":"checking"},{"text":"private-key"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2,"thoughtsTokenCount":1}}

`), nil
			})
			w := send(s, "POST", turnsPath, token, `{"model":"gemini-3-pro","prompt":"hello","effort":"high"}`)
			out := w.Body.String()
			if w.Code != 200 || strings.Contains(out, "private") {
				t.Fatal(w.Code, out)
			}
			if mode == "partial" || mode == "tool" {
				if calls != 0 || !strings.Contains(out, `"type":"error"`) || strings.Contains(out, `"done"`) {
					t.Fatal(calls, out)
				}
				return
			}
			if calls != 1 || !strings.Contains(out, `"type":"summary"`) || !strings.Contains(out, `"type":"answer","text":"[redacted]"`) || !strings.Contains(out, `"type":"done"`) {
				t.Fatal(calls, out)
			}
			got, err := s.db.QueryUsage(contract.UsageFilter{UserID: "u"})
			want := 1
			if mode == "quota" {
				want = 2
			}
			if err != nil || len(got.Attempts) != want || got.InputTokens != 4 || got.OutputTokens != 3 || got.ReasoningTokens != 1 || got.Attempts[0].CostMicros != 10 {
				t.Fatal(got, err)
			}
		})
	}
}

func TestWorkerLeaseRevocation(t *testing.T) {
	s, token := testServer(t)
	dir := addWorker(t, s, `echo '{"method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"started"}}}}'
read -r cancel
echo "$cancel" >canceled`)
	server := httptest.NewServer(s)
	defer server.Close()
	req, _ := http.NewRequest("POST", server.URL+turnsPath, strings.NewReader(`{"prompt":"go"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	client := http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	s.ledger.RevokeTree("root")
	body, err := io.ReadAll(resp.Body)
	canceled, _ := os.ReadFile(filepath.Join(dir, "canceled"))
	if err != nil || !bytes.Contains(canceled, []byte("session/cancel")) || !bytes.Contains(body, []byte(`"type":"error"`)) {
		t.Fatal(string(body), string(canceled), err)
	}
	got, err := s.db.QueryUsage(contract.UsageFilter{UserID: "u"})
	if err != nil || len(got.Attempts) != 1 || got.Attempts[0].Status != "canceled" {
		t.Fatal(got, err)
	}
}

func TestGeminiRejectionReleasesReservation(t *testing.T) {
	s, token := testServer(t)
	geminiAccount(t, s)
	s.client.Transport = transport(func(*http.Request) (*http.Response, error) { return response(400, "private-key"), nil })
	w := send(s, "POST", turnsPath, token, `{"prompt":"hello"}`)
	got, err := s.db.QueryUsage(contract.UsageFilter{UserID: "u"})
	if err != nil || len(got.Attempts) != 1 || got.Attempts[0].CostMicros != 0 || !strings.Contains(w.Body.String(), `"type":"error"`) || strings.Contains(w.Body.String(), "private-key") {
		t.Fatal(got, err, w.Body.String())
	}
}

func TestProviderUsage(t *testing.T) {
	for _, tc := range []struct {
		name                                               string
		engine                                             contract.EngineKind
		auth                                               contract.AuthKind
		path, model, body                                  string
		input, cached, created, output, reasoning, eq, api int64
	}{
		{"Claude", contract.EngineClaude, contract.AuthOAuthSubscription, "/anthropic/v1/messages", "claude-sonnet-4-6",
			`{"usage":{"input_tokens":100,"cache_read_input_tokens":80,"cache_creation_input_tokens":10,"output_tokens":20}}`, 100, 80, 10, 20, 0, 662, 0},
		{"Grok", contract.EngineGrok, contract.AuthAPIKey, "/xai/v1/chat/completions", "grok-4",
			`{"usage":{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":80},"completion_tokens":20,"completion_tokens_details":{"reasoning_tokens":10},"cost_in_usd_ticks":990001}}`, 100, 80, 0, 20, 10, 91, 100},
		{"Gemini", contract.EngineAntigravity, contract.AuthAPIKey, "/gemini/v1beta/models/gemini-2.5-pro:generateContent", "gemini-2.5-pro",
			`{"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":80,"candidatesTokenCount":10,"thoughtsTokenCount":10}}`, 100, 80, 0, 20, 10, 235, 235},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, token := testServer(t)
			a := store.Account{ID: "private", PoolID: "p", Engine: tc.engine, Auth: tc.auth, BaseURL: "https://up.example", Metadata: store.Metadata{ReserveMicros: 1000}}
			cred := store.Credential{APIKey: "private-key"}
			if tc.auth == contract.AuthOAuthSubscription {
				cred = store.Credential{AccessToken: "private-access"}
			}
			if err := s.db.PutAccount(a, &cred); err != nil {
				t.Fatal(err)
			}
			s.client.Transport = transport(func(*http.Request) (*http.Response, error) { return response(200, tc.body), nil })
			if w := send(s, "POST", tc.path, token, fmt.Sprintf(`{"model":%q}`, tc.model)); w.Code != 200 {
				t.Fatal(w.Code, w.Body)
			}
			u, err := s.db.QueryUsage(contract.UsageFilter{})
			if err != nil || len(u.Attempts) != 1 || u.InputTokens != tc.input || u.CachedInputTokens != tc.cached || u.CacheCreationTokens != tc.created || u.OutputTokens != tc.output || u.ReasoningTokens != tc.reasoning || u.EquivalentCostMicros != tc.eq || u.CostMicros != tc.api || u.BudgetChargeMicros != max(tc.eq, tc.api) {
				t.Fatal(u, err)
			}
			if tc.engine == contract.EngineGrok && u.Attempts[0].CostSource != contract.CostProviderReported {
				t.Fatal(u)
			}
		})
	}
}

func TestCodexResponsesMetering(t *testing.T) {
	for _, kind := range []string{"response.completed", "response.incomplete", "response.done"} {
		t.Run(kind, func(t *testing.T) {
			s, token := testServer(t)
			a := store.Account{ID: "private", Engine: contract.EngineCodex, PoolID: "p", Auth: contract.AuthOAuthSubscription, BaseURL: "https://up.example"}
			if err := s.db.PutAccount(a, &store.Credential{AccessToken: "secret"}); err != nil {
				t.Fatal(err)
			}
			s.client.Transport = transport(func(*http.Request) (*http.Response, error) {
				payload := "event: response.created\r\ndata: {\"type\":\"response.created\",\"response\":{\"usage\":null}}\r\n\r\nevent: " + kind + "\r\ndata: " + fmt.Sprintf(`{"type":%q,"response":{"id":"resp_123","output":[{"type":"message","content":[{"type":"output_text","text":%q}]}],"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":80},"output_tokens":20,"output_tokens_details":{"reasoning_tokens":10},"total_tokens":120}}}`, kind, strings.Repeat("x", 3<<20)) + "\r\n\r\ndata: [DONE]\r\n\r\n"
				res := response(200, payload)
				if kind != "response.done" {
					res.Header.Set("Content-Type", "text/event-stream; charset=utf-8")
				}
				return res, nil
			})
			w := send(s, "POST", "/openai/v1/responses", token, `{"model":"gpt-5.4","reasoning":{"effort":"high"},"stream":true}`)
			u, err := s.db.QueryUsage(contract.UsageFilter{})
			if err != nil || w.Code != 200 || !w.Flushed || len(u.Attempts) != 1 || u.InputTokens != 100 || u.CachedInputTokens != 80 || u.OutputTokens != 20 || u.ReasoningTokens != 10 || u.CostMicros != 0 || u.EquivalentCostMicros != 370 || u.BudgetChargeMicros != 370 || u.Attempts[0].Effort != "high" || u.Attempts[0].CostSource != contract.CostPriceTable {
				t.Fatal(err, w.Code, u)
			}
		})
	}
}

func TestMissingUsageAndAmbiguousFailure(t *testing.T) {
	for _, mode := range []string{"missing", "partial", "network", "oversized"} {
		t.Run(mode, func(t *testing.T) {
			s, token := testServer(t)
			path, body := turnsPath, `{"prompt":"hello"}`
			if mode == "network" || mode == "oversized" {
				add(t, s, "sub", contract.EngineCodex, contract.AuthOAuthSubscription, 1)
				path, body = "/openai/v1/responses", `{"model":"gpt-6"}`
				s.client.Transport = transport(func(*http.Request) (*http.Response, error) {
					if mode == "network" {
						return nil, errors.New("interrupted")
					}
					return response(200, "data: "+strings.Repeat("x", maxMeterEvent+1)+"\n\n"), nil
				})
			} else {
				usage := ""
				if mode == "partial" {
					usage = `,"usage":{"inputTokens":7}`
				}
				addWorker(t, s, `echo '{"method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"answer"}}}}'
echo '{"id":3,"result":{"stopReason":"end_turn"`+usage+`}}'`)
			}
			w := send(s, "POST", path, token, body)
			if mode != "network" && (w.Code != 200 || path == turnsPath && !strings.Contains(w.Body.String(), `"done"`)) {
				t.Fatal(w.Code, w.Body.Len())
			}
			u, err := s.db.QueryUsage(contract.UsageFilter{})
			if err != nil || len(u.Attempts) != 1 || u.UnmeteredAttempts != 1 || u.CostMicros != 0 || u.BudgetChargeMicros <= 0 || u.BudgetChargeMicros != u.Attempts[0].ReservedMicros || u.Attempts[0].CostSource != contract.CostReservation || u.Attempts[0].UsageSource != contract.UsageMissing {
				t.Fatal(u, err)
			}
		})
	}
}
