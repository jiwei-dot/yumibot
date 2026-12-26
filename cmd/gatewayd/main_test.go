package main

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrivateStartupAndShutdown(t *testing.T) {
	t.Setenv("GATEWAY_DB", filepath.Join(t.TempDir(), "gateway.db"))
	t.Setenv("GATEWAY_PROXY_ADDR", "127.0.0.1:0")
	t.Setenv("GATEWAY_CONTROL_ADDR", "127.0.0.1:0")
	for _, engine := range []string{"CLAUDE", "CODEX", "GROK"} {
		t.Setenv("GATEWAY_"+engine+"_TOKEN_URL", "")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	t.Setenv("GATEWAY_MASTER_KEY", key)
	t.Setenv("GATEWAY_CONTROL_SECRET", key)
	if run(ctx) == nil {
		t.Fatal("accepted shared control and database key")
	}
	t.Setenv("GATEWAY_CONTROL_SECRET", strings.Repeat("s", 32))
	t.Setenv("GATEWAY_CONTROL_ADDR", "0.0.0.0:0")
	if run(ctx) == nil {
		t.Fatal("accepted public control address")
	}
	t.Setenv("GATEWAY_CONTROL_ADDR", "127.0.0.1:0")
	if err := run(ctx); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(os.Getenv("GATEWAY_DB"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("expected private database", err)
	}
}
