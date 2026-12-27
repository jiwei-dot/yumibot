package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/netguard"
)

func TestProviderPKCEAndRefresh(t *testing.T) {
	for _, kind := range []contract.EngineKind{contract.EngineClaude, contract.EngineCodex, contract.EngineGemini, contract.EngineGrok} {
		t.Run(string(kind), func(t *testing.T) {
			cfg := defaults[kind]
			db := flowDB(t)
			secret := ""
			if kind == contract.EngineGemini {
				secret = "fake-desktop-secret"
			}
			prefix := "GATEWAY_" + strings.ToUpper(string(kind)) + "_"
			t.Setenv(prefix+"CLIENT_SECRET", secret)
			t.Setenv(prefix+"CLIENT_ID", "fixture-client")
			var auth url.Values
			calls := 0
			policy := flowPolicy{netguard.New("auth.openai.com", "platform.claude.com", "claude.ai", "auth.x.ai", "accounts.google.com", "oauth2.googleapis.com"), func(r *http.Request) (int, string) {
				calls++
				if r.URL.String() != cfg.token || r.Method != "POST" {
					t.Fatal("wrong token endpoint")
				}
				form := url.Values{}
				if kind == contract.EngineClaude {
					var fields map[string]string
					if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&fields) != nil {
						t.Fatal("expected JSON grant")
					}
					for k, v := range fields {
						form.Set(k, v)
					}
				} else {
					if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.ParseForm() != nil {
						t.Fatal("expected form grant")
					}
					form = r.PostForm
				}
				if form.Get("client_id") != "fixture-client" || form.Get("client_secret") != secret || form.Has("client_secret") != (secret != "") {
					t.Fatal("incorrect client binding")
				}
				if calls == 2 {
					if form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != "fake-refresh" || form.Has("code") {
						t.Fatal("incorrect refresh grant")
					}
					return 200, `{"access_token":"fake-renewed","expires_in":3600}`
				}
				digest := sha256.Sum256([]byte(form.Get("code_verifier")))
				if auth.Get("code_challenge") != base64.RawURLEncoding.EncodeToString(digest[:]) || form.Get("code") != "fake-code" ||
					form.Get("redirect_uri") != cfg.redirect || form.Get("grant_type") != "authorization_code" {
					t.Fatal("incorrect authorization grant")
				}
				if (kind == contract.EngineClaude) != (form.Get("state") == auth.Get("state")) {
					t.Fatal("wrong state in grant")
				}
				claims := base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_account_id":"fake-account"}}`))
				return 200, `{"access_token":"fake-access","id_token":"e30.` + claims + `.test","refresh_token":"fake-refresh","expires_in":3600}`
			}}
			m := NewFlowManager(db, policy)
			start, err := m.Start(t.Context(), StartRequest{PoolID: "p", Engine: kind, Mode: "pkce"})
			if err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(start.AuthorizeURL)
			if err != nil || !strings.HasPrefix(start.AuthorizeURL, cfg.authorize+"?") {
				t.Fatal("invalid authorization endpoint")
			}
			auth = u.Query()
			if auth.Has("client_secret") || auth.Get("client_id") != "fixture-client" || auth.Get("state") != start.State ||
				auth.Get("code_challenge_method") != "S256" || auth.Get("redirect_uri") != cfg.redirect || auth.Get("response_type") != "code" {
				t.Fatal("bad authorization parameters")
			}
			input := CompleteRequest{FlowID: start.FlowID}
			switch kind {
			case contract.EngineClaude:
				if auth.Get("code") != "true" {
					t.Fatal("missing Claude authorization flag")
				}
				input.Code = "  fake-code#" + start.State + "\r\n"
				bad := input
				bad.State = "different"
				if _, err := m.Complete(t.Context(), bad); Diagnostic(err).Code != "callback_mismatch" || calls != 0 {
					t.Fatal("accepted conflicting Claude state")
				}
			case contract.EngineCodex:
				if auth.Get("codex_cli_simplified_flow") != "true" || auth.Get("id_token_add_organizations") != "true" {
					t.Fatal("missing Codex options")
				}
				input.CallbackURL = " http://127.0.0.1:1455/auth/callback?code=fake-code&state=" + start.State + "#\n"
			case contract.EngineGemini:
				if auth.Get("access_type") != "offline" {
					t.Fatal("missing offline access")
				}
				input.CallbackURL = "\nhttp://localhost:8085/oauth2callback?code=fake-code&state=" + start.State + "  "
			case contract.EngineGrok:
				if auth.Get("nonce") == "" || !strings.Contains(auth.Get("scope"), "grok-cli:access api:access") {
					t.Fatal("missing Grok options")
				}
				input.Code, input.State = " fake-code\n", start.State
			}
			done, err := m.Complete(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			a, err := db.Account(done.AccountID)
			if err != nil {
				t.Fatal(err)
			}
			// Simulate a restart and a rejected access token.
			t.Setenv(prefix+"CLIENT_SECRET", "")
			manager := New(db, map[contract.EngineKind]Refresher{kind: TokenEndpoint{Guard: policy}})
			if _, err := manager.Credential(t.Context(), a, "fake-access"); err != nil {
				t.Fatal(err)
			}
			c, encrypted, err := db.Credential(a)
			if err != nil || calls != 2 || c.AccessToken != "fake-renewed" || c.RefreshToken != "fake-refresh" || c.ClientSecret != secret ||
				(kind == contract.EngineCodex) != (c.ChatGPTAccountID == "fake-account") || strings.Contains(string(encrypted), "fake-") {
				t.Fatal("incorrect encrypted credential after rotation")
			}
		})
	}
}

