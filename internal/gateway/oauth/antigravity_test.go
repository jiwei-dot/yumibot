package oauth

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/netguard"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
)

func TestAntigravityLogin(t *testing.T) {
	db := flowDB(t)
	m := NewFlowManager(db, netguard.New())
	t.Cleanup(m.Close)
	t.Setenv("GATEWAY_ANTIGRAVITY_BIN", "/fake/antigravity")
	t.Setenv("HTTPS_PROXY", "untrusted")
	t.Setenv("HTTP_PROXY", "untrusted")
	t.Setenv("ALL_PROXY", "untrusted")
	t.Setenv("GATEWAY_CONTROL_SECRET", "fixture-only")
	const proxy = "http://127.0.0.1:3128"
	if err := db.PutNetwork(store.NetworkSettings{OutboundProxy: proxy}); err != nil {
		t.Fatal(err)
	}
	var dir string
	m.command = func(ctx context.Context, bin string, args ...string) *exec.Cmd {
		dir = args[3]
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 || filepath.Dir(dir) != filepath.Join(db.Dir(), "antigravity") ||
			bin != "/fake/antigravity" || !slices.Equal(args, []string{"acp", "--login", "--gemini-dir", dir, "--app-data-dir", "antigravity-acp", "--cli_dir_name", "yumibot"}) {
			t.Fatal("incorrect launch or slot permissions")
		}
		return exec.CommandContext(ctx, "/bin/sh", "-c", `
			set -e
			test "$HOME" = "$PWD"
			test "$TMPDIR" = "$HOME"
			test "$HTTPS_PROXY" = "http://127.0.0.1:3128"
			test "$HTTP_PROXY" = "$HTTPS_PROXY"
			test -z "$ALL_PROXY$GATEWAY_CONTROL_SECRET"
			printf 'https://accounts.google.com.invalid/unsafe\n'
			printf 'Visit \033[32mhttps://accounts.google.com/o/oauth2/auth?client_id=fixture&state=test\033[0m\n' >&2
			IFS= read -r value
			test "$value" = "fake-code"
			mkdir antigravity-acp
			: >antigravity-acp/initialized
		`)
	}
	ctx, cancel := context.WithCancel(t.Context())
	start, err := m.Start(ctx, StartRequest{PoolID: "p", Engine: contract.EngineAntigravity, Label: "A", Priority: 7})
	cancel() // Closing the start request must not kill the waiting child.
	if err != nil || start.Mode != "code" || start.CallbackKind != "code" || start.State != "" || start.FlowID == "" || !start.ExpiresAt.After(time.Now()) ||
		start.AuthorizeURL != "https://accounts.google.com/o/oauth2/auth?client_id=fixture&state=test" {
		t.Fatal("wrong sign-in prompt", err)
	}
	for _, bad := range []string{" ", "line1\nline2"} {
		if _, err := m.Complete(t.Context(), CompleteRequest{FlowID: start.FlowID, Code: bad}); Diagnostic(err).Code != "callback_invalid" {
			t.Fatal("accepted invalid CLI input")
		}
	}
	req := CompleteRequest{FlowID: start.FlowID, Code: "  fake-code\r\n"}
	done, err := m.Complete(t.Context(), req)
	if err != nil || done.AccountID != filepath.Base(dir) || done.Status != store.Healthy || done.Engine != contract.EngineAntigravity {
		t.Fatal("CLI completion failed", err)
	}
	if _, err := m.Complete(t.Context(), req); Diagnostic(err).Code != "flow_not_found" {
		t.Fatal("replayed login")
	}
	a, err := db.Account(done.AccountID)
	if err != nil || a.PoolID != "p" || a.Auth != contract.AuthOAuthSubscription || a.Priority != 7 || a.Metadata.Label != "A" || !m.AntigravityReady(a) {
		t.Fatal("missing CLI account")
	}
	c, sealed, err := db.Credential(a)
	if err != nil || c != (store.Credential{AntigravitySlot: a.ID}) || bytes.Contains(sealed, []byte(a.ID)) {
		t.Fatal("slot binding was not sealed")
	}
}

