package oauth

import (
	"cmp"
	"os"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/netguard"
)

// Only provider login traffic gets these additional destinations. A custom
// issuer must be approved in the network settings before it can be used.
func LoginPolicy(g Policy) Policy {
	if guard, ok := g.(*netguard.Guard); ok {
		return guard.WithHosts("claude.ai", "platform.claude.com", "auth.openai.com", "auth.x.ai", "accounts.google.com", "oauth2.googleapis.com")
	}
	return g
}

type provider struct {
	base, authorize, token, device, client, redirect, scopes, mode string
}

const CodeAssistURL = "https://cloudcode-pa.googleapis.com"

var defaults = map[contract.EngineKind]provider{
	contract.EngineClaude: {
		base: "https://api.anthropic.com", authorize: "https://claude.ai/oauth/authorize",
		token: "https://platform.claude.com/v1/oauth/token", client: "9d1c250a-e61b-44d9-88ed-5944d1962f5e",
		redirect: "https://platform.claude.com/oauth/code/callback", scopes: "user:profile user:inference user:sessions:claude_code",
	},
	contract.EngineCodex: {
		mode: "device", device: "https://auth.openai.com/api/accounts/deviceauth/usercode",
		base: "https://chatgpt.com/backend-api/codex", authorize: "https://auth.openai.com/oauth/authorize",
		token: "https://auth.openai.com/oauth/token", client: "app_EMoamEEZ73f0CkXaXp7hrann",
		redirect: "http://localhost:1455/auth/callback", scopes: "openid profile email offline_access",
	},
	contract.EngineGrok: {
		mode: "device", base: "https://api.x.ai", authorize: "https://auth.x.ai/oauth2/authorize",
		token: "https://auth.x.ai/oauth2/token", device: "https://auth.x.ai/oauth2/device/code", client: "b1a00492-073a-47ea-816f-4c329264a828",
		redirect: "http://127.0.0.1:56121/callback", scopes: "openid profile email offline_access grok-cli:access api:access",
	},
	contract.EngineAntigravity: {mode: "code", base: CodeAssistURL},
	contract.EngineGemini: {
		base: CodeAssistURL, authorize: "https://accounts.google.com/o/oauth2/v2/auth",
		token: "https://oauth2.googleapis.com/token", device: "https://oauth2.googleapis.com/device/code",
		redirect: "http://127.0.0.1:8085/oauth2callback", scopes: "https://www.googleapis.com/auth/cloud-platform",
	},
}

func (r *StartRequest) configure() error {
	p, ok := defaults[r.Engine]
	if !ok {
		return ErrFlow
	}
	prefix := "GATEWAY_" + strings.ToUpper(string(r.Engine)) + "_"
	r.Mode = cmp.Or(r.Mode, p.mode, "pkce")
	r.BaseURL = cmp.Or(r.BaseURL, os.Getenv(prefix+"BASE_URL"), p.base)
	if r.Engine == contract.EngineAntigravity {
		if r.Mode != "code" {
			return ErrFlow
		}
		return nil
	}
	r.AuthorizeURL = cmp.Or(r.AuthorizeURL, os.Getenv(prefix+"AUTHORIZE_URL"), p.authorize)
	issuer := cmp.Or(os.Getenv(prefix+"TOKEN_URL"), p.token)
	r.TokenURL = cmp.Or(r.TokenURL, issuer)
	r.DeviceURL = cmp.Or(r.DeviceURL, os.Getenv(prefix+"DEVICE_URL"), p.device)
	client := cmp.Or(os.Getenv(prefix+"CLIENT_ID"), p.client)
	r.ClientID = cmp.Or(r.ClientID, client)
	// An operator-supplied endpoint must never receive another client's secret.
	if r.TokenURL == issuer && r.ClientID == client {
		r.ClientSecret = cmp.Or(r.ClientSecret, os.Getenv(prefix+"CLIENT_SECRET"))
	}
	r.RedirectURI = cmp.Or(r.RedirectURI, os.Getenv(prefix+"REDIRECT_URI"), p.redirect)
	if len(r.Scopes) == 0 {
		r.Scopes = strings.Fields(cmp.Or(os.Getenv(prefix+"SCOPES"), p.scopes))
	}
	return nil
}
