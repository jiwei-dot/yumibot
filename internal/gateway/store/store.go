// Package store owns the gateway's private database. No provider credential is
// passed to SQL until it has been sealed with the gateway's dedicated key.
package store

import (
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

type Store struct {
	db  *sql.DB
	box cipher.AEAD
	dir string
}

func Open(path string, key []byte) (*Store, error) {
	if len(key) != 32 {
		return nil, errors.New("gateway master key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(abs, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	err = f.Chmod(0600)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_txlock=immediate"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	// Serialize local writers. BEGIN IMMEDIATE also protects read/check/write
	// transactions if another connection opens the file during a restart.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, box: box, dir: filepath.Dir(abs)}
	if err = s.initialize(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Dir() string { return s.dir }

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) initialize() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(schema); err != nil {
		return err
	}
	var sealed []byte
	err = tx.QueryRow("SELECT value FROM key_check").Scan(&sealed)
	switch err {
	case sql.ErrNoRows:
		_, err = tx.Exec("INSERT INTO key_check VALUES (?)", s.box.Seal(nil, nil, nil, []byte("gateway key check")))
	case nil:
		if _, err = s.box.Open(nil, nil, sealed, []byte("gateway key check")); err != nil {
			return errors.New("gateway key mismatch")
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

const schema = `
CREATE TABLE IF NOT EXISTS key_check(value BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS gateway_settings(name TEXT PRIMARY KEY, value BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS account_pools(id TEXT PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS accounts(
 id TEXT PRIMARY KEY, pool_id TEXT NOT NULL REFERENCES account_pools(id),
 engine_family TEXT NOT NULL, auth_kind TEXT NOT NULL, priority INTEGER NOT NULL,
 base_url TEXT NOT NULL, credential_enc BLOB NOT NULL, metadata_json TEXT NOT NULL,
 status TEXT NOT NULL, cooldown_until INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS user_quotas(
 user_id TEXT PRIMARY KEY, daily INTEGER NOT NULL, root_limit INTEGER NOT NULL, rpm INTEGER NOT NULL
);
INSERT INTO user_quotas VALUES('_default',20000000,5000000,60) ON CONFLICT(user_id) DO NOTHING;
CREATE TABLE IF NOT EXISTS model_requests(
 id TEXT PRIMARY KEY, user_id TEXT NOT NULL, turn_id TEXT NOT NULL,
 root_turn_id TEXT NOT NULL, idempotency_key TEXT NOT NULL, reserved_cost INTEGER NOT NULL,
 UNIQUE(user_id,turn_id,idempotency_key)
);
CREATE TABLE IF NOT EXISTS attempts(
 id TEXT PRIMARY KEY, request_id TEXT NOT NULL REFERENCES model_requests(id),
 account_id TEXT NOT NULL, engine TEXT NOT NULL, auth_kind TEXT NOT NULL,
 created_at INTEGER NOT NULL, status TEXT NOT NULL, provider_request_id TEXT NOT NULL DEFAULT '',
 usage_source TEXT NOT NULL, input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
 cost_micros INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS ledger_entries(
 attempt_id TEXT NOT NULL REFERENCES attempts(id), user_id TEXT NOT NULL, type TEXT NOT NULL,
 amount INTEGER NOT NULL, PRIMARY KEY(attempt_id,type)
);
CREATE INDEX IF NOT EXISTS requests_user ON model_requests(user_id,root_turn_id);
CREATE INDEX IF NOT EXISTS attempts_request ON attempts(request_id,created_at);
CREATE INDEX IF NOT EXISTS attempts_time ON attempts(created_at);
`
