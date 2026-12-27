package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/pricing"
)

var (
	ErrQuota     = errors.New("budget exhausted")
	ErrRate      = errors.New("request rate exceeded")
	ErrCapacity  = errors.New("account capacity unavailable")
	ErrDuplicate = errors.New("duplicate model request")
	ErrOverrun   = errors.New("provider charge exceeded configured reservation")
)

const DefaultUser = "_default"
const parallelTTL = 15 * time.Minute

type queryer interface{ QueryRow(string, ...any) *sql.Row }

func readQuota(db queryer, user string) (contract.UserQuota, error) {
	var q contract.UserQuota
	var policy string
	err := db.QueryRow("SELECT daily,root_limit,rpm,policy_json FROM user_quotas WHERE user_id=?", user).Scan(&q.DailyAPIMicros, &q.RootTurnAPIMicros, &q.RequestsPerMinute, &policy)
	if err == nil {
		err = json.Unmarshal([]byte(policy), &q)
	}
	return q, err
}

func effectiveQuota(db queryer, user string) (contract.UserQuota, error) {
	q, err := readQuota(db, user)
	if errors.Is(err, sql.ErrNoRows) {
		return readQuota(db, DefaultUser)
	}
	if err != nil {
		return q, err
	}
	d, err := readQuota(db, DefaultUser)
	if errors.Is(err, sql.ErrNoRows) {
		return q, nil
	}
	if q.Rolling5hMicros == nil {
		q.Rolling5hMicros = d.Rolling5hMicros
	}
	if q.Rolling7dMicros == nil {
		q.Rolling7dMicros = d.Rolling7dMicros
	}
	if q.Rolling30dMicros == nil {
		q.Rolling30dMicros = d.Rolling30dMicros
	}
	if q.RootBudgetMicros == nil {
		q.RootBudgetMicros = d.RootBudgetMicros
	}
	if q.MaxParallelRequests == nil {
		q.MaxParallelRequests = d.MaxParallelRequests
	}
	if q.MaxActiveRoots == nil {
		q.MaxActiveRoots = d.MaxActiveRoots
	}
	return q, err
}

func (s *Store) DefaultQuota() (contract.UserQuota, error) { return readQuota(s.db, DefaultUser) }

