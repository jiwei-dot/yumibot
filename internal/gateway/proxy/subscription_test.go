package proxy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/netguard"
	"github.com/jiwei-dot/yumibot/internal/gateway/oauth"
	"github.com/jiwei-dot/yumibot/internal/gateway/store"
)

func TestOAuthErrorsRedactedAndRetryable(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	s, _ := testServer(t)
	s.flows = oauth.NewFlowManager(s.db, loginPolicy{netguard.New("auth.x.ai"), s.client})
	h := s.Control("admin")
	post := func(path, body, code string) string {
		t.Helper()
		w := send(h, "POST", "/control/oauth/"+path, "admin", body)
		if strings.Contains(fmt.Sprint(w.Header(), w.Body.String(), logs.String()), "sensitive-") {
			t.Fatal("secret in OAuth response or logs")
		}
		if code != "" {
			var result contract.ProjectedResponse
			if w.Code != 400 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Error == nil || result.Error.Code != code || result.Error.Message == "" {
				t.Fatalf("missing safe diagnostic %s", code)
			}
		} else if w.Code != 200 {
			t.Fatal("unexpected OAuth failure")
		}
		return w.Body.String()
	}
	post("start", `{"pool_id":"p","engine_family":"grok","token_url":"https://blocked.example/sensitive-path"}`, "upstream_blocked")
	start := func() oauth.Started {
		var v oauth.Started
		if json.Unmarshal([]byte(post("start", `{"pool_id":"p","engine_family":"grok","mode":"pkce","client_id":"fixture","client_secret":"sensitive-secret"}`, "")), &v) != nil {
			t.Fatal("invalid start")
		}
		return v
	}
	flow := start()
	callback := func(prefix, params string) string {
		return fmt.Sprintf(`{"flow_id":%q,"callback_url":%q}`, flow.FlowID, prefix+"?state="+flow.State+"&"+params)
	}
	const redirect = "http://localhost:56121/callback"
	const params = "code=sensitive-code"
	for _, bad := range []string{"http://localhost:56122/callback", "http://127.0.0.1:56121/other", "https://localhost:56121/callback", "http://localhost.example:56121/callback"} {
		post("complete", callback(bad, params), "callback_mismatch")
	}
	for _, bad := range []string{params + "#sensitive-fragment", params + "&state=extra", params + "&code=duplicate", params + "&error=access_denied"} {
		post("complete", callback(redirect, bad), "callback_invalid")
	}
	calls := 0
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.ParseForm() != nil || r.Form.Get("code") != "sensitive-code" {
			t.Fatal("wrong code")
		}
		switch calls {
		case 1:
			return nil, errors.New("dial error sensitive-code sensitive-access")
		case 2:
			return response(503, "sensitive-access"), nil
		default:
			return response(200, `{"access_token":"sensitive-access","expires_in":3600}`), nil
		}
	})
	for _, code := range []string{"network_unreachable", "provider_rejected", "", "flow_not_found"} {
		post("complete", callback(redirect, params), code)
	}
	if calls != 3 {
		t.Fatal("bad retry or replay")
	}
	flow = start()
	post("complete", callback(redirect, "error=access_denied&error_description=sensitive-code"), "oauth_denied")
	post("complete", callback(redirect, params), "flow_not_found")
	for _, tc := range []struct{ reason, description, code string }{
		{"invalid_request", "client_secret is missing sensitive-code", "missing_client_secret"},
		{"invalid_client", "sensitive-access", "invalid_client"},
		{"invalid_grant", "sensitive-code", "invalid_grant"},
		{"invalid_scope", "sensitive-code", "provider_rejected"},
		{"sensitive-code", "sensitive-access", "provider_rejected"},
	} {
		s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			return response(400, fmt.Sprintf(`{"error":%q,"error_description":%q,"access_token":"sensitive-access"}`, tc.reason, tc.description)), nil
		})
		flow = start()
		body := post("complete", callback(redirect, params), tc.code)
		if tc.reason == "invalid_scope" && !strings.Contains(body, "(invalid_scope)") {
			t.Fatal("missing standard error token")
		}
		if tc.code == "invalid_grant" {
			post("complete", callback(redirect, params), "flow_not_found")
		}
	}
	post("start", `{"pool_id":"p","engine_family":"grok","mode":"device","client_id":"fixture","client_secret":"sensitive-secret"}`, "provider_rejected")
}

