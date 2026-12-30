package store

import (
	"bytes"
	"fmt"
	"math"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

func TestRealtimeSealedSettings(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "gateway.db"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	v, err := s.Realtime()
	if err != nil || v.APIKey != "" || v.RealtimeConfig != (contract.RealtimeConfig{
		Provider: "qwen-omni-realtime", Model: "qwen3.8-omni-flash-realtime", Voice: "Tina",
		EndpointURL: "wss://dashscope.aliyuncs.com/api-ws/v1/realtime", AllowInvited: true,
		IdleTimeoutSeconds: 60, ImageMinIntervalMS: 3000, DailyBudgetMicros: 5000000,
		VADThreshold: 0.5, SilenceDurationMS: 600,
	}) {
		t.Fatal("incorrect defaults", err)
	}
	v.Enabled, v.APIKey, v.DailyBudgetMicros, v.AllowInvited = true, "private-sample-key", -1, false
	if err = s.PutRealtime(v); err != nil {
		t.Fatal(err)
	}
	var enc []byte
	if err = s.db.QueryRow("SELECT value FROM gateway_settings WHERE name='realtime'").Scan(&enc); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(enc, []byte(v.APIKey)) || bytes.Contains(enc, []byte(v.Model)) {
		t.Fatal("unsealed settings")
	}
	if got, err := s.Realtime(); err != nil || got != v {
		t.Fatal("round trip", err)
	}
	enc[0] ^= 1
	if _, err = s.db.Exec("UPDATE gateway_settings SET value=? WHERE name='realtime'", enc); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Realtime(); err != ErrInvalid {
		t.Fatal("accepted tampering")
	}
}

func realtimeStore(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func realtimeBalance(t *testing.T, s *Store, day string, spent, reserved int64) {
	t.Helper()
	var a, b int64
	if err := s.db.QueryRow("SELECT spent_micros,reserved_micros FROM realtime_daily WHERE day=?", day).Scan(&a, &b); err != nil || a != spent || b != reserved {
		t.Fatalf("%s spend/hold = %d/%d, want %d/%d: %v", day, a, b, spent, reserved, err)
	}
}

func TestRealtimeConcurrentReservations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	stores := []*Store{realtimeStore(t, path), realtimeStore(t, path)}
	ctx := t.Context()
	const day = "2026-12-30"
	var count atomic.Int32
	var group sync.WaitGroup
	for i := range 60 {
		group.Go(func() {
			id := fmt.Sprint(i)
			err := stores[i%2].ReserveRealtime(ctx, id, "pending", id, day, "model", 100, 10)
			if err == nil {
				count.Add(1)
			} else if err != ErrQuota {
				t.Error(err)
			}
		})
	}
	group.Wait()
	if count.Load() != 10 {
		t.Fatal(count.Load())
	}
	realtimeBalance(t, stores[0], day, 0, 100)
}

func TestRealtimeBindSettleAndRollover(t *testing.T) {
	s := realtimeStore(t, filepath.Join(t.TempDir(), "gateway.db"))
	ctx := t.Context()
	const day, next = "2026-12-31", "2027-01-01"
	reserve := func(id, d string, cap int64) error {
		return s.ReserveRealtime(ctx, "s", id, "u", d, "model", cap, 10)
	}
	if reserve("a", day, 0) != ErrQuota || reserve("a", day, 10) != nil || reserve("a", day, -1) == nil || reserve("b", day, 19) != ErrQuota {
		t.Fatal("reservation checks")
	}
	if err := s.BindRealtimeResponse(ctx, "s", "a", "real"); err != nil {
		t.Fatal(err)
	}
	if reserve("b", next, 10) != nil {
		t.Fatal("rollover")
	}
	if err := s.BindRealtimeResponse(ctx, "s", "b", "real"); err == nil {
		t.Fatal("overwrote existing response")
	}
	for _, cost := range []int64{3, 600} {
		if err := s.SettleRealtime(ctx, "s", "real", cost, "v1"); err != nil {
			t.Fatal(err)
		}
	}
	realtimeBalance(t, s, day, 3, 0)
	realtimeBalance(t, s, next, 0, 10)
	var status, version string
	var cost int64
	if err := s.db.QueryRow("SELECT status,pricing_version,cost_micros FROM realtime_charges WHERE response_id='real'").Scan(&status, &version, &cost); err != nil || status != "settled" || version != "v1" || cost != 3 {
		t.Fatal("settlement audit", err)
	}
	if reserve("c", day, 12) != ErrQuota || reserve("c", day, 13) != nil || reserve("d", day, -1) != nil {
		t.Fatal("spent or unlimited")
	}
	if err := s.SettleRealtime(ctx, "s", "c", math.MaxInt64, "v1"); err != nil {
		t.Fatal(err)
	}
	realtimeBalance(t, s, day, math.MaxInt64, 10)
	if reserve("e", day, math.MaxInt64) != ErrQuota {
		t.Fatal("cap overflow")
	}
}

func TestRealtimeDisconnectAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	s := realtimeStore(t, path)
	const day = "2026-12-30"
	ctx := t.Context()
	for _, session := range []string{"a", "b", "c"} {
		if err := s.ReserveRealtime(ctx, session, "pending", "u", day, "model", 30, 10); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.BindRealtimeResponse(ctx, "b", "pending", "real"); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseRealtime(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	realtimeBalance(t, s, day, 10, 20)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = realtimeStore(t, path)
	realtimeBalance(t, s, day, 30, 0)
	if err := s.ReconcileRealtime(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.SettleRealtime(ctx, "b", "real", 1, "v1"); err != nil {
		t.Fatal(err)
	}
	realtimeBalance(t, s, day, 30, 0)
	if s.ReserveRealtime(ctx, "new", "p", "u", day, "model", 30, 1) != ErrQuota {
		t.Fatal("restart bypass")
	}
}
