package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

func (s *Store) PutRealtime(v contract.RealtimeSettings) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	enc := s.box.Seal(nil, nil, data, []byte("gateway realtime"))
	_, err = s.db.Exec(`INSERT INTO gateway_settings VALUES('realtime',?)
 ON CONFLICT(name) DO UPDATE SET value=excluded.value`, enc)
	return err
}

func (s *Store) Realtime() (contract.RealtimeSettings, error) {
	v := contract.RealtimeSettings{RealtimeConfig: contract.DefaultRealtimeConfig()}
	var enc []byte
	err := s.db.QueryRow("SELECT value FROM gateway_settings WHERE name='realtime'").Scan(&enc)
	if err == sql.ErrNoRows {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	data, err := s.box.Open(nil, nil, enc, []byte("gateway realtime"))
	if err != nil || json.Unmarshal(data, &v) != nil {
		return contract.RealtimeSettings{}, ErrInvalid
	}
	return v, nil
}

// The SQLite DSN uses _txlock=immediate. Take the write lock before
// comparing the shared UTC day's balance, including other users' holds.
func (s *Store) ReserveRealtime(ctx context.Context, sessionID, reservationID, userID, day, model string, capMicros, holdMicros int64) error {
	if _, err := time.Parse(time.DateOnly, day); err != nil || sessionID == "" || reservationID == "" || userID == "" || model == "" || holdMicros <= 0 || capMicros < -1 {
		return ErrInvalid
	}
	if capMicros == 0 {
		return ErrQuota
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "INSERT INTO realtime_daily VALUES(?,0,0) ON CONFLICT DO NOTHING", day); err != nil {
		return err
	}
	var spent, reserved int64
	if err := tx.QueryRowContext(ctx, "SELECT spent_micros,reserved_micros FROM realtime_daily WHERE day=?", day).Scan(&spent, &reserved); err != nil {
		return err
	}
	if holdMicros > math.MaxInt64-reserved || capMicros > 0 && (spent > capMicros || reserved+holdMicros > capMicros-spent) {
		return ErrQuota
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO realtime_charges
 (session_id,response_id,user_id,day,model,pricing_version,reserved_micros,cost_micros,status)
 VALUES(?,?,?,?,?,'',?,0,'reserved')`, sessionID, reservationID, userID, day, model, holdMicros); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE realtime_daily SET reserved_micros=reserved_micros+? WHERE day=?", holdMicros, day); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) BindRealtimeResponse(ctx context.Context, sessionID, reservationID, responseID string) error {
	if responseID == "" {
		return ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE realtime_charges SET response_id=?
 WHERE session_id=? AND response_id=? AND status='reserved'`, responseID, sessionID, reservationID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ErrInvalid
	}
	return tx.Commit()
}

// Settle against the original reservation day even if the response crossed midnight.
func (s *Store) SettleRealtime(ctx context.Context, sessionID, responseID string, costMicros int64, pricingVersion string) error {
	if costMicros < 0 || pricingVersion == "" {
		return ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var day, status string
	var hold int64
	if err := tx.QueryRowContext(ctx, `SELECT day,status,reserved_micros FROM realtime_charges
 WHERE session_id=? AND response_id=?`, sessionID, responseID).Scan(&day, &status, &hold); err != nil {
		return err
	}
	if status == "settled" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE realtime_daily SET reserved_micros=reserved_micros-?,
 spent_micros=min(spent_micros,9223372036854775807-?)+? WHERE day=?`, hold, costMicros, costMicros, day); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE realtime_charges SET status='settled',cost_micros=?,pricing_version=?
 WHERE session_id=? AND response_id=?`, costMicros, pricingVersion, sessionID, responseID); err != nil {
		return err
	}
	return tx.Commit()
}

// ReconcileRealtime is for startup only. A missing receipt cannot prove
// that generation did not run, so convert outstanding holds to spend.
func (s *Store) ReconcileRealtime(ctx context.Context) error {
	return s.reconcileRealtime(ctx, "")
}

// CloseRealtime only recovers the disconnecting session's charges.
func (s *Store) CloseRealtime(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return ErrInvalid
	}
	return s.reconcileRealtime(ctx, sessionID)
}

func (s *Store) reconcileRealtime(ctx context.Context, sessionID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE realtime_daily SET reserved_micros=reserved_micros-h.held,
 spent_micros=min(spent_micros,9223372036854775807-h.held)+h.held
 FROM (SELECT day,sum(reserved_micros) AS held FROM realtime_charges
 WHERE status='reserved' AND (?='' OR session_id=?) GROUP BY day) AS h
 WHERE realtime_daily.day=h.day`, sessionID, sessionID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE realtime_charges SET status='settled',
 cost_micros=reserved_micros,pricing_version='hold-recovery-v1'
 WHERE status='reserved' AND (?='' OR session_id=?)`, sessionID, sessionID); err != nil {
		return err
	}
	return tx.Commit()
}