func TestCodexSubscriptionInferenceAndProbe(t *testing.T) {
	s, lease := testServer(t)
	s.flows = oauth.NewFlowManager(s.db, loginPolicy{netguard.New("auth.openai.com"), s.client})
	start, err := s.flows.Start(t.Context(), oauth.StartRequest{PoolID: "p", Engine: contract.EngineCodex, Mode: "pkce"})
	if err != nil {
		t.Fatal(err)
	}
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_account_id":"fixture-account"}}`))
	access := "e30." + claims + ".fake"
	calls := 0
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			if r.URL.String() != "https://auth.openai.com/oauth/token" {
				t.Fatal("wrong issuer")
			}
			return response(200, `{"access_token":"`+access+`","expires_in":3600}`), nil
		}
		if r.Header.Get("Authorization") != "Bearer "+access || r.Header.Get("ChatGPT-Account-Id") != "fixture-account" || r.Header.Get("Originator") == "" {
			t.Fatal("incorrect subscription headers")
		}
		if r.Method == "GET" {
			if r.URL.String() != "https://chatgpt.com/backend-api/codex/models?client_version="+codexVersion {
				t.Fatal("wrong probe URL")
			}
			return response(200, "{}"), nil
		}
		if r.URL.String() != "https://chatgpt.com/backend-api/codex/responses" || r.Header.Get("Accept") != "text/event-stream" {
			t.Fatal("wrong Responses request")
		}
		return response(200, `{"echo":"fixture-account"}`), nil
	})
	done, err := s.flows.Complete(t.Context(), oauth.CompleteRequest{FlowID: start.FlowID, State: start.State, Code: "fake-code"})
	if err != nil {
		t.Fatal(err)
	}
	w := send(s.Control("admin"), "POST", "/control/accounts/"+done.AccountID+"/test", "admin", "")
	if !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatal("Codex probe failed")
	}
	w = send(s, "POST", "/openai/v1/responses", lease, `{"stream":true}`)
	if w.Code != 200 || calls != 3 || strings.Contains(w.Body.String(), "fixture-account") {
		t.Fatal("Codex forwarding or redaction")
	}
}

func TestClaudeSubscriptionBeta(t *testing.T) {
	for _, beta := range []string{"", "other", "other, oauth-2025-04-20"} {
		r := httptest.NewRequest("POST", "/anthropic/v1/messages", nil)
		r.Header.Set("Anthropic-Beta", beta)
		req, err := upstream(t.Context(), inference{r: r, path: "/v1/messages"}, store.Account{Auth: contract.AuthOAuthSubscription, Engine: contract.EngineClaude, BaseURL: "https://api.anthropic.com"}, store.Credential{AccessToken: "fake"})
		if err != nil || req.Header.Get("Authorization") != "Bearer fake" || req.Header.Get("Anthropic-Version") == "" || strings.Count(req.Header.Get("Anthropic-Beta"), "oauth-2025-04-20") != 1 || !strings.Contains(req.Header.Get("Anthropic-Beta"), beta) {
			t.Fatal("Claude OAuth beta missing, duplicated or overwrote existing beta")
		}
	}
}

func grokSubscriptionHeaders() http.Header {
	h := make(http.Header)
	h.Set("Authorization", "Bearer fixture-access")
	h.Set("User-Agent", "grok-shell/1.0.116 (linux; x86_64)")
	h.Set("X-XAI-Token-Auth", "xai-grok-cli")
	h.Set("X-Grok-Client-Version", "1.0.116")
	h.Set("X-Grok-Client-Mode", "headless")
	return h
}

