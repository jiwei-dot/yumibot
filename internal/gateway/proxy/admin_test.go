package proxy

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/acp"
	"github.com/jiwei-dot/yumibot/internal/gateway/netguard"
	"github.com/jiwei-dot/yumibot/internal/gateway/oauth"
	"github.com/jiwei-dot/yumibot/internal/gateway/store"
)

func TestDefaultAndNetworkControl(t *testing.T) {
	s, token := testServer(t)
	h := s.Control("admin")
	for _, path := range []string{"quotas/default", "network", "oauth/start", "oauth/complete", "accounts/a/test"} {
		if send(h, "POST", "/control/"+path, token, "{}").Code != 401 {
			t.Fatal("lease allowed on C1", path)
		}
	}
	quota := `{"daily_api_micros":100,"root_turn_api_micros":50,"requests_per_minute":1}`
	if send(h, "PUT", "/control/quotas/default", "admin", quota).Code != 204 ||
		strings.TrimSpace(send(h, "GET", "/control/quotas/default", "admin", "").Body.String()) != quota {
		t.Fatal("default quota update")
	}
	if send(h, "PUT", "/control/quotas/_default", "admin", "{}").Code != 400 {
		t.Fatal("reserved key accepted")
	}
	put := func(body string) int { return send(h, "PUT", "/control/network", "admin", body).Code }
	if put(`{"outbound_proxy":"http://user:private-value@127.0.0.1:8080","allowed_hosts":["Custom.example"]}`) != 204 {
		t.Fatal("network update")
	}
	for _, v := range []string{`{"outbound_proxy":"file://host:80"}`, `{"allowed_hosts":["127.0.0.1"]}`, `{"allowed_hosts":["*.example"]}`} {
		if put(v) != 400 {
			t.Fatal("bad network setting accepted")
		}
	}
	w := send(h, "GET", "/control/network", "admin", "")
	if w.Code != 200 || strings.Contains(w.Body.String(), "private-value") || !strings.Contains(w.Body.String(), "api.anthropic.com") ||
		!strings.Contains(w.Body.String(), "custom.example") || s.guard.Validate("https://custom.example") != nil {
		t.Fatal("network update missing or password exposed")
	}
	if put(`{"outbound_proxy":"","allowed_hosts":[]}`) != 204 || s.guard.Validate("https://custom.example") == nil || s.guard.Validate("https://chatgpt.com") != nil {
		t.Fatal("removal did not take effect")
	}
	s.db.Close()
	if put(`{"allowed_hosts":["custom.example"]}`) != 400 || s.guard.Validate("https://custom.example") == nil {
		t.Fatal("failed write changed guard")
	}
}

func TestResetUserQuota(t *testing.T) {
	s, token := testServer(t)
	h := s.Control("admin")
	for _, id := range []string{"default", "_default"} {
		if send(h, "DELETE", "/control/quotas/"+id, "admin", "").Code != 400 {
			t.Fatalf("accepted reset of %s", id)
		}
	}
	const path = "/control/quotas/u"
	if send(h, "PUT", path, "admin", "{}").Code != 204 || send(h, "DELETE", path, token, "").Code != 401 {
		t.Fatal("unexpected quota control status")
	}
	reserve := func(id string) error {
		r := store.Request{ID: id, IdempotencyKey: id, Claims: contract.LeaseClaims{UserID: "u", TurnID: "turn", RootTurnID: "root"}}
		_, err := s.db.Reserve(r, store.Account{ID: "a", Auth: contract.AuthOAuthSubscription})
		return err
	}
	if err := reserve("blocked"); !errors.Is(err, store.ErrRate) {
		t.Fatal("zero override ignored", err)
	}
	for range 2 {
		if w := send(h, "DELETE", path, "admin", ""); w.Code != 204 || w.Body.Len() != 0 {
			t.Fatal("reset failed", w.Code)
		}
	}
	if err := reserve("allowed"); err != nil {
		t.Fatal("did not inherit default", err)
	}
	if send(h, "PUT", "/control/quotas/default", "admin", "{}").Code != 204 {
		t.Fatal("default quota update failed")
	}
	if err := reserve("blocked-again"); !errors.Is(err, store.ErrRate) {
		t.Fatal("did not inherit changed default", err)
	}
}

type loginPolicy struct {
	*netguard.Guard
	client *http.Client
}

func (p loginPolicy) Client() *http.Client { return p.client }

