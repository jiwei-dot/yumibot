// Package oauth owns token rotation. Provider adapters never need to know
// about persistence, competing refreshes or lease management.
package oauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/store"
)

type Refresher interface {
	Refresh(context.Context, string) (store.Credential, error)
}

var (
	ErrRefresh          = errors.New("subscription refresh unavailable")
	ErrRefreshInvalid   = fmt.Errorf("%w: invalid credentials", ErrRefresh)
	ErrRefreshTransient = fmt.Errorf("%w: retry later", ErrRefresh)
)

// Only explicit credential rejection warrants eviction. Never expose raw
// provider errors, which may contain tokens or request parameters.
func refreshFailure(err error) error {
	if errors.Is(err, ErrRefreshInvalid) {
		return ErrRefreshInvalid
	}
	return ErrRefreshTransient
}

type Manager struct {
	db        *store.Store
	providers map[contract.EngineKind]Refresher
	locks     sync.Map
}

func New(db *store.Store, providers map[contract.EngineKind]Refresher) *Manager {
	return &Manager{db: db, providers: providers}
}

// Credential re-reads inside the per-account lock. Pass the rejected access
// token after a 401 so concurrent failures reuse a peer's successful rotation.
func (m *Manager) Credential(ctx context.Context, a store.Account, rejected string) (store.Credential, error) {
	if a.Auth == contract.AuthAPIKey {
		c, _, err := m.db.Credential(a)
		return c, err
	}
	value, _ := m.locks.LoadOrStore(a.ID, make(chan struct{}, 1))
	lock := value.(chan struct{})
	select {
	case lock <- struct{}{}:
		defer func() { <-lock }()
	case <-ctx.Done():
		return store.Credential{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return store.Credential{}, err
	}
	c, version, err := m.db.Credential(a)
	if err != nil {
		return store.Credential{}, err
	}
	if a.Engine == contract.EngineCodex && c.ChatGPTAccountID == "" {
		c.ChatGPTAccountID = chatGPTAccount(c.AccessToken)
	}
	if c.AccessToken != rejected && (c.ExpiresAt.IsZero() || time.Until(c.ExpiresAt) > time.Minute) {
		return c, nil
	}
	provider := m.providers[a.Engine]
	if p, ok := provider.(TokenEndpoint); ok {
		p.Engine = a.Engine
		if c.TokenURL != "" {
			p.Endpoint, p.ClientID, p.ClientSecret = c.TokenURL, c.ClientID, c.ClientSecret
		}
		provider = p
	}
	if c.RefreshToken == "" {
		return store.Credential{}, ErrRefreshInvalid
	}
	if provider == nil {
		return store.Credential{}, ErrRefreshTransient
	}
	// Once the provider is rotating a single-use token, client cancellation
	// must not prevent us from saving its replacement.
	limit := 20 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(deadline))
	}
	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	next, err := provider.Refresh(refreshCtx, c.RefreshToken)
	if err != nil || next.AccessToken == "" || (!next.ExpiresAt.IsZero() && !next.ExpiresAt.After(time.Now())) {
		return store.Credential{}, refreshFailure(err)
	}
	next.TokenURL, next.ClientID, next.ClientSecret = c.TokenURL, c.ClientID, c.ClientSecret
	if next.ChatGPTAccountID == "" {
		next.ChatGPTAccountID = c.ChatGPTAccountID
	}
	if next.RefreshToken == "" {
		next.RefreshToken = c.RefreshToken
	}
	if err = m.db.Rotate(a, version, next); err != nil {
		return store.Credential{}, err
	}
	return next, nil
}

type Policy interface {
	Validate(string) error
	Client() *http.Client
}

// TokenEndpoint uses the issuer and client bound to the encrypted account.
type TokenEndpoint struct {
	Guard                            Policy
	Engine                           contract.EngineKind
	Endpoint, ClientID, ClientSecret string
}