func TestGrokSubscriptionHeaders(t *testing.T) {
	const proxy = "https://cli-chat-proxy.grok.com"
	const responses = proxy + "/v1/responses"
	cli := grokSubscriptionHeaders()
	cli.Set("X-Grok-Client-Identifier", "grok-shell")
	cli.Set("X-AuthenticateResponse", "authenticate-response")
	for _, tc := range []struct {
		base    string
		auth    contract.AuthKind
		url     string
		headers http.Header
	}{
		{"https://api.x.ai", contract.AuthOAuthSubscription, responses, cli},
		{"https://api.x.ai/v1", contract.AuthOAuthSubscription, responses, cli},
		{proxy, contract.AuthOAuthSubscription, responses, cli},
		{proxy + "/v1", contract.AuthOAuthSubscription, responses, cli},
		{"https://api.x.ai/v1/", contract.AuthOAuthSubscription, responses, cli},
		{"https://api.x.ai", contract.AuthAPIKey, "https://api.x.ai/v1/responses", http.Header{"Authorization": {"Bearer fixture-key"}}},
		{"https://up.example/custom/v1/", contract.AuthOAuthSubscription, "https://up.example/custom/v1/responses", http.Header{"Authorization": {"Bearer fixture-access"}}},
	} {
		t.Run(string(tc.auth)+"/"+tc.base, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/xai/v1/responses", nil)
			for name := range cli {
				r.Header.Set(name, "untrusted")
			}
			r.Header.Set("X-Grok-User-Id", "untrusted")
			r.Header.Set("X-Goog-User-Project", "untrusted")
			r.Header.Set("ChatGPT-Account-Id", "untrusted")
			r.Header.Set("Accept", "text/event-stream")
			a := store.Account{Engine: contract.EngineGrok, BaseURL: tc.base, Auth: tc.auth}
			cred := store.Credential{AccessToken: "fixture-access", APIKey: "fixture-key"}
			req, err := upstream(t.Context(), inference{r: r, path: "/v1/responses"}, a, cred)
			if err != nil {
				t.Fatal(err)
			}
			want := tc.headers.Clone()
			want.Set("Content-Type", "application/json")
			want.Set("Accept", "text/event-stream")
			if req.Method != "POST" || req.URL.String() != tc.url || !reflect.DeepEqual(req.Header, want) {
				t.Fatalf("got %s %s %v, want POST %s %v", req.Method, req.URL, req.Header, tc.url, want)
			}
		})
	}
}

func TestGrokSubscriptionProbe(t *testing.T) {
	s, _ := testServer(t)
	a := store.Account{ID: "sub", PoolID: "p", Engine: contract.EngineGrok, Auth: contract.AuthOAuthSubscription, BaseURL: "https://api.x.ai"}
	if err := s.db.PutAccount(a, &store.Credential{AccessToken: "fixture-access"}); err != nil {
		t.Fatal(err)
	}
	h := s.Control("admin")
	for _, status := range []int{200, 400, 404, 405} {
		s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			checkGrokModelsRequest(t, r)
			return response(status, "{}"), nil
		})
		w := send(h, "POST", "/control/accounts/sub/test", "admin", "")
		var result probeResult
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.StatusCode != status || result.OK != (status == 200) {
			t.Fatalf("probe for HTTP %d returned %d %s", status, w.Code, w.Body.String())
		}
	}
}