func TestOAuthControlAndProbe(t *testing.T) {
	s, _ := testServer(t)
	p := loginPolicy{netguard.New("up.example"), s.client}
	s.flows = oauth.NewFlowManager(s.db, p)
	s.oauth = oauth.New(s.db, map[contract.EngineKind]oauth.Refresher{contract.EngineCodex: oauth.TokenEndpoint{Guard: p}})
	h := s.Control("admin")
	post := func(path, body string, status int) string {
		t.Helper()
		w := send(h, "POST", "/control/"+path, "admin", body)
		if w.Code != status || strings.Contains(w.Body.String(), "private-") {
			t.Fatalf("unexpected response or secret on %s (%d)", path, w.Code)
		}
		return w.Body.String()
	}
	start := post("oauth/start", `{"pool_id":"p","engine_family":"codex","mode":"pkce","priority":10,"label":"A","base_url":"https://up.example/v1","authorize_url":"https://up.example/authorize","token_url":"https://up.example/token","client_id":"client","redirect_uri":"http://localhost:4321/callback","scopes":["email","profile"]}`, 200)
	var flow oauth.Started
	if err := json.Unmarshal([]byte(start), &flow); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(flow.AuthorizeURL)
	if err != nil || u.Query().Get("code_challenge_method") != "S256" || u.Query().Get("scope") != "email profile" ||
		flow.State == "" || flow.State != u.Query().Get("state") || flow.FlowID == "" || flow.Mode != "pkce" || flow.CallbackKind != "url" || time.Until(flow.ExpiresAt) > 10*time.Minute {
		t.Fatal("invalid flow")
	}
	calls := 0
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		calls++
		if _, ok := r.Context().Deadline(); !ok {
			t.Error("missing timeout")
		}
		if r.Method == "GET" {
			if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer private-renewed" {
				t.Error("unexpected probe")
			}
			return response(200, "private-renewed"), nil
		}
		if err := r.ParseForm(); err != nil || r.URL.String() != "https://up.example/token" || r.Form.Get("client_id") != "client" {
			t.Fatal("wrong issuer/client")
		}
		if r.Form.Get("grant_type") == "refresh_token" {
			if r.Form.Get("refresh_token") != "private-refresh" {
				t.Error("wrong renewal")
			}
			return response(200, `{"access_token":"private-renewed","expires_in":3600}`), nil
		}
		verifier := r.Form.Get("code_verifier")
		digest := sha256.Sum256([]byte(verifier))
		if len(verifier) < 43 || strings.Contains(start, verifier) || base64.RawURLEncoding.EncodeToString(digest[:]) != u.Query().Get("code_challenge") ||
			r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != "a+b" || r.Form.Get("redirect_uri") != u.Query().Get("redirect_uri") {
			t.Fatal("wrong PKCE grant")
		}
		return response(200, `{"access_token":"private-access","refresh_token":"private-refresh","expires_in":10}`), nil
	})
	for _, bad := range []string{`"code":"a"`, `"code":"a","state":"wrong"`, `"callback_url":"https://evil.example/?code=a&state=` + flow.State + `"`, `"callback_url":"http://localhost:4321/callback?code=a&state=` + flow.State + `&state=xyz"`} {
		post("oauth/complete", fmt.Sprintf(`{"flow_id":%q,%s}`, flow.FlowID, bad), 400)
	}
	if calls != 0 {
		t.Fatal("invalid callback reached provider")
	}
	body := fmt.Sprintf(`{"flow_id":%q,"callback_url":"http://localhost:4321/callback?code=a%%2Bb&state=%s"}`, flow.FlowID, flow.State)
	var done oauth.Completed
	if err := json.Unmarshal([]byte(post("oauth/complete", body, 200)), &done); err != nil || done.Status != store.Healthy || done.Engine != contract.EngineCodex {
		t.Fatal("completion", err)
	}
	post("oauth/complete", body, 400)
	a, err := s.db.Account(done.AccountID)
	if err != nil || a.Auth != contract.AuthOAuthSubscription || a.Metadata.Label != "A" || a.Priority != 10 {
		t.Fatal(a, err)
	}
	if strings.Contains(send(h, "GET", "/control/accounts", "admin", "").Body.String(), "private-") {
		t.Fatal("credentials exposed")
	}
	post("accounts/"+done.AccountID+"/test", "", 200)
	c, _, err := s.db.Credential(a)
	if err != nil || c.AccessToken != "private-renewed" || c.RefreshToken != "private-refresh" || c.TokenURL != "https://up.example/token" || calls != 3 {
		t.Fatal("refresh not persisted", err)
	}
}

