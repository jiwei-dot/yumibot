package store

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/pricing"
)

// DSHBaseURL is the only destination for DeepSeek account tokens.
const DSHBaseURL = "https://api.deepseek.com"

type Pool struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Metadata is intentionally typed. Never accept arbitrary secret-bearing JSON.
type Metadata struct {
	contract.AccountBudgetConfig
	Label                  string `json:"label,omitempty"`
	ReserveMicros          int64  `json:"reserve_micros,omitempty"`
	InputMicrosPerMillion  int64  `json:"input_micros_per_million,omitempty"`
	OutputMicrosPerMillion int64  `json:"output_micros_per_million,omitempty"`
}

func (a Account) priceMeta() pricing.AccountMeta {
	m := a.Metadata
	return pricing.AccountMeta{Auth: a.Auth, ReserveMicros: m.ReserveMicros, InputMicrosPerMillion: m.InputMicrosPerMillion, OutputMicrosPerMillion: m.OutputMicrosPerMillion}
}

func (a Account) Accessible(role string) bool {
	return a.Metadata.AccessScope != contract.AccessOwnerOnly || role == "admin" || role == ""
}

type Account struct {
	ID            string              `json:"id"`
	PoolID        string              `json:"pool_id"`
	Engine        contract.EngineKind `json:"engine_family"`
	Auth          contract.AuthKind   `json:"auth_kind"`
	Priority      int                 `json:"priority"`
	BaseURL       string              `json:"base_url"`
	Metadata      Metadata            `json:"metadata"`
	Status        string              `json:"status"`
	CooldownUntil time.Time           `json:"cooldown_until,omitzero"`
	UpdatedAt     time.Time           `json:"updated_at"`
}

const (
	Healthy   = "healthy"
	Disabled  = "disabled"
	Unhealthy = "unhealthy"
)

type Credential struct {
	AntigravitySlot  string    `json:"antigravity_slot,omitempty"`
	ClientSecret     string    `json:"client_secret,omitempty"`
	ChatGPTAccountID string    `json:"chatgpt_account_id,omitempty"`
	TokenURL         string    `json:"token_url,omitempty"`
	ClientID         string    `json:"client_id,omitempty"`
	APIKey           string    `json:"api_key,omitempty"`
	AccessToken      string    `json:"access_token,omitempty"`
	RefreshToken     string    `json:"refresh_token,omitempty"`
	ExpiresAt        time.Time `json:"expires_at,omitzero"`
}

func (Credential) String() string { return "[credential]" }

func (Credential) GoString() string { return "[credential]" }

var ErrInvalid = errors.New("invalid account configuration")
var ErrChanged = errors.New("account changed")

func (s *Store) PutPool(p Pool) error {
	if p.ID == "" || p.Name == "" {
		return ErrInvalid
	}
	_, err := s.db.Exec("INSERT INTO account_pools VALUES(?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name", p.ID, p.Name)
	return err
}