func TestAntigravityFailureCleanup(t *testing.T) {
	db := flowDB(t)
	m := NewFlowManager(db, netguard.New())
	t.Cleanup(m.Close)
	req := StartRequest{PoolID: "p", Engine: contract.EngineAntigravity, Mode: "code"}
	t.Setenv("GATEWAY_ANTIGRAVITY_BIN", filepath.Join(t.TempDir(), "missing"))
	if _, err := m.Start(t.Context(), req); Diagnostic(err).Code != "antigravity_unavailable" {
		t.Fatal("missing binary diagnostic")
	}
	t.Setenv("HTTPS_PROXY", "untrusted")
	t.Setenv("HTTP_PROXY", "untrusted")
	for _, scenario := range []string{"early exit", "start canceled", "bad code", "expired", "shutdown", "abandoned"} {
		t.Run(scenario, func(t *testing.T) {
			var dir string
			m.command = func(ctx context.Context, _ string, args ...string) *exec.Cmd {
				dir = args[3]
				script := `test -z "$HTTPS_PROXY$HTTP_PROXY" || exit 1
					printf 'https://accounts.google.com/login\n'
					read -r value
					exit 1`
				switch scenario {
				case "early exit":
					script = "exit 1"
				case "start canceled":
					script = "read -r value"
				}
				return exec.CommandContext(ctx, "/bin/sh", "-c", script)
			}
			ctx := t.Context()
			if scenario == "start canceled" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
				defer cancel()
			}
			start, err := m.Start(ctx, req)
			if scenario == "early exit" || scenario == "start canceled" {
				if err == nil {
					t.Fatal("unexpected prompt")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				m.mu.Lock()
				f := m.flows[start.FlowID]
				if scenario == "expired" {
					f.expires = time.Now().Add(-time.Second)
				}
				m.mu.Unlock()
				switch scenario {
				case "shutdown":
					m.Close()
				case "abandoned":
					f.cli.cancel() // Same cancellation as the lifetime deadline.
					deadline := time.Now().Add(2 * time.Second)
					for time.Now().Before(deadline) {
						if _, err := os.Stat(dir); os.IsNotExist(err) {
							break
						}
						time.Sleep(time.Millisecond)
					}
				default:
					_, err = m.Complete(t.Context(), CompleteRequest{FlowID: start.FlowID, Code: "fake-code"})
					if err == nil || scenario == "expired" && Diagnostic(err).Code != "flow_expired" {
						t.Fatal("invalid completion")
					}
				}
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatal("abandoned slot retained")
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			if len(m.flows) != 0 {
				t.Fatal("abandoned flow retained")
			}
		})
	}
	if rows, err := db.Accounts(contract.EngineAntigravity); err != nil || len(rows) != 0 {
		t.Fatal("failed login persisted")
	}
}

func TestDiscoverModelsACP(t *testing.T) {
	db := flowDB(t)
	m := NewFlowManager(db, netguard.New())
	t.Cleanup(m.Close)
	a := store.Account{ID: "297bfc73-9f6f-4b15-a1ad-68320e80e517", PoolID: "p", Auth: contract.AuthOAuthSubscription, Engine: contract.EngineAntigravity, BaseURL: CodeAssistURL}
	if err := db.PutAccount(a, &store.Credential{AntigravitySlot: a.ID}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(db.Dir(), "antigravity", a.ID)
	if err := os.MkdirAll(filepath.Join(dir, "initialized"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := db.PutNetwork(store.NetworkSettings{OutboundProxy: "http://127.0.0.1:3128"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GATEWAY_CONTROL_SECRET", "private")
	t.Setenv("ALL_PROXY", "private")
	var child *exec.Cmd
	script := `
		set -e
		test "$PWD" != "$TMPDIR"
		test "$PWD" = "$HOME"
		test "$HTTPS_PROXY" = http://127.0.0.1:3128
		test "$http_proxy" = "$HTTPS_PROXY"
		test -z "$ALL_PROXY$GATEWAY_CONTROL_SECRET"
		read -r init
		echo "$init" | grep -q '"method":"initialize"'
		echo "$init" | grep -q '"protocolVersion":1'
		echo '{"jsonrpc":"2.0","method":"notification"}'
		echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'
		read -r session
		echo "$session" | grep -q '"method":"session/new"'
		echo "$session" | grep -Fq '"mcpServers":[]'
		echo "$session" | grep -Fq "$TMPDIR"
		echo '{"jsonrpc":"2.0","id":2,"result":{"configOptions":[{"id":"model","type":"select","currentValue":"b","options":[{"value":"a","name":"Model A"},{"group":"others","options":[{"value":"b","name":"Model B"}]}]},{"id":"effort","type":"select","currentValue":"high","options":[{"value":"--bad"},{"value":"low"},{"value":"high"}]}]}}'
		sleep 99
	`
	m.command = func(ctx context.Context, bin string, args ...string) *exec.Cmd {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 15*time.Second || !slices.Equal(args, []string{"acp", "--gemini-dir", dir, "--app-data-dir", "antigravity-acp", "--cli_dir_name", "yumibot"}) {
			t.Fatal("bad ACP command")
		}
		child = exec.CommandContext(ctx, "/bin/sh", "-c", script)
		return child
	}
	got, err := m.DiscoverModels(t.Context(), a)
	if err != nil || len(got) != 2 || got[0].ID != "a" || got[0].Efforts != nil || got[1].Name != "Model B" || got[1].DefaultEffort != "high" || !slices.Equal(got[1].Efforts, []string{"low", "high"}) {
		t.Fatal(got, err)
	}
	checkCleanup := func() {
		t.Helper()
		workspace := strings.TrimPrefix(child.Env[len(child.Env)-1], "TMPDIR=")
		if _, err := os.Stat(workspace); !os.IsNotExist(err) || child.ProcessState == nil || !m.AntigravityReady(a) {
			t.Fatal("ACP workspace or process leaked, or slot deleted")
		}
	}
	checkCleanup()
	for _, invalid := range []string{
		`echo '{"id":1,"error":{"code":-1}}'`,
		`echo '{"id":1,"result":{"protocolVersion":2}}'`,
		`head -c 2100000 /dev/zero`,
		`sleep 99`,
	} {
		script = invalid
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		_, err := m.DiscoverModels(ctx, a)
		cancel()
		if err == nil {
			t.Fatal("accepted invalid ACP response")
		}
		checkCleanup()
	}
}
