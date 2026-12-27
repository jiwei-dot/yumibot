package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/netguard"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
)

const dshAuthorize = "https://platform.deepseek.com/dsh/authorize?ticket=opaque"

func TestDSHLogin(t *testing.T) {
	g := netguard.New()
	if g.Validate(store.DSHBaseURL) != nil || g.Validate(defaults[contract.EngineDSH].authorize) == nil || LoginPolicy(g).Validate(defaults[contract.EngineDSH].token) != nil {
		t.Fatal("incorrect inference or login permissions")
	}
	db := flowDB(t)
	calls := 0
	var init map[string]string
	policy := flowPolicy{netguard.New("platform.deepseek.com"), func(r *http.Request) (int, string) {
		calls++
		_, bounded := r.Context().Deadline()
		if !bounded || r.Method != "POST" || r.URL.Scheme != "https" || r.URL.Host != "platform.deepseek.com" || r.URL.RawQuery != "" {
			t.Fatal("invalid login request")
		}
		for key, value := range map[string]string{
			"Content-Type": "application/json", "X-Client-Platform": "web", "X-Client-Version": "0.2.2-rc.5",
			"X-Client-Locale": "en_US", "X-Client-Timezone-Offset": "0", "X-Client-Bundle-Id": "",
		} {
			if len(r.Header.Values(key)) != 1 || r.Header.Get(key) != value {
				t.Fatal("incorrect login header", key)
			}
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 6 {
			t.Fatal("bad login body")
		}
		switch r.URL.Path {
		case "/auth-api/v0/dsh/auth_init":
			init = body
			redirect, err := url.Parse(body["redirect_uri"])
			if err != nil || redirect.Scheme != "http" || redirect.Hostname() != "127.0.0.1" || redirect.Port() == "" || redirect.Path != "/oauth/callback" ||
				body["code_challenge_method"] != "S256" || body["locale"] != "en_US" || body["login_source"] != "web" {
				t.Fatal("bad init")
			}
			return 200, fmt.Sprintf(`{"code":0,"data":{"biz_code":0,"biz_data":{"authorize_url":%q}}}`, dshAuthorize)
		case "/auth-api/v0/dsh/auth_exchange":
			verifier, err := base64.RawURLEncoding.DecodeString(body["code_verifier"])
			hash := sha256.Sum256([]byte(body["code_verifier"]))
			if err != nil || len(verifier) != 32 || init["code_challenge"] != base64.RawURLEncoding.EncodeToString(hash[:]) ||
				init["redirect_uri"] != body["redirect_uri"] || body["device_model"] != "linux-x64" || body["os_version"] != "linux" ||
				body["code"] != "fixture-code" || uuid.Validate(body["device_id"]) != nil {
				t.Fatal("bad exchange")
			}
			return 200, `{"code":0,"data":{"biz_code":0,"biz_data":{"token":"private-token"}}}`
		}
		t.Fatal("wrong path")
		return 0, ""
	}}
	m := NewFlowManager(db, policy)
	start, err := m.Start(t.Context(), StartRequest{Engine: contract.EngineDSH, PoolID: "p", Label: "Primary", Priority: 3})
	if err != nil || start.Mode != "pkce" || start.CallbackKind != "url" || start.AuthorizeURL != dshAuthorize ||
		start.State == "" || start.State != init["state"] || start.FlowID == "" {
		t.Fatal("bad PKCE flow", err)
	}
	redirect := init["redirect_uri"]
	callback := redirect + "?code=fixture-code&state=" + start.State
	for _, bad := range []string{
		strings.Replace(callback, "127.0.0.1", "localhost", 1), strings.Replace(callback, "/oauth/", "/other/", 1),
		strings.Replace(callback, redirect, "http://127.0.0.1:1/oauth/callback", 1), callback + "x", callback + "&code=again",
		callback + "&state=again", callback + "#extra", callback + "&redirect_uri=https://example.org", redirect + "?state=" + start.State,
	} {
		if _, err = m.Complete(t.Context(), CompleteRequest{FlowID: start.FlowID, CallbackURL: bad}); err == nil || calls != 1 {
			t.Fatal("accepted mismatched callback")
		}
	}
	if _, err = m.Complete(t.Context(), CompleteRequest{FlowID: start.FlowID, Code: "fixture-code", State: start.State}); err == nil || calls != 1 {
		t.Fatal("accepted bare code")
	}
	in := CompleteRequest{FlowID: start.FlowID, CallbackURL: callback}
	done, err := m.Complete(t.Context(), in)
	if err != nil || calls != 2 || done.Engine != contract.EngineDSH || done.Status != store.Healthy {
		t.Fatal(done, err)
	}
	a, err := db.Account(done.AccountID)
	if err != nil || a.BaseURL != "https://api.deepseek.com" || a.Auth != contract.AuthOAuthSubscription || a.Metadata.Label != "Primary" || a.Priority != 3 {
		t.Fatal(a, err)
	}
	c, sealed, err := db.Credential(a)
	if err != nil || c != (store.Credential{AccessToken: "private-token"}) || strings.Contains(string(sealed), "private-token") {
		t.Fatal("unsealed grant or spurious refresh fields")
	}
	if _, err := m.Complete(t.Context(), in); Diagnostic(err).Code != "flow_not_found" || calls != 2 {
		t.Fatal("replayed exchange")
	}
}

func TestDSHLoginRejections(t *testing.T) {
	db := flowDB(t)
	var response string
	calls := 0
	m := NewFlowManager(db, flowPolicy{netguard.New("platform.deepseek.com", "up.example"), func(r *http.Request) (int, string) {
		calls++
		return 200, response
	}})
	for _, bad := range []StartRequest{
		{BaseURL: "https://up.example"}, {TokenURL: "https://up.example"}, {AuthorizeURL: "https://up.example"},
		{RedirectURI: "https://127.0.0.1:8090/oauth/callback"}, {RedirectURI: "http://127.0.0.1/oauth/callback"},
		{RedirectURI: "http://127.0.0.1:8090/other"}, {RedirectURI: "http://example.org:8090/oauth/callback"},
		{RedirectURI: "http://127.0.0.1:8090/oauth/callback?a=1"}, {RedirectURI: "http://127.0.0.1:8090/oauth/callback#frag"},
		{Mode: "device"}, {ClientSecret: "private"},
	} {
		bad.Engine, bad.PoolID = contract.EngineDSH, "p"
		if _, err := m.Start(t.Context(), bad); err == nil || calls != 0 {
			t.Fatal("accepted login override")
		}
	}
	in := StartRequest{Engine: contract.EngineDSH, PoolID: "p"}
	const envelope = `{"code":0,"data":{"biz_code":0,"biz_data":{"authorize_url":%q,"token":"private-token"}}}`
	for _, raw := range []string{
		"http://platform.deepseek.com/dsh/authorize", "https://platform.deepseek.com.evil.test/dsh/authorize",
		"https://platform.deepseek.com@evil.test/dsh/authorize", "https://evil.test@platform.deepseek.com/dsh/authorize",
		"https://platform.deepseek.com:9443/dsh/authorize", "https://platform.deepseek.com/dsh/authorize/other", dshAuthorize + "#fragment",
	} {
		response = fmt.Sprintf(envelope, raw)
		if _, err := m.Start(t.Context(), in); err == nil {
			t.Fatal("accepted hostile authorization URL", raw)
		}
	}
	valid := fmt.Sprintf(envelope, dshAuthorize)
	for _, bad := range []string{
		strings.Replace(valid, `"code":0`, `"code":1`, 1), strings.Replace(valid, `"biz_code":0`, `"biz_code":1`, 1),
		strings.Replace(valid, `"code":0,`, "", 1), strings.Replace(valid, `"biz_code":0,`, "", 1),
		`{"code":0,"data":{"biz_code":0,"biz_data":{}}}`,
	} {
		response = bad
		if _, err := m.Start(t.Context(), in); err == nil {
			t.Fatal("accepted invalid init envelope")
		}
		response = valid
		start, err := m.Start(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		response = bad
		callback := defaults[contract.EngineDSH].redirect + "?code=code&state=" + start.State
		if _, err := m.Complete(t.Context(), CompleteRequest{FlowID: start.FlowID, CallbackURL: callback}); err == nil {
			t.Fatal("accepted invalid exchange envelope")
		}
	}
	if rows, err := db.Accounts(contract.EngineDSH); err != nil || len(rows) != 0 {
		t.Fatal("saved invalid account", err)
	}
}

func TestDSHLoopbackRedirectOverride(t *testing.T) {
	db := flowDB(t)
	var seenInit, seenExchange string
	m := NewFlowManager(db, flowPolicy{netguard.New("platform.deepseek.com"), func(r *http.Request) (int, string) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if r.URL.Path == "/auth-api/v0/dsh/auth_init" {
			seenInit = body["redirect_uri"]
			return 200, fmt.Sprintf(`{"code":0,"data":{"biz_code":0,"biz_data":{"authorize_url":%q}}}`, dshAuthorize)
		}
		seenExchange = body["redirect_uri"]
		return 200, `{"code":0,"data":{"biz_code":0,"biz_data":{"token":"private-token"}}}`
	}})
	for _, redirect := range []string{"http://127.0.0.1:8090/oauth/callback", "http://localhost:8090/oauth/callback", "http://[::1]:8090/oauth/callback"} {
		start, err := m.Start(t.Context(), StartRequest{Engine: contract.EngineDSH, PoolID: "p", RedirectURI: redirect})
		if err != nil || seenInit != redirect {
			t.Fatalf("redirect %q start failed: %v (got %q)", redirect, err, seenInit)
		}
		done, err := m.Complete(t.Context(), CompleteRequest{FlowID: start.FlowID, CallbackURL: redirect + "?code=ok&state=" + start.State})
		if err != nil || seenExchange != redirect || done.Status != store.Healthy {
			t.Fatalf("redirect %q complete failed: %v (got %q)", redirect, err, seenExchange)
		}
	}
}