func TestAccountProbeResults(t *testing.T) {
	s, _ := testServer(t)
	h := s.Control("admin")
	add(t, s, "key", contract.EngineClaude, contract.AuthAPIKey, 1)
	if send(h, "POST", "/control/accounts/missing/test", "admin", "").Code != 404 {
		t.Fatal("missing account")
	}
	if err := s.db.MarkUnhealthy("key"); err != nil {
		t.Fatal(err)
	}
	for _, status := range []int{200, 400, 404, 405, 401, 403, 429, 500, 0} {
		s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			if r.Method != "GET" || r.Header.Get("X-Api-Key") != "key-key" || r.URL.Path != "/v1/models" {
				t.Error("bad probe")
			}
			if status == 0 {
				return nil, errors.New("key-key")
			}
			return response(status, "key-key"), nil
		})
		w := send(h, "POST", "/control/accounts/key/test", "admin", "")
		var v probeResult
		want := status == 200 || status == 400 || status == 404 || status == 405
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.OK != want || v.StatusCode != status || v.LatencyMS < 0 || v.Message == "" || strings.Contains(w.Body.String(), "key-key") {
			t.Fatal("bad probe result", status)
		}
	}
}

func TestAntigravityControlAndProbe(t *testing.T) {
	s, _ := testServer(t)
	defer s.Close()
	h := s.Control("admin")
	bin := filepath.Join(t.TempDir(), "antigravity")
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
if test "$2" = "--gemini-dir"; then
  read -r init || exit 1
  echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'
  read -r session || exit 1
  echo '{"jsonrpc":"2.0","id":2,"result":{"models":{"currentModelId":"slot-live","availableModels":[{"modelId":"slot-live","name":"ACP Live"},{"modelId":"--flag"},{"modelId":"bad/name"}]},"configOptions":[{"category":"thought_level","type":"select","currentValue":"high","options":[{"value":"low"},{"value":"high"},{"value":"--flag"}]}]}}'
  exit 0
fi
printf 'https://accounts.google.com/authorize\n'
read -r value || exit 1
: > "$4/initialized"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GATEWAY_ANTIGRAVITY_BIN", bin)
	s.SetACPWorker(&acp.Runner{Command: func(dir string) *exec.Cmd {
		return exec.Command(os.Getenv("GATEWAY_ANTIGRAVITY_BIN"), "acp", "--gemini-dir", dir)
	}})
	if got := getModels(t, h, "antigravity"); len(got) != 0 {
		t.Fatal(got)
	}
	w := send(h, "POST", "/control/oauth/start", "admin", `{"pool_id":"p","engine_family":"antigravity"}`)
	var start oauth.Started
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &start) != nil || start.CallbackKind != "code" || start.Mode != "code" {
		t.Fatal("missing CLI prompt")
	}
	w = send(h, "POST", "/control/oauth/complete", "admin", fmt.Sprintf(`{"flow_id":%q,"code":"private-fake"}`, start.FlowID))
	var done oauth.Completed
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &done) != nil || done.AccountID == "" || strings.Contains(w.Body.String(), "private-") {
		t.Fatal("CLI completion failed")
	}
	probe := func(ready bool) {
		t.Helper()
		w := send(h, "POST", "/control/accounts/"+done.AccountID+"/test", "admin", "")
		var result probeResult
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.OK != ready || (result.Message == "Antigravity slot ready") != ready {
			t.Fatal("unexpected local probe result")
		}
	}
	probe(true)
	if got := getModels(t, h, "antigravity"); len(got) != 1 || got[0].ID != "slot-live" || got[0].DefaultEffort != "high" || len(got[0].Efforts) != 2 {
		t.Fatal("OAuth completion did not invalidate discovery", got)
	}
	add(t, s, "key", contract.EngineAntigravity, contract.AuthAPIKey, 1)
	s.client.Transport = transport(func(*http.Request) (*http.Response, error) {
		return response(200, `{"models":[{"name":"models/slot-live","supportedGenerationMethods":["generateContent"]},{"name":"models/key-live","supportedGenerationMethods":["generateContent"]}]}`), nil
	})
	if got := getModels(t, h, "antigravity?refresh=1"); len(got) != 2 || got[0].Name != "ACP Live" || got[1].ID != "key-live" {
		t.Fatal(got)
	}
	t.Setenv("GATEWAY_ANTIGRAVITY_BIN", bin+".missing")
	if got := getModels(t, h, "antigravity?refresh=1"); len(got) != 2 || got[0].DefaultEffort != "" || got[1].ID != "key-live" {
		t.Fatal(got)
	}
	t.Setenv("GATEWAY_ANTIGRAVITY_BIN", bin)
	s.client.Transport = transport(func(*http.Request) (*http.Response, error) { return response(503, ""), nil })
	if got := getModels(t, h, "antigravity?refresh=1"); len(got) != 1 || got[0].Name != "ACP Live" {
		t.Fatal(got)
	}
	dir := filepath.Join(s.db.Dir(), "antigravity", done.AccountID)
	if err := os.Remove(filepath.Join(dir, "initialized")); err != nil {
		t.Fatal(err)
	}
	probe(false)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	probe(false)
}

