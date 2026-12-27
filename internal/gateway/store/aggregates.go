package store

import (
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

func timestamp(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}

func (s *Store) RecordDenial(c contract.LeaseClaims, d contract.TurnDenial) error {
	if c.TurnID == "" || c.UserID == "" || d.Code == "" {
		return ErrInvalid
	}
	if d.OccurredAt.IsZero() {
		d.OccurredAt = time.Now().UTC()
	}
	var next int64
	if !d.NextReleaseAt.IsZero() {
		next = d.NextReleaseAt.UnixNano()
	}
	_, err := s.db.Exec(`INSERT INTO turn_denials VALUES(?,?,?,?,?,?,?,?)
 ON CONFLICT(turn_id) DO UPDATE SET code=excluded.code,window=excluded.window,
 retry_after_seconds=excluded.retry_after_seconds,next_release_at=excluded.next_release_at,occurred_at=excluded.occurred_at
 WHERE turn_denials.user_id=excluded.user_id AND turn_denials.occurred_at<=excluded.occurred_at`, c.TurnID, c.RootTurnID, c.UserID, d.Code, d.Window, d.RetryAfterSeconds, next, d.OccurredAt.UnixNano())
	return err
}

func (s *Store) QueryTurnDenial(turn string) (*contract.TurnDenial, error) {
	var d contract.TurnDenial
	var next, occurred int64
	err := s.db.QueryRow("SELECT code,window,retry_after_seconds,next_release_at,occurred_at FROM turn_denials WHERE turn_id=?", turn).Scan(&d.Code, &d.Window, &d.RetryAfterSeconds, &next, &occurred)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	d.NextReleaseAt, d.OccurredAt = timestamp(next), timestamp(occurred)
	return &d, err
}

const totals = `coalesce(sum(input_tokens),0),coalesce(sum(cached_input_tokens),0),coalesce(sum(cache_creation_tokens),0),
 coalesce(sum(output_tokens),0),coalesce(sum(reasoning_tokens),0),coalesce(sum(cost_micros),0),
 coalesce(sum(equivalent_cost_micros),0),coalesce(sum(budget_charge_micros),0)`
const holds = `coalesce(sum(reserved_micros) FILTER (WHERE status='reserved'),0)`

func (s *Store) QueryTurnUsage(user, root string) (contract.TurnUsageSummary, error) {
	var u contract.TurnUsageSummary
	if user == "" || root == "" {
		return u, ErrInvalid
	}
	u.RootTurnID = root
	var updated int64
	err := s.db.QueryRow("SELECT "+totals+","+holds+`,count(*),coalesce(max(max(created_at,settled_at)),0),
 CASE WHEN count(DISTINCT nullif(cost_source,''))=1 THEN max(cost_source) ELSE '' END
 FROM attempts WHERE user_id=? AND root_turn_id=?`, user, root).Scan(&u.InputTokens, &u.CachedInputTokens, &u.CacheCreationTokens, &u.OutputTokens, &u.ReasoningTokens, &u.APICostMicros, &u.EquivalentCostMicros, &u.BudgetChargeMicros, &u.ReservedMicros, &u.Attempts, &updated, &u.CostSource)
	u.UpdatedAt = timestamp(updated)
	return u, err
}

func (s *Store) QueryQuotaSnapshot(user string) (contract.QuotaSnapshot, error) {
	var v contract.QuotaSnapshot
	if user == "" {
		return v, ErrInvalid
	}
	tx, err := s.db.Begin()
	if err != nil {
		return v, err
	}
	defer tx.Rollback()
	q, err := effectiveQuota(tx, user)
	if err != nil {
		return v, err
	}
	v.AsOf = time.Now().UTC()
	v.Status, v.Preset = q.Status, q.Preset
	if v.Status == "" {
		v.Status = contract.UserActive
	}
	v.Requests.Limit = q.RequestsPerMinute
	v.Requests.Unlimited = q.RequestsPerMinute < 0
	v.ActiveRoots.Unlimited = q.MaxActiveRoots == nil || *q.MaxActiveRoots < 0
	if q.MaxActiveRoots != nil {
		v.ActiveRoots.Limit = *q.MaxActiveRoots
	}
	err = tx.QueryRow(`SELECT count(*) FILTER(WHERE created_at>?),count(DISTINCT root_turn_id) FILTER(WHERE status='reserved')
 FROM attempts WHERE user_id=? AND created_at>?`, v.AsOf.Add(-time.Minute).UnixNano(), user, v.AsOf.Add(-parallelTTL).UnixNano()).Scan(&v.Requests.Used, &v.ActiveRoots.Used)
	if err != nil {
		return v, err
	}
	// The snapshot has no root parameter. Show the latest root's budget,
	// keeping its descendants together and unrelated roots out of the sum.
	var root string
	if q.RootBudgetMicros != nil {
		err = tx.QueryRow("SELECT root_turn_id FROM attempts WHERE user_id=? ORDER BY created_at DESC LIMIT 1", user).Scan(&root)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return v, err
		}
	}
	for _, w := range windows(q) {
		if w.limit == nil || w.kind == "root_api" {
			continue
		}
		snap, err := w.measure(tx, v.AsOf, user, root, "")
		if err != nil {
			return v, err
		}
		v.Windows = append(v.Windows, snap)
	}
	t := &v.Today
	err = tx.QueryRow("SELECT "+totals+" FROM attempts WHERE user_id=? AND created_at>=?", user, v.AsOf.Truncate(24*time.Hour).UnixNano()).Scan(&t.InputTokens, &t.CachedInputTokens, &t.CacheCreationTokens, &t.OutputTokens, &t.ReasoningTokens, &t.APICostMicros, &t.EquivalentCostMicros, &t.BudgetChargeMicros)
	return v, err
}

