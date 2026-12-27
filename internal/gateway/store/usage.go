package store

import (
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jiwei/agent-sandbox/internal/contract"
)

var (
	ErrQuota     = errors.New("API budget exhausted")
	ErrRate      = errors.New("request rate exceeded")
	ErrDuplicate = errors.New("duplicate model request")
	ErrOverrun   = errors.New("provider charge exceeded configured reservation")
)

const DefaultUser = "_default"

func (s *Store) DefaultQuota() (contract.UserQuota, error) {
	var q contract.UserQuota
	err := s.db.QueryRow("SELECT daily,root_limit,rpm FROM user_quotas WHERE user_id=?", DefaultUser).Scan(&q.DailyAPIMicros, &q.RootTurnAPIMicros, &q.RequestsPerMinute)
	return q, err
}

func (s *Store) SyncUserQuota(user string, q contract.UserQuota) error {
	if user == "" || q.DailyAPIMicros < 0 || q.RootTurnAPIMicros < 0 || q.RequestsPerMinute < 0 {
		return ErrInvalid
	}
	_, err := s.db.Exec(`INSERT INTO user_quotas VALUES(?,?,?,?) ON CONFLICT(user_id)
 DO UPDATE SET daily=excluded.daily,root_limit=excluded.root_limit,rpm=excluded.rpm`, user, q.DailyAPIMicros, q.RootTurnAPIMicros, q.RequestsPerMinute)
	return err
}

func (s *Store) ResetUserQuota(user string) error {
	if user == "" || user == DefaultUser || user == "default" {
		return ErrInvalid
	}
	_, err := s.db.Exec("DELETE FROM user_quotas WHERE user_id=?", user)
	return err
}

type Request struct {
	ID, IdempotencyKey string
	Claims             contract.LeaseClaims
}

type Attempt struct {
	ID       string
	Reserved int64
}

type Result struct {
	Status, ProviderRequestID             string
	InputTokens, OutputTokens, CostMicros int64
	Exact                                 bool
}

// Reserve persists one hold per upstream attempt. Only gateway-generated IDs
// can continue an existing request. A client key cannot bypass quota checks.
func (s *Store) Reserve(r Request, a Account) (Attempt, error) {
	var empty Attempt
	tx, err := s.db.Begin()
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	c := r.Claims
	var q contract.UserQuota
	if err = tx.QueryRow(`SELECT daily,root_limit,rpm FROM user_quotas
 WHERE user_id IN (?,?) ORDER BY user_id=? DESC LIMIT 1`, c.UserID, DefaultUser, c.UserID).Scan(&q.DailyAPIMicros, &q.RootTurnAPIMicros, &q.RequestsPerMinute); err != nil {
		return empty, err
	}
	if c.UserID == "" || c.UserID == DefaultUser || r.ID == "" || r.IdempotencyKey == "" || c.TurnID == "" || c.RootTurnID == "" {
		return empty, ErrInvalid
	}
	var existing string
	err = tx.QueryRow("SELECT id FROM model_requests WHERE user_id=? AND turn_id=? AND idempotency_key=?", c.UserID, c.TurnID, r.IdempotencyKey).Scan(&existing)
	if err != nil && err != sql.ErrNoRows {
		return empty, err
	}
	if existing != "" && existing != r.ID {
		return empty, ErrDuplicate
	}
	now := time.Now().UTC()
	var count int
	err = tx.QueryRow(`SELECT count(*) FROM attempts a JOIN model_requests r ON r.id=a.request_id
 WHERE r.user_id=? AND a.created_at>?`, c.UserID, now.Add(-time.Minute).UnixNano()).Scan(&count)
	if err != nil {
		return empty, err
	}
	if count >= q.RequestsPerMinute {
		return empty, ErrRate
	}
	hold := Attempt{ID: uuid.NewString()}
	source := contract.UsageEstimated
	switch a.Auth {
	case contract.AuthAPIKey:
		source = contract.UsageProviderExact
		hold.Reserved = a.Metadata.ReserveMicros
		if hold.Reserved <= 0 {
			return empty, ErrInvalid
		}
		var daily, root int64
		// Unsettled attempts retain their full hold across crashes. Settlement
		// replaces it with the actual charge, attributed to the UTC start day.
		err = tx.QueryRow(`SELECT
 coalesce(sum(cost) FILTER (WHERE created_at>=?),0),
 coalesce(sum(cost) FILTER (WHERE root_turn_id=?),0)
 FROM (SELECT a.created_at,r.root_turn_id,
 CASE WHEN a.status='reserved' THEN l.amount ELSE a.cost_micros END cost
 FROM model_requests r JOIN attempts a ON a.request_id=r.id
 JOIN ledger_entries l ON l.attempt_id=a.id AND l.type='reserve'
 WHERE r.user_id=? AND (a.created_at>=? OR r.root_turn_id=?))`,
			now.Truncate(24*time.Hour).UnixNano(), c.RootTurnID, c.UserID, now.Truncate(24*time.Hour).UnixNano(), c.RootTurnID).Scan(&daily, &root)
		if err != nil {
			return empty, err
		}
		if hold.Reserved > q.DailyAPIMicros-daily || hold.Reserved > q.RootTurnAPIMicros-root {
			return empty, ErrQuota
		}
	case contract.AuthOAuthSubscription:
	default:
		return empty, ErrInvalid
	}
	if existing == "" {
		_, err = tx.Exec("INSERT INTO model_requests VALUES(?,?,?,?,?,?)", r.ID, c.UserID, c.TurnID, c.RootTurnID, r.IdempotencyKey, hold.Reserved)
	} else {
		err = changed(tx.Exec(`UPDATE model_requests SET reserved_cost=? WHERE id=? AND root_turn_id=?
 AND NOT EXISTS(SELECT 1 FROM attempts WHERE request_id=? AND (status IN ('reserved','succeeded') OR cost_micros>0))`, hold.Reserved, r.ID, c.RootTurnID, r.ID))
	}
	if err != nil {
		return empty, err
	}
	_, err = tx.Exec(`INSERT INTO attempts(id,request_id,account_id,engine,auth_kind,created_at,status,usage_source)
 VALUES(?,?,?,?,?,?,'reserved',?)`, hold.ID, r.ID, a.ID, a.Engine, a.Auth, now.UnixNano(), source)
	if err != nil {
		return empty, err
	}
	_, err = tx.Exec("INSERT INTO ledger_entries VALUES(?,?,'reserve',?)", hold.ID, c.UserID, hold.Reserved)
	if err != nil {
		return empty, err
	}
	return hold, tx.Commit()
}