func TestOAuthWindowDenials(t *testing.T) {
	for _, tc := range []struct {
		kind     string
		duration time.Duration
	}{
		{"rolling_5h", 5 * time.Hour}, {"rolling_7d", 7 * 24 * time.Hour}, {"rolling_30d", 30 * 24 * time.Hour}, {"root_budget", 0},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			s, token := testServer(t)
			add(t, s, "private-sub", contract.EngineCodex, contract.AuthOAuthSubscription, 1)
			q := contract.UserQuota{RequestsPerMinute: -1}
			limit := contract.Int64Ptr(100)
			code := contract.ErrCodeQuotaWindowExceeded
			switch tc.kind {
			case "rolling_5h":
				q.Rolling5hMicros = limit
			case "rolling_7d":
				q.Rolling7dMicros = limit
			case "rolling_30d":
				q.Rolling30dMicros = limit
			case "root_budget":
				q.RootBudgetMicros = limit
				code = contract.ErrCodeQuotaRootExceeded
			}
			if err := s.db.SyncUserQuota("u", q); err != nil {
				t.Fatal(err)
			}
			calls := 0
			s.client.Transport = transport(func(*http.Request) (*http.Response, error) {
				calls++
				return response(200, `{"usage":{"input_tokens":2,"output_tokens":5}}`), nil
			})
			for _, status := range []int{200, 429} {
				if w := send(s, "POST", "/openai/v1/responses", token, `{"model":"gpt-6"}`); w.Code != status {
					t.Fatal(w.Code, w.Body)
				}
			}
			u, err := s.db.QueryUsage(contract.UsageFilter{})
			if calls != 1 || err != nil || len(u.Attempts) != 1 || u.BudgetChargeMicros != 12 || u.CostMicros != 0 || u.ReservedMicros != 0 {
				t.Fatal(calls, u, err)
			}
			w := send(s.Control("admin"), "GET", "/control/turns/root/denial", "admin", "")
			var d contract.TurnDenial
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &d) != nil || d.Code != code || d.Window != tc.kind || d.OccurredAt.IsZero() {
				t.Fatal(w.Code, w.Body)
			}
			if tc.duration > 0 && (!d.NextReleaseAt.Equal(u.Attempts[0].CreatedAt.Add(tc.duration)) || d.RetryAfterSeconds <= 0) {
				t.Fatal(d)
			}
		})
	}
}

func TestNoAPIFallback(t *testing.T) {
	s, token := testServer(t)
	add(t, s, "sub", contract.EngineCodex, contract.AuthOAuthSubscription, 1)
	add(t, s, "api", contract.EngineCodex, contract.AuthAPIKey, 2)
	q, _ := contract.PresetQuota(contract.PresetTrusted)
	q.AllowAPIFallback = false
	if err := s.db.SyncUserQuota("u", q); err != nil {
		t.Fatal(err)
	}
	calls := 0
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer access-sub" {
			t.Fatal("reached API key")
		}
		calls++
		return response(429, ""), nil
	})
	w := send(s, "POST", "/openai/v1/responses", token, `{"model":"gpt-6"}`)
	d, err := s.db.QueryTurnDenial("root")
	if w.Code != 503 || calls != 1 || err != nil || d == nil || d.Code != contract.ErrCodeCapacityUnavailable {
		t.Fatal(w.Code, calls, d, err)
	}
	u, err := s.db.QueryUsage(contract.UsageFilter{})
	if err != nil || len(u.Attempts) != 1 || u.BudgetChargeMicros != 0 || u.ReservedMicros != 0 {
		t.Fatal(u, err)
	}
}

func TestSharedProtectionAndLeaseModel(t *testing.T) {
	s, _ := testServer(t)
	add(t, s, "private", contract.EngineCodex, contract.AuthOAuthSubscription, 1)
	issue := func(user, role string) string {
		t.Helper()
		l, err := s.ledger.IssueLease(contract.LeaseRequest{UserID: user, UserRole: role, TurnID: user, RootTurnID: user, ThreadID: "th", SandboxID: "s", Engine: contract.EngineCodex, Model: "gpt-6", Scopes: []contract.LeaseScope{contract.ScopeGatewayProxy}, TTLSeconds: 60})
		if err != nil {
			t.Fatal(err)
		}
		return l.Token
	}
	a, err := s.db.Account("private")
	if err != nil || a.Metadata.AccessScope != contract.AccessShared {
		t.Fatal(a, err)
	}
	a.Metadata.AccessScope = contract.AccessOwnerOnly
	if err = s.db.PutAccount(a, nil); err != nil {
		t.Fatal(err)
	}
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		return response(200, `{"usage":{"input_tokens":2,"output_tokens":5}}`), nil
	})
	request := func(token string, want int) {
		t.Helper()
		if w := send(s, "POST", "/openai/v1/responses", token, `{"model":"gpt-6"}`); w.Code != want {
			t.Fatal(w.Code, w.Body)
		}
	}
	member, admin := issue("first", "member"), issue("owner", "admin")
	request(member, 503)
	request(admin, 200)
	a.Metadata.AccessScope = contract.AccessShared
	a.Metadata.Shared5hMicros = contract.Int64Ptr(100)
	if err = s.db.PutAccount(a, nil); err != nil {
		t.Fatal(err)
	}
	request(member, 200)
	request(issue("second", "member"), 503)
	request(admin, 200)
	if w := send(s, "POST", "/openai/v1/responses", member, `{"model":"gpt-5.4"}`); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if d, err := s.db.QueryTurnDenial("first"); err != nil || d == nil || d.Code != contract.ErrCodeModelNotAllowed {
		t.Fatal(d, err)
	}
	if d, err := s.db.QueryTurnDenial("second"); err != nil || d == nil || d.Code != contract.ErrCodeCapacityUnavailable || d.NextReleaseAt.IsZero() {
		t.Fatal(d, err)
	}
}

