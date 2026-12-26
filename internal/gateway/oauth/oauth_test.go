package oauth

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
)

type refreshFunc func(context.Context, string) (store.Credential, error)

func (f refreshFunc) Refresh(ctx context.Context, v string) (store.Credential, error) {
	return f(ctx, v)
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
