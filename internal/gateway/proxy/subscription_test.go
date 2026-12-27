package proxy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/netguard"
	"github.com/jiwei/agent-sandbox/internal/gateway/oauth"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
)

func TestOAuthErrorsRedactedAndRetryable(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	s, _ := testServer(t)
	s.flows = oauth.NewFlowManager(s.db, loginPolicy{netguard.New("accounts.google.com", "oauth2.googleapis.com"), s.client})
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
	post("start", `{"pool_id":"p","engine_family":"gemini","token_url":"https://blocked.example/sensitive-path"}`, "upstream_blocked")
	start := func() oauth.Started {
		var v oauth.Started
		if json.Unmarshal([]byte(post("start", `{"pool_id":"p","engine_family":"gemini","client_id":"fixture","client_secret":"sensitive-secret"}`, "")), &v) != nil {
			t.Fatal("invalid start")
		}
		return v
	}
	flow := start()
	callback := func(prefix, params string) string {
		return fmt.Sprintf(`{"flow_id":%q,"callback_url":%q}`, flow.FlowID, prefix+"?state="+flow.State+"&"+params)
	}
	const redirect = "http://localhost:8085/oauth2callback"
	const params = "code=sensitive-code"
	for _, bad := range []string{"http://localhost:8086/oauth2callback", "http://127.0.0.1:8085/other", "https://localhost:8085/oauth2callback", "http://localhost.example:8085/oauth2callback"} {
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
	post("start", `{"pool_id":"p","engine_family":"gemini","mode":"device","client_id":"fixture","client_secret":"sensitive-secret"}`, "provider_rejected")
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

func TestGeminiSubscriptionWireFormat(t *testing.T) {
	t.Setenv("GATEWAY_GEMINI_PROJECT_ID", "configured")
	s, lease := testServer(t)
	a := store.Account{ID: "fixture", PoolID: "p", Engine: contract.EngineGemini, Auth: contract.AuthOAuthSubscription, BaseURL: oauth.CodeAssistURL}
	if err := s.db.PutAccount(a, &store.Credential{AccessToken: "fake-access"}); err != nil {
		t.Fatal(err)
	}
	const data = `{"candidates":[],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2}}`
	const envelope = `{"response":` + data + `,"traceId":"private-trace"}`
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.Host != "cloudcode-pa.googleapis.com" || r.Header.Get("Authorization") != "Bearer fake-access" || r.Header.Get("X-Goog-Api-Key") != "" {
			t.Fatal("incorrect Gemini headers")
		}
		b, _ := io.ReadAll(r.Body)
		switch r.URL.RequestURI() {
		case "/v1internal:loadCodeAssist":
			if !bytes.Contains(b, []byte(`"cloudaicompanionProject":"configured"`)) {
				t.Fatal("missing project hint")
			}
			return response(200, `{"cloudaicompanionProject":"resolved"}`), nil
		case "/v1internal:countTokens":
			if !bytes.Contains(b, []byte(`"model":"models/gemini-2.5-flash"`)) {
				t.Fatal("incorrect token count model")
			}
			return response(200, `{"totalTokens":3}`), nil
		case "/v1internal:streamGenerateContent?alt=sse", "/v1internal:generateContent":
			for _, part := range []string{`"project":"resolved"`, `"model":"gemini-2.5-flash"`, `"request":{"contents":[]}`} {
				if !bytes.Contains(b, []byte(part)) {
					t.Fatal("incorrect Code Assist request")
				}
			}
			if r.URL.RawQuery != "" {
				return response(200, "data: "+envelope+"\n\ndata: [DONE]\n\n"), nil
			}
			return response(200, envelope), nil
		}
		t.Fatal("unexpected Code Assist path")
		return nil, nil
	})
	if !strings.Contains(send(s.Control("admin"), "POST", "/control/accounts/fixture/test", "admin", "").Body.String(), `"ok":true`) {
		t.Fatal("Gemini probe")
	}
	for method, want := range map[string]string{"generateContent": data, "streamGenerateContent?alt=sse": "data: " + data + "\n\ndata: [DONE]\n\n", "countTokens": `{"totalTokens":3}`} {
		w := send(s, "POST", "/gemini/v1beta/models/gemini-2.5-flash:"+method, lease, `{"contents":[]}`)
		if w.Code != 200 || w.Body.String() != want {
			t.Fatal("incorrect Gemini response", method)
		}
	}
	usage, err := s.db.QueryUsage(contract.UsageFilter{UserID: "u"})
	if err != nil || usage.InputTokens != 6 || usage.OutputTokens != 4 {
		t.Fatal("Gemini metering")
	}
}

func TestPublicSubscriptionHeaders(t *testing.T) {
	t.Setenv("GATEWAY_GEMINI_PROJECT_ID", "fixture-project")
	for _, tc := range []struct {
		engine              contract.EngineKind
		base, path, project string
	}{
		{contract.EngineGrok, "https://api.x.ai", "/v1/responses", ""},
		{contract.EngineGemini, "https://generativelanguage.googleapis.com", "/v1beta/models/gemini:generateContent", "fixture-project"},
		{contract.EngineGemini, "https://up.example", "/v1beta/models/gemini:generateContent", ""},
	} {
		r := httptest.NewRequest("POST", "/unused", nil)
		r.Header.Set("X-Goog-User-Project", "untrusted")
		r.Header.Set("ChatGPT-Account-Id", "untrusted")
		req, err := upstream(t.Context(), inference{r: r, path: tc.path}, store.Account{Engine: tc.engine, BaseURL: tc.base, Auth: contract.AuthOAuthSubscription}, store.Credential{AccessToken: "fixture-access"})
		if err != nil || req.URL.String() != tc.base+tc.path || req.Header.Get("Authorization") != "Bearer fixture-access" ||
			req.Header.Get("X-Goog-User-Project") != tc.project || req.Header.Get("ChatGPT-Account-Id") != "" {
			t.Fatal("incorrect subscription request", tc.engine)
		}
	}
}

func TestGeminiProbeRequiresProject(t *testing.T) {
	s, _ := testServer(t)
	a := store.Account{ID: "fixture", PoolID: "p", Engine: contract.EngineGemini, Auth: contract.AuthOAuthSubscription, BaseURL: oauth.CodeAssistURL}
	if err := s.db.PutAccount(a, &store.Credential{AccessToken: "fake-access"}); err != nil {
		t.Fatal(err)
	}
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		return response(200, `{"ineligibleTiers":["sensitive-data"]}`), nil
	})
	w := send(s.Control("admin"), "POST", "/control/accounts/fixture/test", "admin", "")
	if !strings.Contains(w.Body.String(), `"ok":false`) || !strings.Contains(w.Body.String(), "Code Assist") || strings.Contains(w.Body.String(), "sensitive-data") {
		t.Fatal("missing or unsafe project diagnostic")
	}
}