// Settle finalizes the attempt once, including a zero-cost release. It does
// not use the original request context, which may already have been canceled.
func (s *Store) Settle(id string, result Result) error {
	if result.Status == "" || result.Status == "reserved" || result.InputTokens < 0 || result.OutputTokens < 0 || result.CostMicros < 0 {
		return ErrInvalid
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var user, status, request string
	var auth contract.AuthKind
	var reserved int64
	err = tx.QueryRow(`SELECT l.user_id,l.amount,a.status,a.auth_kind,a.request_id FROM attempts a
 JOIN ledger_entries l ON l.attempt_id=a.id WHERE a.id=? AND l.type='reserve'`, id).Scan(&user, &reserved, &status, &auth, &request)
	if err != nil || status != "reserved" {
		return err
	}
	source := contract.UsageEstimated
	if auth == contract.AuthAPIKey || result.Exact {
		source = contract.UsageProviderExact
	}
	if auth != contract.AuthAPIKey {
		result.CostMicros = 0
	}
	_, err = tx.Exec(`UPDATE attempts SET status=?,provider_request_id=?,usage_source=?,input_tokens=?,output_tokens=?,cost_micros=? WHERE id=?`,
		result.Status, result.ProviderRequestID, source, result.InputTokens, result.OutputTokens, result.CostMicros, id)
	if err != nil {
		return err
	}
	typ := "settle"
	if result.CostMicros == 0 && result.Status != "succeeded" {
		typ = "release"
	}
	if _, err = tx.Exec("INSERT INTO ledger_entries VALUES(?,?,?,?)", id, user, typ, result.CostMicros); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE model_requests SET reserved_cost=0 WHERE id=?", request); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	// Preserve real bills even on operator pricing errors. Stop further traffic.
	if result.CostMicros > reserved {
		return ErrOverrun
	}
	return nil
}

func (s *Store) QueryUsage(f contract.UsageFilter) (contract.UsageSummary, error) {
	out := contract.UsageSummary{Attempts: []contract.AttemptSummary{}}
	query := `SELECT a.id,r.id,r.turn_id,a.account_id,a.provider_request_id,a.engine,a.auth_kind,a.usage_source,
 a.input_tokens,a.output_tokens,a.cost_micros,a.status FROM attempts a
 JOIN model_requests r ON r.id=a.request_id WHERE 1=1`
	var args []any
	if f.UserID != "" {
		query += " AND r.user_id=?"
		args = append(args, f.UserID)
	}
	if f.RootTurnID != "" {
		query += " AND r.root_turn_id=?"
		args = append(args, f.RootTurnID)
	}
	if f.TurnID != "" {
		query += " AND r.turn_id=?"
		args = append(args, f.TurnID)
	}
	if !f.From.IsZero() {
		query += " AND a.created_at>=?"
		args = append(args, f.From.UnixNano())
	}
	if !f.Until.IsZero() {
		query += " AND a.created_at<?"
		args = append(args, f.Until.UnixNano())
	}
	rows, err := s.db.Query(query+" ORDER BY a.created_at,a.rowid", args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var a contract.AttemptSummary
		if err = rows.Scan(&a.ID, &a.RequestID, &a.TurnID, &a.AccountID, &a.ProviderRequestID, &a.Engine, &a.AuthKind, &a.UsageSource, &a.InputTokens, &a.OutputTokens, &a.CostMicros, &a.Status); err != nil {
			return out, err
		}
		out.InputTokens += a.InputTokens
		out.OutputTokens += a.OutputTokens
		out.CostMicros += a.CostMicros
		out.Attempts = append(out.Attempts, a)
	}
	return out, rows.Err()
}