func TestSecretBoundToConfiguredClient(t *testing.T) {
	t.Setenv("GATEWAY_GEMINI_CLIENT_SECRET", "fake-private")
	t.Setenv("GATEWAY_GEMINI_CLIENT_ID", "default")
	for _, tc := range []StartRequest{
		{TokenURL: "https://up.example/token"}, {ClientID: "override"},
	} {
		tc.Engine = contract.EngineGemini
		if err := tc.configure(); err != nil || tc.ClientSecret != "" {
			t.Fatal("secret escaped its configured issuer or client")
		}
	}
}

func TestGrokDefaultDeviceGrant(t *testing.T) {
	calls := 0
	p := flowPolicy{netguard.New("auth.x.ai"), func(r *http.Request) (int, string) {
		calls++
		if r.ParseForm() != nil || r.Form.Get("client_id") == "" {
			t.Fatal("missing client")
		}
		if calls == 1 {
			if r.URL.String() != "https://auth.x.ai/oauth2/device/code" || !strings.Contains(r.Form.Get("scope"), "offline_access") {
				t.Fatal("invalid device grant request")
			}
			return 200, `{"device_code":"fake-device","verification_uri":"https://auth.x.ai/activate","user_code":"FAKE","expires_in":120,"interval":3}`
		}
		if r.URL.String() != "https://auth.x.ai/oauth2/token" || r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:device_code" || r.Form.Get("device_code") != "fake-device" {
			t.Fatal("invalid device poll")
		}
		return 200, `{"access_token":"fake-access","expires_in":3600}`
	}}
	m := NewFlowManager(flowDB(t), p)
	start, err := m.Start(t.Context(), StartRequest{PoolID: "p", Engine: contract.EngineGrok})
	if err != nil || start.Mode != "device" || start.CallbackKind != "" || time.Until(start.ExpiresAt) > 120*time.Second {
		t.Fatal("device start")
	}
	if _, err := m.Complete(t.Context(), CompleteRequest{FlowID: start.FlowID}); err != nil || calls != 2 {
		t.Fatal("device exchange")
	}
}

func TestNestedProviderErrorDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name     string
		engine   contract.EngineKind
		host     string
		status   int
		body     string
		wantCode string
	}{
		{
			name:     "openai nested token_expired",
			engine:   contract.EngineCodex,
			host:     "chatgpt.com,auth.openai.com",
			status:   401,
			body:     `{"error":{"message":"Could not validate your token.","type":"invalid_request_error","code":"token_expired"}}`,
			wantCode: "invalid_grant",
		},
		{
			name:     "anthropic nested rate_limit_error",
			engine:   contract.EngineClaude,
			host:     "api.anthropic.com,claude.ai,platform.claude.com",
			status:   429,
			body:     `{"error":{"type":"rate_limit_error","message":"Rate limited. Please try again later."}}`,
			wantCode: "rate_limited",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := flowPolicy{netguard.New(strings.Split(tc.host, ",")...), func(r *http.Request) (int, string) {
				return tc.status, tc.body
			}}
			m := NewFlowManager(flowDB(t), p)
			start, err := m.Start(t.Context(), StartRequest{PoolID: "p", Engine: tc.engine, Mode: "pkce"})
			if err != nil {
				t.Fatal(err)
			}
			_, err = m.Complete(t.Context(), CompleteRequest{FlowID: start.FlowID, Code: "fake-code", State: start.State})
			if got := Diagnostic(err).Code; got != tc.wantCode {
				t.Fatalf("got diagnostic %q, want %q", got, tc.wantCode)
			}
		})
	}
}

func TestCodexDeviceLogin(t *testing.T) {
	for _, interval := range []string{`"5"`, "5"} {
		t.Run(interval, func(t *testing.T) {
			db := flowDB(t)
			calls := 0
			const client = "app_EMoamEEZ73f0CkXaXp7hrann"
			p := flowPolicy{netguard.New("auth.openai.com"), func(r *http.Request) (int, string) {
				calls++
				if r.Method != "POST" || r.URL.Host != "auth.openai.com" {
					t.Fatal("unexpected device endpoint")
				}
				if calls == 5 {
					if r.URL.Path != "/oauth/token" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.ParseForm() != nil ||
						len(r.PostForm) != 5 || r.PostForm.Get("client_id") != client || r.PostForm.Get("grant_type") != "authorization_code" ||
						r.PostForm.Get("code") != "fixture-code" || r.PostForm.Get("code_verifier") != "fixture-verifier" ||
						r.PostForm.Get("redirect_uri") != "https://auth.openai.com/deviceauth/callback" {
						t.Fatal("incorrect PKCE exchange")
					}
					claims := base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_account_id":"fixture-account"}}`))
					return 200, `{"access_token":"e30.` + claims + `.test","refresh_token":"fixture-refresh","expires_in":3600}`
				}
				var fields map[string]string
				if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&fields) != nil {
					t.Fatal("expected JSON device request")
				}
				if calls == 1 {
					if r.URL.Path != "/api/accounts/deviceauth/usercode" || len(fields) != 1 || fields["client_id"] != client {
						t.Fatal("unexpected device start")
					}
					return 200, `{"device_auth_id":"private-id","user_code":"FAKE","interval":` + interval + `}`
				}
				if r.URL.Path != "/api/accounts/deviceauth/token" || len(fields) != 2 || fields["device_auth_id"] != "private-id" || fields["user_code"] != "FAKE" {
					t.Fatal("incorrect device poll")
				}
				switch calls {
				case 2:
					return 403, ""
				case 3:
					return 404, "pending"
				default:
					return 200, `{"authorization_code":"fixture-code","code_verifier":"fixture-verifier"}`
				}
			}}
			m := NewFlowManager(db, p)
			start, err := m.Start(t.Context(), StartRequest{Engine: contract.EngineCodex, PoolID: "p"})
			data, _ := json.Marshal(start)
			if err != nil || start.FlowID == "" || start.Mode != "device" || start.VerificationURI != "https://auth.openai.com/codex/device" ||
				start.UserCode != "FAKE" || start.Interval != 5 || !start.ExpiresAt.After(time.Now()) || strings.Contains(string(data), "private-id") || strings.Contains(string(data), "callback_kind") {
				t.Fatal("wrong device instructions")
			}
			req := CompleteRequest{FlowID: start.FlowID}
			for _, want := range []int{2, 3} {
				for range 2 {
					out, err := m.Complete(t.Context(), req)
					if err != ErrPending || out.Status != "pending" || out.Interval != 5 || calls != want {
						t.Fatal("pending poll was not throttled")
					}
				}
				m.flows[req.FlowID].nextPoll = time.Time{}
			}
			done, err := m.Complete(t.Context(), req)
			if err != nil || calls != 5 || done.Engine != contract.EngineCodex {
				t.Fatal("device completion failed")
			}
			a, err := db.Account(done.AccountID)
			if err != nil || a.Auth != contract.AuthOAuthSubscription {
				t.Fatal("missing subscription")
			}
			c, sealed, err := db.Credential(a)
			if err != nil || c.ChatGPTAccountID != "fixture-account" || c.ClientID != client || c.RefreshToken != "fixture-refresh" || strings.Contains(string(sealed), "fixture-") {
				t.Fatal("missing or unsealed Codex credential")
			}
			if _, err := m.Complete(t.Context(), req); Diagnostic(err).Code != "flow_not_found" || calls != 5 {
				t.Fatal("device approval replayed")
			}
		})
	}
}

