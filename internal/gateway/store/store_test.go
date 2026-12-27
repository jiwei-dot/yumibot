package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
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