func TestQuotaControlAndAnalytics(t *testing.T) {
	s, token := testServer(t)
	h := s.Control("admin")
	get := func(path string, status int, dst any) {
		t.Helper()
		w := send(h, "GET", "/control/"+path, "admin", "")
		if w.Code != status || dst != nil && json.Unmarshal(w.Body.Bytes(), dst) != nil {
			t.Fatal(path, w.Code, w.Body)
		}
		if strings.HasPrefix(path, "quotas/") || strings.HasPrefix(path, "usage/turns/") {
			for _, secret := range []string{"private", "provider-id", "account_id", "pool_id", "provider_request_id", "other-user"} {
				if strings.Contains(w.Body.String(), secret) {
					t.Fatal("unsafe response", path, w.Body)
				}
			}
		}
	}
	get("turns/root/denial", 204, nil)
	get("usage/turns/root", 400, nil)
	get("usage?limit=bad", 400, nil)
	get("usage?cursor=bad", 400, nil)
	q, _ := contract.PresetQuota(contract.PresetTrusted)
	if err := s.db.SyncUserQuota("u", q); err != nil {
		t.Fatal(err)
	}
	add(t, s, "private", contract.EngineCodex, contract.AuthOAuthSubscription, 1)
	s.client.Transport = transport(func(*http.Request) (*http.Response, error) {
		r := response(200, `{"usage":{"input_tokens":10,"output_tokens":4,"input_tokens_details":{"cached_tokens":4},"output_tokens_details":{"reasoning_tokens":2}}}`)
		r.Header.Set("X-Request-Id", "provider-id")
		return r, nil
	})
	for _, model := range []string{"gpt-6", "gpt-6", "gpt-5.4"} {
		w := send(s, "POST", "/openai/v1/responses", token, fmt.Sprintf(`{"model":%q}`, model))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
	}
	_, err := s.db.Reserve(store.Request{ID: "other", IdempotencyKey: "k", Claims: contract.LeaseClaims{UserID: "other-user", RootTurnID: "root", TurnID: "other", Model: "grok-4"}}, store.Account{ID: "other-account", Engine: contract.EngineGrok, Auth: contract.AuthOAuthSubscription})
	if err != nil {
		t.Fatal(err)
	}
	var snapshot contract.QuotaSnapshot
	get("quotas/u/snapshot", 200, &snapshot)
	if snapshot.Today.InputTokens != 30 || snapshot.Today.ReasoningTokens != 6 || snapshot.Today.CachedInputTokens != 12 || snapshot.Today.BudgetChargeMicros != 45 || snapshot.ActiveRoots.Used != 1 || snapshot.Requests.Used != 3 || len(snapshot.Windows) != 5 || snapshot.Windows[0].UsedMicros != 45 || snapshot.Windows[0].RemainingMicros != *q.Rolling5hMicros-45 {
		t.Fatal(snapshot)
	}
	var turn contract.TurnUsageSummary
	get("usage/turns/root?user_id=u", 200, &turn)
	if turn.Attempts != 3 || turn.InputTokens != 30 || turn.ReservedMicros != 0 || turn.BudgetChargeMicros != 45 || turn.UpdatedAt.IsZero() {
		t.Fatal(turn)
	}
	var empty contract.TurnUsageSummary
	get("usage/turns/root?user_id=unknown", 200, &empty)
	if empty.Attempts != 0 || empty.BudgetChargeMicros != 0 {
		t.Fatal(empty)
	}
	var first, second contract.UsageSummary
	const path = "usage?engine=codex&model=gpt-6&limit=1"
	get(path, 200, &first)
	if first.NextCursor == "" || len(first.Attempts) != 1 || len(first.ByUser) != 1 || len(first.ByModel) != 1 || len(first.ByEngine) != 1 || first.ByEngine[0].Attempts != 2 || first.ByUser[0].InputTokens != 20 || first.ByModel[0].EquivalentCostMicros != 30 || first.BudgetChargeMicros != 30 || first.ReservedMicros != 0 {
		t.Fatal(first)
	}
	get(path+"&cursor="+first.NextCursor, 200, &second)
	if second.NextCursor != "" || len(second.Attempts) != 1 || first.Attempts[0].ID == second.Attempts[0].ID || second.InputTokens != 20 || first.Attempts[0].CreatedAt.Before(second.Attempts[0].CreatedAt) {
		t.Fatal(first.Attempts[0].CreatedAt, second.Attempts[0].CreatedAt, second)
	}
	if w := send(h, "POST", "/control/users/u/revoke", "admin", ""); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if w := send(s, "POST", "/openai/v1/responses", token, "{}"); w.Code != 401 {
		t.Fatal(w.Code)
	}
}
