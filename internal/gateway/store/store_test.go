package store

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

func TestCredentialHygiene(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	key := bytes.Repeat([]byte{3}, 32)
	db, err := Open(path, key)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var journal string
	if err = db.db.QueryRow("PRAGMA journal_mode").Scan(&journal); err != nil || journal != "wal" {
		t.Fatal(journal, err)
	}
	p := Pool{ID: "pool", Name: "Test"}
	if err = db.PutPool(p); err != nil {
		t.Fatal(err)
	}
	a := Account{ID: "private-id", PoolID: p.ID, Engine: contract.EngineClaude, Auth: contract.AuthOAuthSubscription, BaseURL: "https://up.example"}
	c := Credential{AccessToken: "access-0123456789", RefreshToken: "refresh-0123456789", ExpiresAt: time.Now().UTC().Round(0)}
	if err = db.PutAccount(a, &c); err != nil {
		t.Fatal(err)
	}
	got, version, err := db.Credential(a)
	if err != nil || got != c {
		t.Fatal("cannot decrypt", err)
	}
	other := a
	other.BaseURL = "https://different.example"
	if db.PutAccount(other, nil) == nil {
		t.Fatal("rebound credential")
	}
	next := Credential{AccessToken: "access-replacement", RefreshToken: "refresh-replacement"}
	if err = db.Rotate(a, version, next); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(db.Rotate(a, version, c), ErrChanged) {
		t.Fatal("stale version overwrote newer rotation")
	}
	api := a
	api.ID = "second-private-id"
	api.Auth = contract.AuthAPIKey
	api.Metadata.ReserveMicros = 10
	cred := Credential{APIKey: "private-api-0123456789"}
	if err = db.PutAccount(api, &cred); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, path + "-wal"} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{c.AccessToken, c.RefreshToken, next.AccessToken, next.RefreshToken, cred.APIKey} {
			if bytes.Contains(raw, []byte(secret)) {
				t.Fatal("plaintext in database")
			}
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if bad, err := Open(path, make([]byte, 32)); err == nil {
		bad.Close()
		t.Fatal("accepted wrong key")
	}
	db, err = Open(path, key)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got, _, err = db.Credential(a)
	if err != nil || got != next {
		t.Fatal("rotation not durable", err)
	}
	if _, err = db.db.Exec("UPDATE accounts SET credential_enc=? WHERE id=?", []byte("corrupt"), a.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err = db.Credential(a); err == nil {
		t.Fatal("accepted tampered credential")
	}
	if db.DeletePool(p.ID) == nil {
		t.Fatal("removed nonempty pool")
	}
	for _, id := range []string{a.ID, api.ID} {
		if err = db.DeleteAccount(id); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.DeletePool(p.ID); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultQuotaAndNetworkPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	open := func() *Store {
		s, err := Open(path, make([]byte, 32))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	s := open()
	want := contract.UserQuota{DailyAPIMicros: 20_000_000, RootTurnAPIMicros: 5_000_000, RequestsPerMinute: 60}
	if got, err := s.DefaultQuota(); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal(got, err)
	}
	reserve := func(user, id string) error {
		r := Request{ID: id, IdempotencyKey: id, Claims: contract.LeaseClaims{UserID: user, TurnID: "turn", RootTurnID: "root"}}
		_, err := s.Reserve(r, Account{ID: "api", Auth: contract.AuthAPIKey, Metadata: Metadata{ReserveMicros: 5_000_000}})
		return err
	}
	if err := reserve("a", "1"); err != nil {
		t.Fatal(err)
	}
	if err := reserve("a", "2"); !errors.Is(err, ErrQuota) {
		t.Fatal(err)
	}
	if err := reserve("b", "3"); err != nil {
		t.Fatal(err)
	}
	if err := s.SyncUserQuota("c", contract.UserQuota{}); err != nil {
		t.Fatal(err)
	}
	if err := reserve("c", "4"); !errors.Is(err, ErrRate) {
		t.Fatal("zero override ignored", err)
	}
	want.RequestsPerMinute = 1
	if err := s.SyncUserQuota(DefaultUser, want); err != nil {
		t.Fatal(err)
	}
	v := NetworkSettings{OutboundProxy: "https://user:private-value@proxy.example:8080", AllowedHosts: []string{"extra.example"}}
	if err := s.PutNetwork(v); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, path + "-wal"} {
		data, err := os.ReadFile(name)
		if err != nil || bytes.Contains(data, []byte("private-value")) {
			t.Fatal("proxy credential at rest", err)
		}
	}
	s.Close()
	s = open()
	if got, err := s.DefaultQuota(); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal(got, err)
	}
	if got, err := s.Network(); err != nil || got.OutboundProxy != v.OutboundProxy || len(got.AllowedHosts) != 1 || got.AllowedHosts[0] != v.AllowedHosts[0] {
		t.Fatal("settings lost", err)
	}
	if _, err := s.db.Exec("DELETE FROM user_quotas WHERE user_id=?", DefaultUser); err != nil {
		t.Fatal(err)
	}
	if err := reserve("d", "5"); err == nil {
		t.Fatal("missing default failed open")
	}
	if err := reserve("c", "6"); !errors.Is(err, ErrRate) {
		t.Fatal("explicit quota lost", err)
	}
	if _, err := s.db.Exec("UPDATE gateway_settings SET value='corrupt'"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Network(); err == nil {
		t.Fatal("corrupt settings silently disabled proxy")
	}
}

func openUsageStore(t *testing.T, path string) *Store {
	t.Helper()
	db, err := Open(path, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestLegacyMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(schema + `
 UPDATE user_quotas SET daily=42 WHERE user_id='_default';
 INSERT INTO model_requests VALUES('r','u','child','root','key',0);
 INSERT INTO attempts(id,request_id,account_id,engine,auth_kind,created_at,status,usage_source,cost_micros) VALUES
 ('historic','r','sub','codex','oauth_subscription',1,'succeeded','estimated',0),
 ('paid','r','key','codex','api_key',2,'succeeded','provider_exact',7),
 ('pending','r','key','codex','api_key',3,'reserved','estimated',0);
 INSERT INTO ledger_entries VALUES('pending','u','reserve',9);`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for range 2 {
		s := openUsageStore(t, path)
		q, err := s.DefaultQuota()
		if err != nil || q.DailyAPIMicros != 42 {
			t.Fatal(q, err)
		}
		u, err := s.QueryUsage(contract.UsageFilter{UserID: "u", RootTurnID: "root"})
		if err != nil || len(u.Attempts) != 3 || u.Attempts[0].BudgetChargeMicros != 0 || u.CostMicros != 7 || u.BudgetChargeMicros != 7 || u.ReservedMicros != 9 || u.UnpricedAttempts != 1 {
			t.Fatal(u, err)
		}
		s.Close()
	}
}

func TestConcurrentOAuthLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	stores := []*Store{openUsageStore(t, path), openUsageStore(t, path)}
	db := stores[0]
	q := contract.UserQuota{RequestsPerMinute: -1, Rolling5hMicros: contract.Int64Ptr(40), RootBudgetMicros: contract.Int64Ptr(20), MaxParallelRequests: contract.IntPtr(-1)}
	if err := db.SyncUserQuota(DefaultUser, q); err != nil {
		t.Fatal(err)
	}
	a := Account{ID: "sub", Engine: contract.EngineCodex, Auth: contract.AuthOAuthSubscription, Metadata: Metadata{ReserveMicros: 10}}
	a.Metadata.Shared5hMicros = contract.Int64Ptr(100)
	a.Metadata.OwnerReservePercent = 30
	var wg sync.WaitGroup
	for i := range 120 {
		wg.Go(func() {
			id := fmt.Sprint(i)
			user, root := fmt.Sprintf("u%d", i%2), fmt.Sprintf("r%d", i%6)
			_, err := stores[i/2%2].Reserve(Request{ID: id, IdempotencyKey: id, Claims: contract.LeaseClaims{UserID: user, UserRole: "member", TurnID: id, RootTurnID: root}}, a)
			if err != nil && !errors.Is(err, ErrQuota) && !errors.Is(err, ErrCapacity) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	u, err := db.QueryUsage(contract.UsageFilter{})
	if err != nil || u.ReservedMicros != 70 || len(u.Attempts) != 7 || len(u.ByUser) != 2 {
		t.Fatal(u, err)
	}
	for _, b := range u.ByUser {
		if b.ReservedMicros > 40 {
			t.Fatal(b)
		}
	}
	byRoot := map[string]int64{}
	for _, attempt := range u.Attempts {
		byRoot[attempt.RootTurnID] += attempt.ReservedMicros
		if byRoot[attempt.RootTurnID] > 20 {
			t.Fatal(byRoot)
		}
	}
	r := Request{ID: "admin", IdempotencyKey: "admin", Claims: contract.LeaseClaims{UserID: "admin", UserRole: "admin", TurnID: "a", RootTurnID: "a"}}
	if _, err := db.Reserve(r, a); err != nil {
		t.Fatal(err)
	}
}

func TestPolicyCountersAndWindowExpiry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	s := openUsageStore(t, path)
	q, _ := contract.PresetQuota(contract.PresetTrusted)
	q.RequestsPerMinute = -1
	q.Revision = 99
	q.AllowedModels = []string{"codex:gpt-6"}
	q.MaxParallelRequests = contract.IntPtr(1)
	q.Rolling5hMicros = contract.Int64Ptr(10)
	q.Rolling7dMicros = contract.Int64Ptr(10)
	if err := s.SyncUserQuota("u", q); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = openUsageStore(t, path)
	got, err := readQuota(s.db, "u")
	if err != nil || !reflect.DeepEqual(got, q) {
		t.Fatal(got, err)
	}
	a := Account{ID: "sub", Engine: contract.EngineCodex, Auth: contract.AuthOAuthSubscription, Metadata: Metadata{ReserveMicros: 10}}
	r := Request{ID: "1", IdempotencyKey: "1", Claims: contract.LeaseClaims{UserID: "u", TurnID: "child", RootTurnID: "root", Model: "gpt-6", UserRole: "user"}}
	h, err := s.Reserve(r, a)
	if err != nil {
		t.Fatal(err)
	}
	r.ID, r.IdempotencyKey = "2", "2"
	expect := func(code, window string) *Denied {
		t.Helper()
		_, err := s.Reserve(r, a)
		d, ok := errors.AsType[*Denied](err)
		if !ok || d.Code != code || d.Window != window {
			t.Fatal(err, d)
		}
		return d
	}
	expect(contract.ErrCodeConcurrencyExceeded, "")
	if err = s.Settle(h.ID, Result{Status: "succeeded", InputTokens: 1, OutputTokens: 1}); err != nil {
		t.Fatal(err)
	}
	expect(contract.ErrCodeQuotaWindowExceeded, "rolling_5h")
	then := time.Now().UTC().Add(-6 * time.Hour)
	if _, err = s.db.Exec("UPDATE attempts SET created_at=?", then.UnixNano()); err != nil {
		t.Fatal(err)
	}
	if d := expect(contract.ErrCodeQuotaWindowExceeded, "rolling_7d"); !d.NextReleaseAt.Equal(then.Add(7 * 24 * time.Hour)) {
		t.Fatal(d)
	}
	q.Rolling7dMicros = contract.Int64Ptr(-1)
	q.Rolling30dMicros = contract.Int64Ptr(0)
	if err = s.SyncUserQuota("u", q); err != nil {
		t.Fatal(err)
	}
	expect(contract.ErrCodeQuotaWindowExceeded, "rolling_30d")
	q.Rolling30dMicros = contract.Int64Ptr(-1)
	if err = s.SyncUserQuota("u", q); err != nil {
		t.Fatal(err)
	}
	a.Metadata.Shared7dMicros = contract.Int64Ptr(10)
	expect(contract.ErrCodeCapacityUnavailable, "")
	a.Metadata.Shared7dMicros = nil
	h, err = s.Reserve(r, a)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.QueryQuotaSnapshot("u")
	if err != nil || !v.Requests.Unlimited || v.Windows[0].ReservedMicros != 10 || v.Windows[0].UsedMicros != 0 || !v.Windows[1].Unlimited {
		t.Fatal(v, err)
	}
	r.ID, r.IdempotencyKey = "3", "3"
	q.RequestsPerMinute = 1
	if err = s.SyncUserQuota("u", q); err != nil {
		t.Fatal(err)
	}
	d := expect(contract.ErrCodeRateLimited, "")
	if d.RetryAfterSeconds < 59 || d.RetryAfterSeconds > 60 {
		t.Fatal(d)
	}
	if err = s.Settle(h.ID, Result{Status: "failed"}); err != nil {
		t.Fatal(err)
	}
}

func TestAPIBudgetsExcludeSubscriptionHolds(t *testing.T) {
	s := openUsageStore(t, filepath.Join(t.TempDir(), "gateway.db"))
	q := contract.UserQuota{DailyAPIMicros: 10, RootTurnAPIMicros: -1, RequestsPerMinute: -1, Rolling5hMicros: contract.Int64Ptr(30), AllowAPIFallback: true}
	if err := s.SyncUserQuota("u", q); err != nil {
		t.Fatal(err)
	}
	a := Account{ID: "sub", Engine: contract.EngineCodex, Auth: contract.AuthOAuthSubscription, Metadata: Metadata{ReserveMicros: 10}}
	reserve := func(id string) error {
		_, err := s.Reserve(Request{ID: id, IdempotencyKey: id, Claims: contract.LeaseClaims{UserID: "u", TurnID: "turn", RootTurnID: "root"}}, a)
		return err
	}
	if err := reserve("sub"); err != nil {
		t.Fatal(err)
	}
	a.ID, a.Auth = "api", contract.AuthAPIKey
	if err := reserve("api"); err != nil {
		t.Fatal(err)
	}
	if d, ok := errors.AsType[*Denied](reserve("blocked")); !ok || d.Window != "daily_api" || d.NextReleaseAt.Hour() != 0 || d.NextReleaseAt.IsZero() {
		t.Fatal(d)
	}
	q.DailyAPIMicros = -1
	q.RootTurnAPIMicros = 10
	if err := s.SyncUserQuota("u", q); err != nil {
		t.Fatal(err)
	}
	if d, ok := errors.AsType[*Denied](reserve("blocked")); !ok || d.Code != contract.ErrCodeQuotaRootExceeded {
		t.Fatal(d)
	}
}