func TestDisabledAndAllowedModels(t *testing.T) {
	s, token := testServer(t)
	add(t, s, "private", contract.EngineCodex, contract.AuthOAuthSubscription, 1)
	s.client.Transport = transport(func(*http.Request) (*http.Response, error) {
		t.Fatal("blocked request reached upstream")
		return nil, nil
	})
	q := contract.UserQuota{RequestsPerMinute: -1, Status: contract.UserDisabled, AllowedModels: []string{"codex:gpt-6"}}
	for _, code := range []string{contract.ErrCodeUserDisabled, contract.ErrCodeModelNotAllowed} {
		if err := s.db.SyncUserQuota("u", q); err != nil {
			t.Fatal(err)
		}
		w := send(s, "POST", "/openai/v1/responses", token, `{"model":"gpt-5.4"}`)
		d, err := s.db.QueryTurnDenial("root")
		if w.Code != 403 || err != nil || d == nil || d.Code != code {
			t.Fatal(w.Code, d, err)
		}
		q.Status = contract.UserActive
	}
}

func TestParallelDenialPreservesLiveLease(t *testing.T) {
	s, lease := testServer(t)
	q, _ := contract.PresetQuota(contract.PresetTrusted)
	q.MaxParallelRequests = contract.IntPtr(1)
	if err := s.db.SyncUserQuota("u", q); err != nil {
		t.Fatal(err)
	}
	add(t, s, "private", contract.EngineCodex, contract.AuthOAuthSubscription, 1)
	a, err := s.db.Account("private")
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.ledger.VerifyLease(lease, contract.ScopeGatewayProxy)
	if err != nil {
		t.Fatal(err)
	}
	hold, err := s.db.Reserve(store.Request{ID: "inflight", IdempotencyKey: "inflight", Claims: c}, a)
	if err != nil {
		t.Fatal(err)
	}
	if w := send(s, "POST", "/openai/v1/responses", lease, `{"model":"gpt-6"}`); w.Code != 429 {
		t.Fatal(w.Code)
	}
	if d, err := s.db.QueryTurnDenial("root"); err != nil || d == nil || d.Code != contract.ErrCodeConcurrencyExceeded {
		t.Fatal(d, err)
	}
	if _, err = s.ledger.VerifyLease(lease, contract.ScopeGatewayProxy); err != nil {
		t.Fatal(err)
	}
	if err = s.db.Settle(hold.ID, store.Result{Status: "canceled"}); err != nil {
		t.Fatal(err)
	}
}

func TestPreSendReleaseAndDuplicateModel(t *testing.T) {
	s, lease := testServer(t)
	add(t, s, "private", contract.EngineCodex, contract.AuthOAuthSubscription, 1)
	calls := 0
	s.client.Transport = transport(func(*http.Request) (*http.Response, error) { calls++; return nil, netguard.ErrDestination })
	if w := send(s, "POST", "/openai/v1/responses", lease, `{"model":"gpt-6","Model":"gpt-5.4-mini"}`); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := send(s, "POST", "/openai/v1/responses", lease, `{"model":"gpt-6"}`); w.Code != 502 {
		t.Fatal(w.Code)
	}
	u, err := s.db.QueryUsage(contract.UsageFilter{})
	if err != nil || calls != 1 || len(u.Attempts) != 1 || u.ReservedMicros != 0 || u.BudgetChargeMicros != 0 {
		t.Fatal(calls, u, err)
	}
}
