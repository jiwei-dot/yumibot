package pool

import (
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
)

func TestPriorityRotationAndCooldown(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "gateway.db"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.PutPool(store.Pool{ID: "p", Name: "pool"}); err != nil {
		t.Fatal(err)
	}
	p := New(db)
	kind := contract.EngineGrok
	for i, id := range []string{"sub1", "sub2", "backup", "api"} {
		a := store.Account{ID: id, PoolID: "p", Engine: kind, Auth: contract.AuthOAuthSubscription, Priority: 1, BaseURL: "https://up.example"}
		c := store.Credential{AccessToken: "test-token"}
		if i == 2 {
			a.Priority = 0
		}
		if i == 3 {
			a.Priority = 99
			a.Auth = contract.AuthAPIKey
			a.Metadata.ReserveMicros = 1
			c = store.Credential{APIKey: "test-key"}
		}
		if err = db.PutAccount(a, &c); err != nil {
			t.Fatal(err)
		}
	}
	var counts [2]atomic.Int32
	var wg sync.WaitGroup
	for range 60 {
		wg.Go(func() {
			a, err := p.Next(kind, nil)
			if err != nil {
				t.Error(err)
				return
			}
			switch a.ID {
			case "sub1":
				counts[0].Add(1)
			case "sub2":
				counts[1].Add(1)
			default:
				t.Error("priority violated")
			}
		})
	}
	wg.Wait()
	if counts[0].Load() != 30 || counts[1].Load() != 30 {
		t.Fatal("unbalanced rotation")
	}
	now := time.Now()
	for i, id := range []string{"sub1", "sub2", "backup", "api"} {
		a, err := p.Next(kind, nil)
		if err != nil || a.ID != id {
			t.Fatal(i, a.ID, err)
		}
		if err = p.Fail(a, []Failure{RateLimited, Exhausted, Unauthorized, RateLimited}[i], []string{"123", "", "", now.Add(time.Hour).UTC().Format(http.TimeFormat)}[i]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = p.Next(kind, nil); err != ErrUnavailable {
		t.Fatal(err)
	}
	accounts, err := db.Accounts(kind)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range accounts {
		switch a.ID {
		case "sub1":
			if a.CooldownUntil.Before(now.Add(122 * time.Second)) {
				t.Fatal("Retry-After ignored")
			}
		case "sub2", "api":
			if a.CooldownUntil.Before(now.Add(59 * time.Minute)) {
				t.Fatal("window or date ignored")
			}
		case "backup":
			if a.Status != store.Unhealthy {
				t.Fatal("auth failure ignored")
			}
		}
	}
}

func TestEligibleForHTTP(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		engine contract.EngineKind
		auth   contract.AuthKind
		status string
		until  time.Time
		want   bool
	}{
		{contract.EngineAntigravity, contract.AuthOAuthSubscription, store.Healthy, now, false},
		{contract.EngineAntigravity, contract.AuthAPIKey, store.Healthy, now, true},
		{contract.EngineClaude, contract.AuthOAuthSubscription, store.Healthy, now.Add(-time.Second), true},
		{contract.EngineCodex, contract.AuthAPIKey, store.Unhealthy, now, false},
		{contract.EngineGrok, contract.AuthAPIKey, "disabled", now, false},
		{contract.EngineCodex, contract.AuthAPIKey, store.Healthy, now.Add(time.Second), false},
		{contract.EngineGrok, "unknown", store.Healthy, now, false},
	} {
		a := store.Account{Engine: tc.engine, Auth: tc.auth, Status: tc.status, CooldownUntil: tc.until}
		if Eligible(a, now) != tc.want {
			t.Errorf("eligibility mismatch: %+v", a)
		}
	}
}

func TestEligibleWorker(t *testing.T) {
	now := time.Now()
	a := store.Account{Engine: contract.EngineAntigravity, Auth: contract.AuthOAuthSubscription, Status: store.Healthy}
	ready := func(store.Account) bool { return true }
	if !EligibleWorker(a, now, ready) || EligibleWorker(a, now, nil) || EligibleWorker(a, now, func(store.Account) bool { return false }) || Eligible(a, now) {
		t.Fatal("worker eligibility")
	}
	a.CooldownUntil = now.Add(time.Minute)
	if EligibleWorker(a, now, ready) {
		t.Fatal("ignored cooldown")
	}
	a.Status = store.Disabled
	if EligibleWorker(a, now.Add(time.Hour), ready) {
		t.Fatal("disabled worker selected")
	}
}
