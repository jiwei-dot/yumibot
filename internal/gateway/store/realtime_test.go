package store

import (
	"bytes"
	"path/filepath"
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
		Provider: "qwen-omni-realtime", Model: "qwen3.8-omni-flash-realtime", Voice: "Cherry",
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
