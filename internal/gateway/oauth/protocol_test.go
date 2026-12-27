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
			start, err := m.Start(t.Context(), StartRequest{PoolID: "p", Engine: kind})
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
	start, err := m.Start(t.Context(), StartRequest{PoolID: "p", Engine: contract.EngineGrok, Mode: "device"})
	if err != nil || time.Until(start.ExpiresAt) > 120*time.Second {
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
			start, err := m.Start(t.Context(), StartRequest{PoolID: "p", Engine: tc.engine})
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