func (s *Store) Pools() ([]Pool, error) {
	rows, err := s.db.Query("SELECT id,name FROM account_pools ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Pool{}
	for rows.Next() {
		var p Pool
		if err = rows.Scan(&p.ID, &p.Name); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) DeletePool(id string) error {
	return changed(s.db.Exec("DELETE FROM account_pools WHERE id=?", id))
}

func (s *Store) DeleteAccount(id string) error {
	return changed(s.db.Exec("DELETE FROM accounts WHERE id=?", id))
}

func changed(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return ErrChanged
	}
	return err
}

func (a Account) binding() []byte {
	b, _ := json.Marshal([]string{a.ID, string(a.Engine), string(a.Auth), a.BaseURL})
	return b
}

func (s *Store) seal(a Account, c Credential) ([]byte, error) {
	if strings.ContainsAny(c.APIKey+c.AccessToken+c.RefreshToken+c.ClientSecret+c.ChatGPTAccountID, "\r\n\x00") {
		return nil, ErrInvalid
	}
	if a.Engine == contract.EngineAntigravity && a.Auth == contract.AuthOAuthSubscription {
		if c != (Credential{AntigravitySlot: a.ID}) {
			return nil, ErrInvalid
		}
	} else if c.AntigravitySlot != "" {
		return nil, ErrInvalid
	}
	if a.Engine == contract.EngineDSH {
		switch a.Auth {
		case contract.AuthOAuthSubscription:
			if a.BaseURL != DSHBaseURL || c != (Credential{AccessToken: c.AccessToken}) || strings.TrimSpace(c.AccessToken) == "" {
				return nil, ErrInvalid
			}
		case contract.AuthAPIKey:
			if c != (Credential{APIKey: c.APIKey}) || strings.TrimSpace(c.APIKey) == "" {
				return nil, ErrInvalid
			}
		}
	}
	switch a.Auth {
	case contract.AuthAPIKey:
		if c.APIKey == "" || c.AccessToken != "" || c.RefreshToken != "" {
			return nil, ErrInvalid
		}
	case contract.AuthOAuthSubscription:
		if c.APIKey != "" || (c.AccessToken == "" && c.AntigravitySlot == "") {
			return nil, ErrInvalid
		}
	default:
		return nil, ErrInvalid
	}
	b, err := json.Marshal(c)
	if err != nil {
		return nil, ErrInvalid
	}
	return s.box.Seal(nil, nil, b, a.binding()), nil
}

// A nil credential edits only non-sensitive fields. Moving a credential to a
// different destination or engine always requires supplying the secret anew.
func (s *Store) PutAccount(a Account, c *Credential) error {
	if a.Status == "" {
		a.Status = Healthy
	}
	if a.ID == "" || a.PoolID == "" || a.BaseURL == "" || (a.Status != Healthy && a.Status != Unhealthy && a.Status != Disabled) {
		return ErrInvalid
	}
	switch a.Engine {
	case contract.EngineClaude, contract.EngineCodex, contract.EngineGrok, contract.EngineAntigravity, contract.EngineDSH:
	default:
		return ErrInvalid
	}
	m := a.Metadata
	if m.InputMicrosPerMillion < 0 || m.OutputMicrosPerMillion < 0 || m.ReserveMicros < 0 ||
		(m.AccessScope != "" && m.AccessScope != contract.AccessShared && m.AccessScope != contract.AccessOwnerOnly) ||
		m.OwnerReservePercent < 0 || m.OwnerReservePercent > 100 || m.MaxParallelRequests < 0 ||
		(m.Shared5hMicros != nil && *m.Shared5hMicros < -1) || (m.Shared7dMicros != nil && *m.Shared7dMicros < -1) {
		return ErrInvalid
	}
	data, _ := json.Marshal(m)
	until := int64(0)
	if !a.CooldownUntil.IsZero() {
		until = a.CooldownUntil.UnixMilli()
	}
	now := time.Now().UnixNano()
	if c == nil {
		return changed(s.db.Exec(`UPDATE accounts SET pool_id=?,priority=?,metadata_json=?,status=?,cooldown_until=?,updated_at=?
 WHERE id=? AND engine_family=? AND auth_kind=? AND base_url=?`, a.PoolID, a.Priority, string(data), a.Status, until, now, a.ID, a.Engine, a.Auth, a.BaseURL))
	}
	enc, err := s.seal(a, *c)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO accounts VALUES(?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(id) DO UPDATE SET pool_id=excluded.pool_id,engine_family=excluded.engine_family,
 auth_kind=excluded.auth_kind,priority=excluded.priority,base_url=excluded.base_url,
 credential_enc=excluded.credential_enc,metadata_json=excluded.metadata_json,
 status=excluded.status,cooldown_until=excluded.cooldown_until,updated_at=excluded.updated_at`,
		a.ID, a.PoolID, a.Engine, a.Auth, a.Priority, a.BaseURL, enc, string(data), a.Status, until, now)
	return err
}

const accountSelect = `SELECT id,pool_id,engine_family,auth_kind,priority,base_url,metadata_json,status,cooldown_until,updated_at FROM accounts`

func scanAccount(row interface{ Scan(...any) error }) (Account, error) {
	var a Account
	var m string
	var until, updated int64
	if err := row.Scan(&a.ID, &a.PoolID, &a.Engine, &a.Auth, &a.Priority, &a.BaseURL, &m, &a.Status, &until, &updated); err != nil {
		return Account{}, err
	}
	if err := json.Unmarshal([]byte(m), &a.Metadata); err != nil {
		return Account{}, ErrInvalid
	}
	if a.Metadata.AccessScope == "" {
		a.Metadata.AccessScope = contract.AccessShared
	}
	if until != 0 {
		a.CooldownUntil = time.UnixMilli(until).UTC()
	}
	a.UpdatedAt = time.Unix(0, updated).UTC()
	return a, nil
}

func (s *Store) Account(id string) (Account, error) {
	return scanAccount(s.db.QueryRow(accountSelect+" WHERE id=?", id))
}

func (s *Store) Accounts(engine contract.EngineKind) ([]Account, error) {
	rows, err := s.db.Query(accountSelect+` WHERE ?='' OR engine_family=? ORDER BY priority DESC,id`, engine, engine)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Account{}
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) Credential(a Account) (Credential, []byte, error) {
	// Scheduling supplies only healthy accounts. A C1 probe can inspect an
	// unhealthy account without enabling it. Reject stale status snapshots.
	var enc []byte
	err := s.db.QueryRow("SELECT credential_enc FROM accounts WHERE id=? AND status=?", a.ID, cmp.Or(a.Status, Healthy)).Scan(&enc)
	if err != nil {
		return Credential{}, nil, err
	}
	b, err := s.box.Open(nil, nil, enc, a.binding())
	var c Credential
	if err != nil || json.Unmarshal(b, &c) != nil {
		return Credential{}, nil, ErrInvalid
	}
	return c, enc, nil
}

// Rotate uses the previous ciphertext as a compare-and-swap version so a
// delayed refresh cannot overwrite an administrator's credential replacement.
func (s *Store) Rotate(a Account, version []byte, c Credential) error {
	enc, err := s.seal(a, c)
	if err != nil {
		return err
	}
	return changed(s.db.Exec("UPDATE accounts SET credential_enc=?, updated_at=? WHERE id=? AND credential_enc=?", enc, time.Now().UnixNano(), a.ID, version))
}

func (s *Store) Cooldown(id string, until time.Time) error {
	return changed(s.db.Exec("UPDATE accounts SET cooldown_until=max(cooldown_until,?), updated_at=? WHERE id=?", until.UnixMilli(), time.Now().UnixNano(), id))
}

func (s *Store) MarkUnhealthy(id string) error {
	_, err := s.db.Exec("UPDATE accounts SET status=?,updated_at=? WHERE id=? AND status=?", Unhealthy, time.Now().UnixNano(), id, Healthy)
	return err
}

func (s *Store) CheckPool(id string) error {
	var found string
	return s.db.QueryRow("SELECT id FROM account_pools WHERE id=?", id).Scan(&found)
}