func (p TokenEndpoint) Refresh(ctx context.Context, refresh string) (store.Credential, error) {
	if refresh == "" {
		return store.Credential{}, ErrRefreshInvalid
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {p.ClientID}}
	c, _, err := p.exchange(ctx, form)
	if err != nil {
		return store.Credential{}, refreshFailure(err)
	}
	return c, nil
}

func post(ctx context.Context, guard Policy, endpoint string, form url.Values, asJSON bool, out any) (int, error) {
	if guard.Validate(endpoint) != nil {
		return 0, failure("upstream_blocked")
	}
	body, contentType := form.Encode(), "application/x-www-form-urlencoded"
	if asJSON {
		fields := make(map[string]string, len(form))
		for key := range form {
			fields[key] = form.Get(key)
		}
		data, _ := json.Marshal(fields)
		body, contentType = string(data), "application/json"
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return 0, ErrFlow
	}
	r.Header.Set("Content-Type", contentType)
	r.Header.Set("Accept", "application/json")
	res, err := guard.Client().Do(r)
	if err != nil {
		return 0, failure("network_unreachable")
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
	if err != nil {
		return res.StatusCode, failure("network_unreachable")
	}
	if len(data) > 1<<20 || json.Unmarshal(data, out) != nil {
		return res.StatusCode, ErrFlow
	}
	return res.StatusCode, nil
}

func (p TokenEndpoint) exchange(ctx context.Context, form url.Values) (store.Credential, string, error) {
	var grant struct {
		providerError
		Access  string `json:"access_token"`
		ID      string `json:"id_token"`
		Refresh string `json:"refresh_token"`
		Seconds int64  `json:"expires_in"`
	}
	if p.ClientSecret != "" {
		form.Set("client_secret", p.ClientSecret)
	}
	status, err := post(ctx, p.Guard, p.Endpoint, form, p.Engine == contract.EngineClaude, &grant)
	if err != nil {
		return store.Credential{}, "", err
	}
	if status == http.StatusTooManyRequests {
		return store.Credential{}, "", failure("rate_limited")
	}
	if status >= 500 {
		return store.Credential{}, "", ErrFlow
	}
	errCode := grant.code()
	if form.Get("grant_type") == "refresh_token" && invalidRefresh(status, errCode) {
		return store.Credential{}, "", ErrRefreshInvalid
	}
	if status != http.StatusOK || errCode != "" {
		switch errCode {
		case "authorization_pending", "slow_down":
			return store.Credential{}, errCode, ErrPending
		default:
			return store.Credential{}, "", grant.rejection()
		}
	}
	if grant.Access == "" || grant.Seconds <= 0 || grant.Seconds > 365*24*3600 {
		return store.Credential{}, "", ErrFlow
	}
	c := store.Credential{AccessToken: grant.Access, RefreshToken: grant.Refresh, ExpiresAt: time.Now().Add(time.Duration(grant.Seconds) * time.Second)}
	if p.Engine == contract.EngineCodex {
		c.ChatGPTAccountID = chatGPTAccount(grant.Access, grant.ID)
	}
	return c, "", nil
}

func invalidRefresh(status int, code string) bool {
	if status != http.StatusBadRequest && status != http.StatusUnauthorized && status != http.StatusForbidden {
		return false
	}
	switch code {
	case "invalid_grant", "invalid_token", "invalid_client", "unauthorized_client",
		"token_expired", "expired_token", "invalid_refresh_token", "refresh_token_expired",
		"refresh_token_revoked", "refresh_token_reused":
		return true
	}
	return false
}

var accountID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// Read a routing hint only. These unverified claims never confer permissions.
func chatGPTAccount(tokens ...string) string {
	for _, token := range tokens {
		parts := strings.SplitN(token, ".", 4)
		if len(parts) != 3 {
			continue
		}
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		var claims struct {
			Auth struct {
				ID string `json:"chatgpt_account_id"`
			} `json:"https://api.openai.com/auth"`
		}
		if err == nil && json.Unmarshal(payload, &claims) == nil && accountID.MatchString(claims.Auth.ID) {
			return claims.Auth.ID
		}
	}
	return ""
}
