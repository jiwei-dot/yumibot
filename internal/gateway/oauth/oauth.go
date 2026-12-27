// Package oauth owns token rotation. Provider adapters never need to know
// about persistence, competing refreshes or lease management.
package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
)

type Refresher interface {
	Refresh(context.Context, string) (store.Credential, error)
}

var ErrRefresh = errors.New("subscription refresh unavailable")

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
	if c.AccessToken != rejected && (c.ExpiresAt.IsZero() || time.Until(c.ExpiresAt) > time.Minute) {
		return c, nil
	}
	provider := m.providers[a.Engine]
	if p, ok := provider.(TokenEndpoint); ok && c.TokenURL != "" {
		// The issuer and public client selected at onboarding survive restarts.
		p.Endpoint, p.ClientID = c.TokenURL, c.ClientID
		provider = p
	}
	if provider == nil || c.RefreshToken == "" {
		return store.Credential{}, ErrRefresh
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
		return store.Credential{}, ErrRefresh
	}
	next.TokenURL, next.ClientID = c.TokenURL, c.ClientID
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

// TokenEndpoint implements the standard refresh grant for public clients.
// Endpoint and ClientID come from gateway operator configuration only.
type TokenEndpoint struct {
	Guard              Policy
	Endpoint, ClientID string
}

func (p TokenEndpoint) Refresh(ctx context.Context, refresh string) (store.Credential, error) {
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {p.ClientID}}
	c, _, err := p.exchange(ctx, form)
	return c, err
}

func post(ctx context.Context, guard Policy, endpoint string, form url.Values, out any) (int, error) {
	if guard.Validate(endpoint) != nil {
		return 0, ErrRefresh
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, ErrRefresh
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Accept", "application/json")
	res, err := guard.Client().Do(r)
	if err != nil {
		return 0, ErrRefresh
	}
	defer res.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, res.Body, 1<<20))
	if dec.Decode(out) != nil || dec.Decode(new(any)) != io.EOF {
		return 0, ErrRefresh
	}
	return res.StatusCode, nil
}

func (p TokenEndpoint) exchange(ctx context.Context, form url.Values) (store.Credential, string, error) {
	var grant struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Seconds int64  `json:"expires_in"`
		Error   string `json:"error"`
	}
	status, err := post(ctx, p.Guard, p.Endpoint, form, &grant)
	if err != nil || status != http.StatusOK || grant.Error != "" || grant.Access == "" || grant.Seconds <= 0 || grant.Seconds > 365*24*3600 {
		return store.Credential{}, grant.Error, ErrRefresh
	}
	return store.Credential{AccessToken: grant.Access, RefreshToken: grant.Refresh, ExpiresAt: time.Now().Add(time.Duration(grant.Seconds) * time.Second)}, "", nil
}
