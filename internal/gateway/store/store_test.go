package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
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
