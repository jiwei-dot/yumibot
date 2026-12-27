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
	ClientID     string              `json:"client_id"`
	RedirectURI  string              `json:"redirect_uri"`
	Scopes       Scopes              `json:"scopes"`
}

type Started struct {
	FlowID          string    `json:"flow_id"`
	Mode            string    `json:"mode"`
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
	account                               store.Account
	endpoint                              TokenEndpoint
	redirect, state, verifier, deviceCode string
	expires, nextPoll                     time.Time
	interval                              int
}

type FlowManager struct {
	db              *store.Store
	upstream, login Policy
	mu              sync.Mutex
	flows           map[string]*flow
}

func NewFlowManager(db *store.Store, g Policy) *FlowManager {
	return &FlowManager{db: db, upstream: g, login: LoginPolicy(g), flows: make(map[string]*flow)}
}

func random() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func (m *FlowManager) Start(ctx context.Context, r StartRequest) (Started, error) {
	if r.configure() != nil || m.db.CheckPool(r.PoolID) != nil || m.upstream.Validate(r.BaseURL) != nil || m.login.Validate(r.TokenURL) != nil {
		return Started{}, ErrFlow
	}
	f := &flow{
		account: store.Account{
			ID: uuid.NewString(), PoolID: r.PoolID, Engine: r.Engine,
			Auth: contract.AuthOAuthSubscription, Priority: r.Priority,
			BaseURL: r.BaseURL, Status: store.Healthy, Metadata: store.Metadata{Label: r.Label},
		},
		endpoint: TokenEndpoint{Guard: m.login, Endpoint: r.TokenURL, ClientID: r.ClientID},
		expires:  time.Now().UTC().Add(10 * time.Minute),
	}
	out := Started{FlowID: random(), Mode: r.Mode}
	params := url.Values{"client_id": {r.ClientID}, "scope": {strings.Join(r.Scopes, " ")}}
	switch r.Mode {
	case "pkce":
		if m.login.Validate(r.AuthorizeURL) != nil || !validRedirect(r.RedirectURI) {
			return Started{}, ErrFlow
		}
		f.redirect, f.state, f.verifier = r.RedirectURI, random(), random()
		digest := sha256.Sum256([]byte(f.verifier))
		params.Set("response_type", "code")
		params.Set("state", f.state)
		params.Set("redirect_uri", r.RedirectURI)
		params.Set("code_challenge_method", "S256")
		params.Set("code_challenge", base64.RawURLEncoding.EncodeToString(digest[:]))
		switch r.AuthorizeURL {
		case defaults[contract.EngineClaude].authorize:
			params.Set("code", "true")
		case defaults[contract.EngineCodex].authorize:
			params.Set("codex_cli_simplified_flow", "true")
			params.Set("id_token_add_organizations", "true")
		case defaults[contract.EngineGemini].authorize:
			params.Set("access_type", "offline")
		}
		out.AuthorizeURL, out.State = r.AuthorizeURL+"?"+params.Encode(), f.state
	case "device":
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if err := f.startDevice(ctx, r.DeviceURL, params, &out); err != nil {
			return Started{}, err
		}
	default:
		return Started{}, ErrFlow
	}
	out.ExpiresAt = f.expires
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for id, pending := range m.flows {
		if !pending.expires.After(now) {
			delete(m.flows, id)
		}
	}
	if len(m.flows) >= 256 || !f.expires.After(now) {
		return Started{}, ErrFlow
	}
	m.flows[out.FlowID] = f
	return out, nil
}

func validRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")
}

func (f *flow) startDevice(ctx context.Context, endpoint string, params url.Values, out *Started) error {
	var d struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		VerificationURL string `json:"verification_url"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
	}
	status, err := post(ctx, f.endpoint.Guard, endpoint, params, &d)
	if d.VerificationURI == "" {
		d.VerificationURI = d.VerificationURL
	}
	u, parseErr := url.Parse(d.VerificationURI)
	if err != nil || status != 200 || d.DeviceCode == "" || d.UserCode == "" || d.ExpiresIn <= 0 || d.Interval < 0 || d.Interval > 600 ||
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
	form := url.Values{"client_id": {f.endpoint.ClientID}}
	if f.deviceCode != "" {
		if r.Code != "" || r.State != "" || r.CallbackURL != "" {
			return nil, ErrFlow
		}
		form.Set("grant_type", "urn:ietf:params:oauth:grant-type:device_code")
		form.Set("device_code", f.deviceCode)
		return form, nil
	}
	if r.CallbackURL != "" {
		u, err := url.Parse(r.CallbackURL)
		if err != nil || r.Code != "" || strings.Contains(r.CallbackURL, "#") {
			return nil, ErrFlow
		}
		q, err := url.ParseQuery(u.RawQuery)
		u.RawQuery = ""
		if err != nil || u.String() != f.redirect || q.Has("error") || len(q["code"]) != 1 || len(q["state"]) != 1 ||
			(r.State != "" && r.State != q.Get("state")) {
			return nil, ErrFlow
		}
		r.Code, r.State = q.Get("code"), q.Get("state")
	}
	if strings.TrimSpace(r.Code) == "" || subtle.ConstantTimeCompare([]byte(r.State), []byte(f.state)) != 1 {
		return nil, ErrFlow
	}
	form.Set("grant_type", "authorization_code")
	form.Set("code", r.Code)
	form.Set("redirect_uri", f.redirect)
	form.Set("code_verifier", f.verifier)
	if f.endpoint.Endpoint == defaults[contract.EngineClaude].token {
		form.Set("state", f.state)
	}
	return form, nil
}

func (m *FlowManager) Complete(ctx context.Context, r CompleteRequest) (Completed, error) {
	m.mu.Lock()
	f := m.flows[r.FlowID]
	if f == nil || !f.expires.After(time.Now()) {
		delete(m.flows, r.FlowID)
		m.mu.Unlock()
		return Completed{}, ErrFlow
	}
	if time.Now().Before(f.nextPoll) {
		pending := Completed{Status: "pending", Interval: f.interval}
		m.mu.Unlock()
		return pending, ErrPending
	}
	form, err := f.grant(r)
	if err != nil {
		m.mu.Unlock()
		return Completed{}, err
	}
	// Claim the flow once before any network I/O. Only pending device
	// authorizations may put it back, with a server-enforced poll interval.
	delete(m.flows, r.FlowID)
	m.mu.Unlock()
	if m.upstream.Validate(f.account.BaseURL) != nil {
		return Completed{}, ErrFlow
	}
	ctx, cancel := context.WithTimeout(ctx, min(15*time.Second, time.Until(f.expires)))
	defer cancel()
	c, reason, err := f.endpoint.exchange(ctx, form)
	if !f.expires.After(time.Now()) {
		return Completed{}, ErrFlow
	}
	if f.deviceCode != "" && (reason == "authorization_pending" || reason == "slow_down") {
		if reason == "slow_down" {
			f.interval += 5
		}
		f.nextPoll = time.Now().Add(time.Duration(f.interval) * time.Second)
		m.mu.Lock()
		m.flows[r.FlowID] = f
		pending := Completed{Status: "pending", Interval: f.interval}
		m.mu.Unlock()
		return pending, ErrPending
	}
	if err != nil {
		return Completed{}, ErrFlow
	}
	c.TokenURL, c.ClientID = f.endpoint.Endpoint, f.endpoint.ClientID
	if err = m.db.PutAccount(f.account, &c); err != nil {
		return Completed{}, ErrFlow
	}
	return Completed{AccountID: f.account.ID, Engine: f.account.Engine, Status: store.Healthy}, nil
}
