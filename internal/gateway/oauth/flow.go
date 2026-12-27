package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
)

var (
	ErrFlow    = errors.New("invalid or expired OAuth flow")
	ErrPending = errors.New("device authorization pending")
)

type Scopes []string

func (s *Scopes) UnmarshalJSON(data []byte) error {
	var text string
	if json.Unmarshal(data, &text) == nil {
		*s = strings.Fields(text)
		return nil
	}
	return json.Unmarshal(data, (*[]string)(s))
}

type StartRequest struct {
	PoolID       string              `json:"pool_id"`
	Engine       contract.EngineKind `json:"engine_family"`
	Label        string              `json:"label"`
	Priority     int                 `json:"priority"`
	BaseURL      string              `json:"base_url"`
	Mode         string              `json:"mode"`
	AuthorizeURL string              `json:"authorize_url"`
	TokenURL     string              `json:"token_url"`
	DeviceURL    string              `json:"device_url"`
	ClientSecret string              `json:"client_secret,omitempty"`
	ClientID     string              `json:"client_id"`
	RedirectURI  string              `json:"redirect_uri"`
	Scopes       Scopes              `json:"scopes"`
}

type Started struct {
	FlowID          string    `json:"flow_id"`
	Mode            string    `json:"mode"`
	CallbackKind    string    `json:"callback_kind,omitempty"`
	AuthorizeURL    string    `json:"authorize_url,omitempty"`
	State           string    `json:"state,omitempty"`
	VerificationURI string    `json:"verification_uri,omitempty"`
	UserCode        string    `json:"user_code,omitempty"`
	Interval        int       `json:"interval_seconds,omitempty"`
	ExpiresAt       time.Time `json:"expires_at"`
}

type CompleteRequest struct {
	FlowID      string `json:"flow_id"`
	CallbackURL string `json:"callback_url"`
	Code        string `json:"code"`
	State       string `json:"state"`
}

type Completed struct {
	AccountID string              `json:"account_id,omitempty"`
	Engine    contract.EngineKind `json:"engine_family,omitempty"`
	Status    string              `json:"status"`
	Interval  int                 `json:"interval_seconds,omitempty"`
}

type flow struct {
	account                                         store.Account
	endpoint                                        TokenEndpoint
	redirect, state, verifier, deviceCode, userCode string
	expires, nextPoll                               time.Time
	interval                                        int
	busy                                            bool
	cli                                             *cliLogin
}

type FlowManager struct {
	db              *store.Store
	upstream, login Policy
	mu              sync.Mutex
	flows           map[string]*flow
	command         func(context.Context, string, ...string) *exec.Cmd
}

func NewFlowManager(db *store.Store, g Policy) *FlowManager {
	return &FlowManager{db: db, upstream: g, login: LoginPolicy(g), flows: make(map[string]*flow), command: exec.CommandContext}
}

func random() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func (m *FlowManager) Start(ctx context.Context, r StartRequest) (Started, error) {
	if r.configure() != nil || m.db.CheckPool(r.PoolID) != nil {
		return Started{}, ErrFlow
	}
	if m.upstream.Validate(r.BaseURL) != nil || (r.Engine != contract.EngineAntigravity && m.login.Validate(r.TokenURL) != nil) {
		return Started{}, failure("upstream_blocked")
	}
	f := &flow{
		account: store.Account{
			ID: uuid.NewString(), PoolID: r.PoolID, Engine: r.Engine,
			Auth: contract.AuthOAuthSubscription, Priority: r.Priority,
			BaseURL: r.BaseURL, Status: store.Healthy, Metadata: store.Metadata{Label: r.Label},
		},
		endpoint: TokenEndpoint{Guard: m.login, Endpoint: r.TokenURL, ClientID: r.ClientID, Engine: r.Engine, ClientSecret: r.ClientSecret},
		expires:  time.Now().UTC().Add(10 * time.Minute),
	}
	out := Started{FlowID: random(), Mode: r.Mode}
	if r.Engine == contract.EngineAntigravity {
		return m.startAntigravity(ctx, f, out)
	}
	params := url.Values{"client_id": {r.ClientID}, "scope": {strings.Join(r.Scopes, " ")}}
	switch r.Mode {
	case "pkce":
		if m.login.Validate(r.AuthorizeURL) != nil {
			return Started{}, failure("upstream_blocked")
		}
		if !validRedirect(r.RedirectURI) {
			return Started{}, failure("invalid_client")
		}
		out.CallbackKind = "url"
		if r.RedirectURI == defaults[contract.EngineClaude].redirect || r.RedirectURI == "https://console.anthropic.com/oauth/code/callback" {
			out.CallbackKind = "code"
		}
		f.redirect, f.state, f.verifier = r.RedirectURI, random(), random()
		digest := sha256.Sum256([]byte(f.verifier))
		challenge := base64.RawURLEncoding.EncodeToString(digest[:])
		if r.Engine == contract.EngineDSH {
			if err := f.startDSH(ctx, challenge, &out); err != nil {
				return Started{}, err
			}
			break
		}
		params.Set("response_type", "code")
		params.Set("state", f.state)
		params.Set("redirect_uri", r.RedirectURI)
		params.Set("code_challenge_method", "S256")
		params.Set("code_challenge", challenge)
		switch r.AuthorizeURL {
		case defaults[contract.EngineClaude].authorize:
			params.Set("code", "true")
		case defaults[contract.EngineCodex].authorize:
			params.Set("originator", "codex_cli_rs")
			params.Set("codex_cli_simplified_flow", "true")
			params.Set("id_token_add_organizations", "true")
		case defaults[contract.EngineGrok].authorize:
			params.Set("nonce", random())
		}
		out.AuthorizeURL, out.State = r.AuthorizeURL+"?"+params.Encode(), f.state
	case "device":
		if r.DeviceURL == "" {
			return Started{}, providerCode("unsupported_grant_type")
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if err := f.startDevice(ctx, r.DeviceURL, params, &out); err != nil {
			return Started{}, err
		}
	default:
		return Started{}, ErrFlow
	}
	out.ExpiresAt = f.expires
	if !m.register(out.FlowID, f) {
		return Started{}, ErrFlow
	}
	return out, nil
}

func (m *FlowManager) register(id string, f *flow) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for id, pending := range m.flows {
		if !pending.busy && pending.cli == nil && !pending.expires.After(now) {
			delete(m.flows, id)
		}
	}
	if len(m.flows) >= 256 || !f.expires.After(now) {
		return false
	}
	m.flows[id] = f
	return true
}

func validRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")
}

func (f *flow) startDevice(ctx context.Context, endpoint string, params url.Values, out *Started) error {
	if f.account.Engine == contract.EngineCodex {
		return f.startCodex(ctx, endpoint, out)
	}
	var d struct {
		providerError
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		VerificationURL string `json:"verification_url"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
	}
	status, err := post(ctx, f.endpoint.Guard, endpoint, params, false, &d)
	if err != nil {
		return err
	}
	if status != 200 || d.code() != "" {
		return d.rejection()
	}
	if d.VerificationURI == "" {
		d.VerificationURI = d.VerificationURL
	}
	u, parseErr := url.Parse(d.VerificationURI)
	if d.DeviceCode == "" || d.UserCode == "" || d.ExpiresIn <= 0 || d.Interval < 0 || d.Interval > 600 ||
		parseErr != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return ErrFlow
	}
	if d.Interval == 0 {
		d.Interval = 5
	}
	f.deviceCode, f.interval = d.DeviceCode, d.Interval
	if d.ExpiresIn < 600 {
		f.expires = f.expires.Add(time.Duration(d.ExpiresIn-600) * time.Second)
	}
	out.VerificationURI, out.UserCode, out.Interval = d.VerificationURI, d.UserCode, d.Interval
	return nil
}

func (f *flow) grant(r CompleteRequest) (url.Values, error) {
	r.CallbackURL = strings.TrimSpace(r.CallbackURL)
	r.Code = strings.TrimSpace(r.Code)
	r.State = strings.TrimSpace(r.State)
	form := url.Values{"client_id": {f.endpoint.ClientID}}
	if f.deviceCode != "" {
		if r.Code != "" || r.State != "" || r.CallbackURL != "" {
			return nil, failure("callback_invalid")
		}
		if f.account.Engine == contract.EngineCodex {
			return url.Values{"device_auth_id": {f.deviceCode}, "user_code": {f.userCode}}, nil
		}
		form.Set("grant_type", "urn:ietf:params:oauth:grant-type:device_code")
		form.Set("device_code", f.deviceCode)
		return form, nil
	}
	// The hosted Claude page uses one paste field. A pasted URL still goes
	// through the same redirect and state checks as a callback_url.
	if f.account.Engine == contract.EngineClaude && r.CallbackURL == "" && strings.HasPrefix(r.Code, "https://") {
		r.CallbackURL, r.Code = r.Code, ""
	}
	if f.account.Engine == contract.EngineDSH && r.CallbackURL == "" {
		return nil, failure("callback_invalid")
	}
	var rejection string
	if r.CallbackURL != "" {
		u, err := url.Parse(r.CallbackURL)
		if err != nil || !u.IsAbs() || u.Host == "" || u.User != nil || r.Code != "" || u.Fragment != "" {
			return nil, failure("callback_invalid")
		}
		expected, _ := url.Parse(f.redirect)
		loopback := func(host string) bool { return host == "localhost" || host == "127.0.0.1" }
		if u.Scheme != expected.Scheme || u.EscapedPath() != expected.EscapedPath() ||
			(u.Host != expected.Host && !(loopback(u.Hostname()) && loopback(expected.Hostname()) && u.Port() == expected.Port())) {
			return nil, failure("callback_mismatch")
		}
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil || len(q["state"]) != 1 || len(q["code"])+len(q["error"]) != 1 {
			return nil, failure("callback_invalid")
		}
		if f.account.Engine == contract.EngineDSH && (u.Host != expected.Host ||
			(q.Has("redirect_uri") && (len(q["redirect_uri"]) != 1 || q.Get("redirect_uri") != f.redirect))) {
			return nil, failure("callback_mismatch")
		}
		if r.State != "" && r.State != q.Get("state") {
			return nil, failure("callback_mismatch")
		}
		r.Code, r.State, rejection = strings.TrimSpace(q.Get("code")), q.Get("state"), q.Get("error")
	} else if f.account.Engine == contract.EngineClaude {
		if code, state, ok := strings.Cut(r.Code, "#"); ok {
			if r.State != "" && r.State != state {
				return nil, failure("callback_mismatch")
			}
			r.Code, r.State = strings.TrimSpace(code), state
		}
	}
	if r.State == "" {
		return nil, failure("callback_invalid")
	}
	if subtle.ConstantTimeCompare([]byte(r.State), []byte(f.state)) != 1 {
		return nil, failure("callback_mismatch")
	}
	if rejection != "" {
		return nil, providerCode(rejection)
	}
	if r.Code == "" || strings.ContainsAny(r.Code, " #\r\n\t") || strings.Contains(r.Code, "://") {
		return nil, failure("callback_invalid")
	}
	form.Set("grant_type", "authorization_code")
	form.Set("code", r.Code)
	form.Set("redirect_uri", f.redirect)
	form.Set("code_verifier", f.verifier)
	if f.account.Engine == contract.EngineClaude {
		form.Set("state", f.state)
	}
	return form, nil
}

func (m *FlowManager) Complete(ctx context.Context, r CompleteRequest) (Completed, error) {
	m.mu.Lock()
	f := m.flows[r.FlowID]
	if f == nil {
		m.mu.Unlock()
		return Completed{}, failure("flow_not_found")
	}
	if !f.expires.After(time.Now()) {
		delete(m.flows, r.FlowID)
		cleanup := f.cli != nil && !f.busy
		m.mu.Unlock()
		if cleanup {
			f.cli.discard()
		}
		return Completed{}, failure("flow_expired")
	}
	if f.busy || time.Now().Before(f.nextPoll) {
		pending := Completed{Status: "pending", Interval: max(1, f.interval)}
		m.mu.Unlock()
		return pending, ErrPending
	}
	if f.cli != nil {
		code := strings.TrimSpace(r.Code)
		if code == "" || len(code) > 4096 || strings.ContainsAny(code, " \t\r\n\x00") || r.CallbackURL != "" || r.State != "" {
			m.mu.Unlock()
			return Completed{}, failure("callback_invalid")
		}
		// A CLI accepts one line. Transfer sole ownership to this request.
		delete(m.flows, r.FlowID)
		m.mu.Unlock()
		return m.finishAntigravity(ctx, f, code)
	}
	form, err := f.grant(r)
	if err != nil {
		if terminal(err) {
			delete(m.flows, r.FlowID)
		}
		m.mu.Unlock()
		return Completed{}, err
	}
	// Keep the slot reserved during I/O so retries never overlap or bypass
	// the flow limit. Only a successful exchange or terminal error consumes it.
	f.busy = true
	m.mu.Unlock()
	consume := false
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		f.busy = false
		if consume || !f.expires.After(time.Now()) {
			delete(m.flows, r.FlowID)
		}
	}()
	if m.upstream.Validate(f.account.BaseURL) != nil {
		return Completed{}, failure("upstream_blocked")
	}
	ctx, cancel := context.WithTimeout(ctx, min(15*time.Second, time.Until(f.expires)))
	defer cancel()
	c, reason, err := f.exchange(ctx, form)
	if !f.expires.After(time.Now()) {
		return Completed{}, failure("flow_expired")
	}
	if errors.Is(err, ErrPending) {
		if f.deviceCode == "" {
			return Completed{}, ErrFlow
		}
		m.mu.Lock()
		if reason == "slow_down" {
			f.interval += 5
		}
		f.nextPoll = time.Now().Add(time.Duration(f.interval) * time.Second)
		pending := Completed{Status: "pending", Interval: f.interval}
		m.mu.Unlock()
		return pending, ErrPending
	}
	if err != nil {
		consume = terminal(err)
		return Completed{}, err
	}
	consume = true
	if f.account.Engine != contract.EngineDSH {
		c.TokenURL, c.ClientID, c.ClientSecret = f.endpoint.Endpoint, f.endpoint.ClientID, f.endpoint.ClientSecret
	}
	if err = m.db.PutAccount(f.account, &c); err != nil {
		return Completed{}, ErrFlow
	}
	return Completed{AccountID: f.account.ID, Engine: f.account.Engine, Status: store.Healthy}, nil
}

func terminal(err error) bool {
	switch Diagnostic(err).Code {
	case "invalid_grant", "oauth_denied", "flow_expired", "invalid_client", "missing_client_secret":
		return true
	}
	return false
}