func (s *Store) SyncUserQuota(user string, q contract.UserQuota) error {
	if user == "" || contract.ValidateQuota(q) != nil {
		return ErrInvalid
	}
	data, err := json.Marshal(q)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO user_quotas(user_id,daily,root_limit,rpm,policy_json) VALUES(?,?,?,?,?) ON CONFLICT(user_id)
 DO UPDATE SET daily=excluded.daily,root_limit=excluded.root_limit,rpm=excluded.rpm,policy_json=excluded.policy_json`, user, q.DailyAPIMicros, q.RootTurnAPIMicros, q.RequestsPerMinute, string(data))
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
	Status, ProviderRequestID              string
	InputTokens, OutputTokens              int64
	CachedInputTokens, CacheCreationTokens int64
	ReasoningTokens                        int64
	CostMicros                             int64 // Provider-reported charge only.
	Exact                                  bool
	// Uncertain means execution may have occurred without complete usage.
	Uncertain bool
}

type Denied struct {
	contract.TurnDenial
	cause error
}

func (d *Denied) Error() string { return d.Code }
func (d *Denied) Unwrap() error { return d.cause }

func deny(cause error, code, window string, now, next time.Time) *Denied {
	d := contract.TurnDenial{Code: code, Window: window, OccurredAt: now, NextReleaseAt: next}
	if next.After(now) {
		d.RetryAfterSeconds = int((next.Sub(now) + time.Second - 1) / time.Second)
	}
	return &Denied{d, cause}
}

func checkAccess(c contract.LeaseClaims, q contract.UserQuota, now time.Time) error {
	if q.Status == contract.UserDisabled {
		return deny(ErrQuota, contract.ErrCodeUserDisabled, "", now, time.Time{})
	}
	allowed := q.AllowedModels
	if len(allowed) == 0 || slices.Contains(allowed, string(c.Engine)) {
		return nil
	}
	if c.Model == "" || (!slices.Contains(allowed, c.Model) && !slices.Contains(allowed, string(c.Engine)+":"+c.Model)) {
		return deny(ErrQuota, contract.ErrCodeModelNotAllowed, "", now, time.Time{})
	}
	return nil
}

func allowsAPI(q contract.UserQuota) bool {
	// Legacy quotas have no fallback flag. Their daily/root API limits still apply.
	legacy := q.Preset == "" && q.Rolling5hMicros == nil && q.Rolling7dMicros == nil &&
		q.Rolling30dMicros == nil && q.RootBudgetMicros == nil &&
		q.MaxParallelRequests == nil && q.MaxActiveRoots == nil
	return q.AllowAPIFallback || legacy
}

// RoutingPolicy is a scheduling hint. Reserve repeats the checks under the write lock.
func (s *Store) RoutingPolicy(c contract.LeaseClaims) (bool, error) {
	q, err := effectiveQuota(s.db, c.UserID)
	if err != nil {
		return false, err
	}
	return allowsAPI(q), checkAccess(c, q, time.Now().UTC())
}

type window struct {
	kind     string
	limit    *int64
	duration time.Duration
}

func windows(q contract.UserQuota) []window {
	return []window{
		{"rolling_5h", q.Rolling5hMicros, 5 * time.Hour},
		{"rolling_7d", q.Rolling7dMicros, 7 * 24 * time.Hour},
		{"rolling_30d", q.Rolling30dMicros, 30 * 24 * time.Hour},
		{"root_budget", q.RootBudgetMicros, 0},
		{"daily_api", &q.DailyAPIMicros, 0},
		{"root_api", &q.RootTurnAPIMicros, 0},
	}
}

// measure is shared by admission and the safe user snapshot. Only live holds
// contribute to reserved amounts. A settled attempt retains its original hold
// for audit purposes.
func (w window) measure(db queryer, now time.Time, user, root, account string) (contract.QuotaWindowSnapshot, error) {
	v := contract.QuotaWindowSnapshot{Kind: w.kind, LimitMicros: *w.limit, Unlimited: *w.limit < 0}
	where := "user_id=?"
	args := []any{user}
	if account != "" {
		where = "account_id=? AND user_role!='admin'"
		args = []any{account}
	}
	cost := "budget_charge_micros"
	if w.kind == "daily_api" || w.kind == "root_api" {
		cost = "cost_micros"
		where += " AND auth_kind='api_key'"
	}
	switch {
	case w.duration > 0:
		where += " AND created_at>?"
		args = append(args, now.Add(-w.duration).UnixNano())
	case w.kind == "daily_api":
		day := now.Truncate(24 * time.Hour)
		where += " AND created_at>=?"
		args = append(args, day.UnixNano())
		v.NextReleaseAt = day.Add(24 * time.Hour)
	default:
		where += " AND root_turn_id=?"
		args = append(args, root)
	}
	var first sql.NullInt64
	err := db.QueryRow(`SELECT coalesce(sum(used),0),coalesce(sum(held),0),min(created_at) FILTER(WHERE used>0 OR held>0)
 FROM (SELECT created_at, CASE WHEN status='reserved' THEN 0 ELSE `+cost+` END used,
 CASE WHEN status='reserved' THEN reserved_micros ELSE 0 END held FROM attempts WHERE `+where+")", args...).Scan(&v.UsedMicros, &v.ReservedMicros, &first)
	if first.Valid && w.duration > 0 {
		v.NextReleaseAt = time.Unix(0, first.Int64).UTC().Add(w.duration)
	}
	if !v.Unlimited {
		v.RemainingMicros = max(0, v.LimitMicros-v.UsedMicros-v.ReservedMicros)
	}
	return v, err
}

func checkCount(tx *sql.Tx, now time.Time, ttl time.Duration, limit int, where string, id string, cause error, code string) error {
	if limit < 0 {
		return nil
	}
	var count int
	var first sql.NullInt64
	if err := tx.QueryRow("SELECT count(*),min(created_at) FROM attempts WHERE "+where+" AND created_at>?", id, now.Add(-ttl).UnixNano()).Scan(&count, &first); err != nil {
		return err
	}
	if count < limit {
		return nil
	}
	var next time.Time
	if first.Valid {
		next = time.Unix(0, first.Int64).UTC().Add(ttl)
	}
	return deny(cause, code, "", now, next)
}

func checkShared(tx *sql.Tx, a Account, role string, hold int64, now time.Time) error {
	if role == "admin" {
		return nil
	}
	capacity := func(next time.Time) error {
		return deny(ErrCapacity, contract.ErrCodeCapacityUnavailable, "", now, next)
	}
	if !a.Accessible(role) {
		return capacity(time.Time{})
	}
	m := a.Metadata
	if m.MaxParallelRequests > 0 {
		if err := checkCount(tx, now, parallelTTL, m.MaxParallelRequests, "account_id=? AND status='reserved'", a.ID, ErrCapacity, contract.ErrCodeCapacityUnavailable); err != nil {
			return err
		}
	}
	bounded := false
	for _, w := range []window{{"rolling_5h", m.Shared5hMicros, 5 * time.Hour}, {"rolling_7d", m.Shared7dMicros, 7 * 24 * time.Hour}} {
		if w.limit == nil || *w.limit < 0 {
			continue
		}
		bounded = true
		// Round the non-owner share down, avoiding overflow for large limits.
		pct := int64(100 - m.OwnerReservePercent)
		cap := *w.limit/100*pct + *w.limit%100*pct/100
		w.limit = &cap
		v, err := w.measure(tx, now, "", "", a.ID)
		if err != nil {
			return err
		}
		if hold > v.RemainingMicros {
			return capacity(v.NextReleaseAt)
		}
	}
	// A percentage without a finite provider capacity cannot safely be allocated.
	if !bounded && m.OwnerReservePercent > 0 {
		return capacity(time.Time{})
	}
	return nil
}

func checkBudget(tx *sql.Tx, c contract.LeaseClaims, a Account, q contract.UserQuota, hold int64, now time.Time) error {
	if err := checkAccess(c, q, now); err != nil {
		return err
	}
	if err := checkCount(tx, now, time.Minute, q.RequestsPerMinute, "user_id=?", c.UserID, ErrRate, contract.ErrCodeRateLimited); err != nil {
		return err
	}
	if q.MaxParallelRequests != nil {
		if err := checkCount(tx, now, parallelTTL, *q.MaxParallelRequests, "user_id=? AND status='reserved'", c.UserID, ErrQuota, contract.ErrCodeConcurrencyExceeded); err != nil {
			return err
		}
	}
	if a.Auth == contract.AuthAPIKey && !allowsAPI(q) {
		return deny(ErrCapacity, contract.ErrCodeCapacityUnavailable, "", now, time.Time{})
	}
	for _, w := range windows(q) {
		if w.limit == nil || *w.limit < 0 || (a.Auth != contract.AuthAPIKey && (w.kind == "daily_api" || w.kind == "root_api")) {
			continue
		}
		v, err := w.measure(tx, now, c.UserID, c.RootTurnID, "")
		if err != nil {
			return err
		}
		if hold > v.RemainingMicros {
			code := contract.ErrCodeQuotaWindowExceeded
			if w.kind == "root_budget" || w.kind == "root_api" {
				code = contract.ErrCodeQuotaRootExceeded
			}
			return deny(ErrQuota, code, w.kind, now, v.NextReleaseAt)
		}
	}
	return checkShared(tx, a, c.UserRole, hold, now)
}

// Reserve persists one hold per upstream attempt. Only gateway-generated IDs
// can continue an existing request. A client key cannot bypass quota checks.
func (s *Store) Reserve(r Request, a Account) (Attempt, error) {
	var empty Attempt
	c := r.Claims
	if c.UserID == "" || c.UserID == DefaultUser || r.ID == "" || r.IdempotencyKey == "" || c.TurnID == "" || c.RootTurnID == "" || a.ID == "" || (a.Auth != contract.AuthAPIKey && a.Auth != contract.AuthOAuthSubscription) {
		return empty, ErrInvalid
	}
	tx, err := s.db.Begin()
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	q, err := effectiveQuota(tx, c.UserID)
	if err != nil {
		return empty, err
	}
	// Re-read the scheduler's persisted account under the same transaction.
	current, e := scanAccount(tx.QueryRow(accountSelect+" WHERE id=?", a.ID))
	if e == nil {
		if current.Auth != a.Auth || current.Engine != a.Engine || current.BaseURL != a.BaseURL || current.Status != Healthy || current.CooldownUntil.After(time.Now()) {
			return empty, ErrCapacity
		}
		a = current
	} else if !errors.Is(e, sql.ErrNoRows) || !a.UpdatedAt.IsZero() {
		return empty, e
	}
	if c.Engine != "" && c.Engine != a.Engine {
		return empty, deny(ErrQuota, contract.ErrCodeModelNotAllowed, "", time.Now().UTC(), time.Time{})
	}
	c.Engine = a.Engine
	var existing string
	err = tx.QueryRow("SELECT id FROM model_requests WHERE user_id=? AND turn_id=? AND idempotency_key=?", c.UserID, c.TurnID, r.IdempotencyKey).Scan(&existing)
	if err != nil && err != sql.ErrNoRows {
		return empty, err
	}
	if existing != "" && existing != r.ID {
		return empty, ErrDuplicate
	}
	now := time.Now().UTC()
	hold := Attempt{ID: uuid.NewString(), Reserved: pricing.EstimateReserve(a.Engine, c.Model, a.priceMeta())}
	if err = checkBudget(tx, c, a, q, hold.Reserved, now); err != nil {
		return empty, err
	}
	if existing == "" {
		_, err = tx.Exec("INSERT INTO model_requests VALUES(?,?,?,?,?,?)", r.ID, c.UserID, c.TurnID, c.RootTurnID, r.IdempotencyKey, hold.Reserved)
	} else {
		err = changed(tx.Exec(`UPDATE model_requests SET reserved_cost=? WHERE id=? AND root_turn_id=?
 AND NOT EXISTS(SELECT 1 FROM attempts WHERE request_id=? AND (status IN ('reserved','succeeded') OR budget_charge_micros>0))`, hold.Reserved, r.ID, c.RootTurnID, r.ID))
	}
	if err != nil {
		return empty, err
	}
	_, err = tx.Exec(`INSERT INTO attempts(id,request_id,account_id,engine,auth_kind,created_at,status,usage_source,user_id,user_role,root_turn_id,model,effort,reserved_micros,input_rate,output_rate)
 VALUES(?,?,?,?,?,?,'reserved',?,?,?,?,?,?,?,?,?)`, hold.ID, r.ID, a.ID, a.Engine, a.Auth, now.UnixNano(), contract.UsageEstimated, c.UserID, c.UserRole, c.RootTurnID, c.Model, c.Effort, hold.Reserved, a.Metadata.InputMicrosPerMillion, a.Metadata.OutputMicrosPerMillion)
	if err != nil {
		return empty, err
	}
	if _, err = tx.Exec("INSERT INTO ledger_entries VALUES(?,?,'reserve',?)", hold.ID, c.UserID, hold.Reserved); err != nil {
		return empty, err
	}
	return hold, tx.Commit()
}

// Settle is independent of cancellation and uses the rates captured at admission.
func (s *Store) Settle(id string, r Result) error {
	if r.Status == "" || r.Status == "reserved" || min(r.InputTokens, r.OutputTokens, r.CachedInputTokens, r.CacheCreationTokens, r.ReasoningTokens, r.CostMicros) < 0 {
		return ErrInvalid
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var user, status, request, model string
	var engine contract.EngineKind
	var meta pricing.AccountMeta
	err = tx.QueryRow(`SELECT user_id,reserved_micros,status,auth_kind,request_id,engine,model,input_rate,output_rate FROM attempts WHERE id=?`, id).Scan(&user, &meta.ReserveMicros, &status, &meta.Auth, &request, &engine, &model, &meta.InputMicrosPerMillion, &meta.OutputMicrosPerMillion)
	if err != nil || status != "reserved" {
		return err
	}
	t := pricing.Tokens{
		InputTokens: r.InputTokens, OutputTokens: r.OutputTokens,
		CachedInputTokens: r.CachedInputTokens, CacheCreationTokens: r.CacheCreationTokens,
		ReasoningTokens: r.ReasoningTokens, ProviderMicros: r.CostMicros,
	}
	cost := pricing.CalculateCost(engine, model, t, meta)
	source := contract.UsageEstimated
	if meta.Auth == contract.AuthAPIKey || r.Exact {
		source = contract.UsageProviderExact
	}
	typ := "settle"
	if r.Uncertain || (r.Status == "succeeded" && cost.BudgetChargeMicros == 0) {
		source = contract.UsageMissing
		cost.CostSource = contract.CostReservation
		cost.EquivalentCostMicros = max(cost.EquivalentCostMicros, meta.ReserveMicros)
		if meta.Auth == contract.AuthAPIKey {
			cost.APICostMicros = max(cost.APICostMicros, meta.ReserveMicros)
		}
		cost.BudgetChargeMicros = max(cost.APICostMicros, cost.EquivalentCostMicros)
	} else if cost.BudgetChargeMicros == 0 {
		typ = "release"
		cost.CostSource = ""
	}
	_, err = tx.Exec(`UPDATE attempts SET status=?,provider_request_id=?,usage_source=?,input_tokens=?,cached_input_tokens=?,cache_creation_tokens=?,output_tokens=?,reasoning_tokens=?,cost_micros=?,equivalent_cost_micros=?,budget_charge_micros=?,cost_source=?,settled_at=? WHERE id=?`,
		r.Status, r.ProviderRequestID, source, r.InputTokens, r.CachedInputTokens, r.CacheCreationTokens, r.OutputTokens, r.ReasoningTokens, cost.APICostMicros, cost.EquivalentCostMicros, cost.BudgetChargeMicros, cost.CostSource, time.Now().UnixNano(), id)
	if err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO ledger_entries VALUES(?,?,?,?)", id, user, typ, cost.BudgetChargeMicros); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE model_requests SET reserved_cost=0 WHERE id=?", request); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if cost.APICostMicros > meta.ReserveMicros {
		return ErrOverrun
	}
	return nil
}
