package oauth

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/netguard"
	"github.com/jiwei-dot/yumibot/internal/gateway/store"
)

type refreshFunc func(context.Context, string) (store.Credential, error)

func (f refreshFunc) Refresh(ctx context.Context, v string) (store.Credential, error) {
	return f(ctx, v)
}

func TestRefreshRejection(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   error
	}{
		{400, `{"error":"invalid_grant"}`, ErrRefreshInvalid},
		{401, `{"error":{"code":"invalid_token"}}`, ErrRefreshInvalid},
		{403, `{"error":"unauthorized_client"}`, ErrRefreshInvalid},
		{401, `{"error":{"type":"refresh_token_revoked"}}`, ErrRefreshInvalid},
		{400, `{"error":"temporarily_unavailable"}`, ErrRefreshTransient},
		{401, `{"error":"unknown"}`, ErrRefreshTransient},
		{403, "<html>blocked</html>", ErrRefreshTransient},
		{408, `{"error":"invalid_grant"}`, ErrRefreshTransient},
		{429, `{"error":"invalid_grant"}`, ErrRefreshTransient},
		{503, `{"error":"invalid_grant"}`, ErrRefreshTransient},
		{200, "<html>unavailable</html>", ErrRefreshTransient},
		{200, `{"expires_in":3600}`, ErrRefreshTransient},
	} {
		guard := flowPolicy{netguard.New("up.example"), func(*http.Request) (int, string) {
			return tc.status, tc.body
		}}
		p := TokenEndpoint{Guard: guard, Endpoint: "https://up.example/token"}
		_, err := p.Refresh(t.Context(), "refresh")
		if !errors.Is(err, ErrRefresh) || !errors.Is(err, tc.want) {
			t.Errorf("HTTP %d %s: got %v, want %v", tc.status, tc.body, err, tc.want)
		}
	}
}

func TestCredentialRefreshFailure(t *testing.T) {
	db := flowDB(t)
	a := store.Account{ID: "sub", PoolID: "p", Auth: contract.AuthOAuthSubscription, Engine: contract.EngineCodex, BaseURL: "https://up.example"}
	for _, tc := range []struct {
		token string
		want  error
	}{
		{"", ErrRefreshInvalid},
		{"refresh", ErrRefreshTransient},
	} {
		c := store.Credential{AccessToken: "expired", RefreshToken: tc.token, ExpiresAt: time.Now().Add(-time.Hour)}
		if err := db.PutAccount(a, &c); err != nil {
			t.Fatal(err)
		}
		m := New(db, map[contract.EngineKind]Refresher{a.Engine: refreshFunc(func(context.Context, string) (store.Credential, error) {
			return store.Credential{}, context.DeadlineExceeded
		})})
		if _, err := m.Credential(t.Context(), a, ""); !errors.Is(err, ErrRefresh) || !errors.Is(err, tc.want) {
			t.Errorf("got %v, want %v", err, tc.want)
		}
	}
}

func TestSingleFlightRefresh(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "gateway.db"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.PutPool(store.Pool{ID: "p", Name: "pool"}); err != nil {
		t.Fatal(err)
	}
	a := store.Account{ID: "private-id", PoolID: "p", Auth: contract.AuthOAuthSubscription, Engine: contract.EngineCodex, BaseURL: "https://up.example"}
	for _, rejected := range []string{"", "rejected"} {
		c := store.Credential{AccessToken: "rejected", RefreshToken: "single-use", ExpiresAt: time.Now().Add(time.Second)}
		if rejected != "" {
			c.ExpiresAt = time.Now().Add(time.Hour)
		}
		if err = db.PutAccount(a, &c); err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int32
		m := New(db, map[contract.EngineKind]Refresher{a.Engine: refreshFunc(func(ctx context.Context, refresh string) (store.Credential, error) {
			if calls.Add(1) != 1 || refresh != "single-use" {
				return store.Credential{}, errors.New("refresh token reused")
			}
			time.Sleep(10 * time.Millisecond)
			return store.Credential{AccessToken: "new-token", RefreshToken: "rotated", ExpiresAt: time.Now().Add(time.Hour)}, nil
		})})
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 100 {
			wg.Go(func() {
				<-start
				got, err := m.Credential(t.Context(), a, rejected)
				if err != nil || got.AccessToken != "new-token" || got.RefreshToken != "rotated" {
					t.Error("failed to reuse rotation", err)
				}
			})
		}
		close(start)
		wg.Wait()
		got, _, err := db.Credential(a)
		if err != nil || got.RefreshToken != "rotated" || calls.Load() != 1 {
			t.Fatal("rotation not persisted exactly once", err)
		}
	}
}
