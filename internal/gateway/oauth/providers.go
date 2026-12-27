package oauth

import (
	"cmp"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/netguard"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
)

// Only provider login traffic gets these additional destinations. A custom
// issuer must be approved in the network settings before it can be used.
func LoginPolicy(g Policy) Policy {
	if guard, ok := g.(*netguard.Guard); ok {
		return guard.WithHosts("claude.ai", "platform.claude.com", "auth.openai.com", "auth.x.ai", "platform.deepseek.com")
	}
	return g
}

type provider struct {
	base, authorize, token, device, client, redirect, scopes, mode string
}

const CodeAssistURL = "https://cloudcode-pa.googleapis.com"
const GrokProxyURL = "https://cli-chat-proxy.grok.com"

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
		mode: "device", base: GrokProxyURL, authorize: "https://auth.x.ai/oauth2/authorize",
		token: "https://auth.x.ai/oauth2/token", device: "https://auth.x.ai/oauth2/device/code", client: "b1a00492-073a-47ea-816f-4c329264a828",
		redirect: "http://127.0.0.1:56121/callback", scopes: "openid profile email offline_access grok-cli:access api:access",
	},
	contract.EngineDSH: {
		base: store.DSHBaseURL, authorize: "https://platform.deepseek.com/dsh/authorize",
		token:    "https://platform.deepseek.com/auth-api/v0/dsh/auth_exchange",
		redirect: "http://127.0.0.1:53682/oauth/callback",
	},
	contract.EngineAntigravity: {mode: "code", base: CodeAssistURL},
}

func (r *StartRequest) configure() error {
	p, ok := defaults[r.Engine]
	if !ok {
		return ErrFlow
	}
	prefix := "GATEWAY_" + strings.ToUpper(string(r.Engine)) + "_"
	r.Mode = cmp.Or(r.Mode, p.mode, "pkce")
	if r.Engine == contract.EngineDSH {
		// Account grants have fixed endpoints and no OAuth client or refresh settings.
		// Loopback /oauth/callback with an explicit port may be supplied by the local host.
		redirect := cmp.Or(r.RedirectURI, p.redirect)
		if r.Mode != "pkce" || cmp.Or(r.BaseURL, p.base) != p.base || r.AuthorizeURL != "" || r.TokenURL != "" ||
			r.DeviceURL != "" || r.ClientID != "" || r.ClientSecret != "" || len(r.Scopes) != 0 || !validDSHRedirect(redirect) {
			return ErrFlow
		}
		r.BaseURL, r.AuthorizeURL, r.TokenURL, r.RedirectURI = p.base, p.authorize, p.token, redirect
		return nil
	}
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

func validDSHRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") || u.EscapedPath() != "/oauth/callback" {
		return false
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1":
	default:
		return false
	}
	port, err := strconv.Atoi(u.Port())
	return err == nil && port >= 1 && port <= 65535
}
