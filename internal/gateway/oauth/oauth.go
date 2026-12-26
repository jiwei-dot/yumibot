// Package oauth owns token rotation. Provider adapters never need to know
// about persistence, competing refreshes or lease management.
package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/netguard"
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
	value, _ := m.locks.LoadOrStore(a.ID, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	defer lock.Unlock()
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
	if provider == nil || c.RefreshToken == "" {
		return store.Credential{}, ErrRefresh
	}
	// Once the provider is rotating a single-use token, client cancellation
	// must not prevent us from saving its replacement.
	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	next, err := provider.Refresh(refreshCtx, c.RefreshToken)
	if err != nil || next.AccessToken == "" || (!next.ExpiresAt.IsZero() && !next.ExpiresAt.After(time.Now())) {
		return store.Credential{}, ErrRefresh
	}
	if next.RefreshToken == "" {
		next.RefreshToken = c.RefreshToken
	}
	if err = m.db.Rotate(a, version, next); err != nil {
		return store.Credential{}, err
	}
	return next, nil
}

// TokenEndpoint implements the standard refresh grant for public clients.
// Endpoint and ClientID come from gateway operator configuration only.
type TokenEndpoint struct {
	Guard              *netguard.Guard
	Endpoint, ClientID string
}

func (p TokenEndpoint) Refresh(ctx context.Context, refresh string) (store.Credential, error) {
	var empty store.Credential
	if p.Guard.Validate(p.Endpoint) != nil {
		return empty, ErrRefresh
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {p.ClientID}}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return empty, ErrRefresh
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := p.Guard.Client().Do(r)
	if err != nil {
		return empty, ErrRefresh
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return empty, ErrRefresh
	}
	var grant struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Seconds int64  `json:"expires_in"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, res.Body, 1<<20))
	if dec.Decode(&grant) != nil || grant.Access == "" || grant.Seconds <= 0 || grant.Seconds > 365*24*3600 {
		return empty, ErrRefresh
	}
	return store.Credential{AccessToken: grant.Access, RefreshToken: grant.Refresh, ExpiresAt: time.Now().Add(time.Duration(grant.Seconds) * time.Second)}, nil
}