func TestClaudeHostedCallbacks(t *testing.T) {
	const hosted = "https://platform.claude.com/oauth/code/callback"
	const legacy = "https://console.anthropic.com/oauth/code/callback"
	p := flowPolicy{netguard.New("platform.claude.com", "claude.ai"), func(r *http.Request) (int, string) {
		var grant map[string]string
		if json.NewDecoder(r.Body).Decode(&grant) != nil || grant["code"] != "fixture" || grant["state"] == "" {
			t.Fatal("invalid Claude grant")
		}
		return 200, `{"access_token":"fake","expires_in":3600}`
	}}
	m := NewFlowManager(flowDB(t), p)
	for _, format := range []string{"combined", "combined-explicit", "raw", "url", "url-in-code"} {
		req := StartRequest{PoolID: "p", Engine: contract.EngineClaude}
		redirect := hosted
		if format == "url" {
			req.RedirectURI, redirect = legacy, legacy
		}
		start, err := m.Start(t.Context(), req)
		u, parseErr := url.Parse(start.AuthorizeURL)
		if err != nil || parseErr != nil || start.CallbackKind != "code" || start.Mode != "pkce" || u.Query().Get("redirect_uri") != redirect {
			t.Fatal("missing hosted callback")
		}
		input := CompleteRequest{FlowID: start.FlowID, Code: "fixture"}
		if _, err := m.Complete(t.Context(), input); Diagnostic(err).Code != "callback_invalid" {
			t.Fatal("accepted code without state")
		}
		switch format {
		case "combined", "combined-explicit":
			input.Code += "#" + start.State
			if format == "combined-explicit" {
				input.State = start.State
			}
		case "raw":
			input.State = start.State
		case "url-in-code":
			input.Code = redirect + "?code=fixture&state=" + start.State
		case "url":
			input.Code = ""
			input.CallbackURL = redirect + "?code=fixture&state=" + start.State
		}
		if _, err := m.Complete(t.Context(), input); err != nil {
			t.Fatal("hosted callback rejected", format)
		}
	}
}

func TestGeminiRequiresConfiguredClient(t *testing.T) {
	t.Setenv("GATEWAY_GEMINI_CLIENT_ID", "")
	t.Setenv("GATEWAY_GEMINI_CLIENT_SECRET", "")
	m := NewFlowManager(flowDB(t), netguard.New())
	req := StartRequest{Engine: contract.EngineGemini, PoolID: "p"}
	if _, err := m.Start(t.Context(), req); Diagnostic(err).Code != "invalid_client" {
		t.Fatal("unexpected Gemini client default")
	}
	req.ClientID = "fixture"
	if _, err := m.Start(t.Context(), req); Diagnostic(err).Code != "missing_client_secret" {
		t.Fatal("started secretless Gemini login")
	}
	req.ClientSecret = "fixture-secret"
	if out, err := m.Start(t.Context(), req); err != nil || out.CallbackKind != "url" || strings.Contains(out.AuthorizeURL, req.ClientSecret) {
		t.Fatal("custom Gemini login failed")
	}
}