func usageWhere(f contract.UsageFilter) (string, []any) {
	query := " FROM attempts a JOIN model_requests r ON r.id=a.request_id WHERE 1=1"
	var args []any
	for _, k := range []struct{ column, value string }{{"a.user_id", f.UserID}, {"a.root_turn_id", f.RootTurnID}, {"r.turn_id", f.TurnID}, {"a.engine", string(f.Engine)}, {"a.model", f.Model}} {
		if k.value != "" {
			query += " AND " + k.column + "=?"
			args = append(args, k.value)
		}
	}
	if !f.From.IsZero() {
		query += " AND a.created_at>=?"
		args = append(args, f.From.UnixNano())
	}
	if !f.Until.IsZero() {
		query += " AND a.created_at<?"
		args = append(args, f.Until.UnixNano())
	}
	return query, args
}

func buckets(tx *sql.Tx, key, where string, args []any) ([]contract.UsageBucket, error) {
	rows, err := tx.Query("SELECT "+key+",count(*),"+totals+","+holds+where+" GROUP BY "+key+" ORDER BY "+key, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []contract.UsageBucket
	for rows.Next() {
		var b contract.UsageBucket
		if err = rows.Scan(&b.Key, &b.Attempts, &b.InputTokens, &b.CachedInputTokens, &b.CacheCreationTokens, &b.OutputTokens, &b.ReasoningTokens, &b.APICostMicros, &b.EquivalentCostMicros, &b.BudgetChargeMicros, &b.ReservedMicros); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// QueryUsage aggregates over the entire filter. A cursor advances only the
// attempt page, in reverse insertion order (newest first), within the same
// read snapshot as totals.
func (s *Store) QueryUsage(f contract.UsageFilter) (contract.UsageSummary, error) {
	u := contract.UsageSummary{Attempts: []contract.AttemptSummary{}}
	if f.Limit < 0 {
		return u, ErrInvalid
	}
	if f.Limit == 0 {
		f.Limit = 50
	}
	f.Limit = min(f.Limit, 200)
	var cursor int64
	if f.Cursor != "" {
		n, err := strconv.ParseInt(f.Cursor, 10, 64)
		if err != nil || n <= 0 {
			return u, ErrInvalid
		}
		cursor = n
	}
	tx, err := s.db.Begin()
	if err != nil {
		return u, err
	}
	defer tx.Rollback()
	where, args := usageWhere(f)
	err = tx.QueryRow("SELECT "+totals+","+holds+`,
 count(*) FILTER(WHERE cost_source='unpriced' OR (cost_source='' AND status='succeeded' AND equivalent_cost_micros=0)),
 count(*) FILTER(WHERE usage_source='missing' OR (status='succeeded' AND input_tokens=0 AND output_tokens=0 AND cached_input_tokens=0 AND cache_creation_tokens=0))`+where, args...).Scan(
		&u.InputTokens, &u.CachedInputTokens, &u.CacheCreationTokens, &u.OutputTokens, &u.ReasoningTokens, &u.CostMicros, &u.EquivalentCostMicros, &u.BudgetChargeMicros, &u.ReservedMicros, &u.UnpricedAttempts, &u.UnmeteredAttempts)
	if err != nil {
		return u, err
	}
	for key, dest := range map[string]*[]contract.UsageBucket{"a.user_id": &u.ByUser, "a.engine": &u.ByEngine, "a.model": &u.ByModel} {
		if *dest, err = buckets(tx, key, where, args); err != nil {
			return u, err
		}
	}
	cursorClause := ""
	pageArgs := append([]any(nil), args...)
	if cursor > 0 {
		cursorClause = " AND a.rowid<?"
		pageArgs = append(pageArgs, cursor)
	}
	pageArgs = append(pageArgs, f.Limit+1)
	rows, err := tx.Query(`SELECT a.rowid,a.id,r.id,a.user_id,a.root_turn_id,r.turn_id,a.account_id,a.provider_request_id,a.engine,a.model,a.effort,a.auth_kind,a.usage_source,a.cost_source,
 a.input_tokens,a.cached_input_tokens,a.cache_creation_tokens,a.output_tokens,a.reasoning_tokens,a.cost_micros,a.equivalent_cost_micros,a.budget_charge_micros,a.reserved_micros,a.status,a.created_at,a.settled_at`+where+cursorClause+" ORDER BY a.rowid DESC LIMIT ?", pageArgs...)
	if err != nil {
		return u, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(u.Attempts) == f.Limit {
			u.NextCursor = strconv.FormatInt(cursor, 10)
			break
		}
		var a contract.AttemptSummary
		var created, settled int64
		if err = rows.Scan(&cursor, &a.ID, &a.RequestID, &a.UserID, &a.RootTurnID, &a.TurnID, &a.AccountID, &a.ProviderRequestID, &a.Engine, &a.Model, &a.Effort, &a.AuthKind, &a.UsageSource, &a.CostSource,
			&a.InputTokens, &a.CachedInputTokens, &a.CacheCreationTokens, &a.OutputTokens, &a.ReasoningTokens, &a.CostMicros, &a.EquivalentCostMicros, &a.BudgetChargeMicros, &a.ReservedMicros, &a.Status, &created, &settled); err != nil {
			return u, err
		}
		a.CreatedAt, a.SettledAt = timestamp(created), timestamp(settled)
		u.Attempts = append(u.Attempts, a)
	}
	return u, rows.Err()
}
