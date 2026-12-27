package ledger

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/store"
)

func issue(t *testing.T, l *Ledger, id, parent, root string) string {
	t.Helper()
	v, err := l.IssueLease(contract.LeaseRequest{UserID: "u", SandboxID: "sandbox", ThreadID: "thread", TurnID: id, ParentTurnID: parent, RootTurnID: root, Scopes: []contract.LeaseScope{contract.ScopeGatewayProxy}, TTLSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	return v.Token
}

func TestLeaseTree(t *testing.T) {
	l := New(nil)
	root := issue(t, l, "root", "", "root")
	child := issue(t, l, "child", "root", "root")
	grand := issue(t, l, "grand", "child", "root")
	sibling := issue(t, l, "second", "root", "root")
	other := issue(t, l, "other", "", "other")
	scope := contract.ScopeGatewayProxy
	ctx, cancel, c, err := l.Authorize(t.Context(), grand)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	c.Scopes[0] = contract.ScopeDelegateTask
	if _, err = l.VerifyLease(grand, contract.ScopeDelegateTask); err == nil {
		t.Fatal("mutable scope")
	}
	if _, err = l.VerifyLease("unknown", scope); err == nil {
		t.Fatal("unknown token")
	}
	if _, err = l.IssueLease(contract.LeaseRequest{UserID: "other", SandboxID: "sandbox", ThreadID: "thread", ParentTurnID: "root", TurnID: "forged", RootTurnID: "root", Scopes: []contract.LeaseScope{scope}, TTLSeconds: 60}); err == nil {
		t.Fatal("spoofed ancestry")
	}
	l.RevokeTree("child")
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("stream not canceled")
	}
	for _, v := range []string{child, grand} {
		if _, err = l.VerifyLease(v, scope); err == nil {
			t.Fatal("revoked token")
		}
	}
	if _, err = l.VerifyLease(sibling, scope); err != nil {
		t.Fatal(err)
	}
	l.RevokeTree("root")
	for _, v := range []string{root, sibling} {
		if _, err = l.VerifyLease(v, scope); err == nil {
			t.Fatal("live descendant")
		}
	}
	if _, err = l.VerifyLease(other, scope); err != nil {
		t.Fatal(err)
	}
	for k, v := range l.tokens {
		v.ExpiresAt = time.Now().Add(-time.Second)
		l.tokens[k] = v
	}
	if _, err = l.VerifyLease(other, scope); err == nil {
		t.Fatal("expired token")
	}
}

func request(id, root string) store.Request {
	return store.Request{ID: id, IdempotencyKey: id, Claims: contract.LeaseClaims{UserID: "u", RootTurnID: root, TurnID: "child-" + id}}
}

func TestConcurrentQuota(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	open := func() *store.Store {
		db, err := store.Open(path, make([]byte, 32))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	stores := []*store.Store{open(), open()}
	db := stores[0]
	a := store.Account{ID: "api-account", Auth: contract.AuthAPIKey, Engine: contract.EngineCodex, Metadata: store.Metadata{ReserveMicros: 10}}
	if err := db.SyncUserQuota("u", contract.UserQuota{DailyAPIMicros: 100, RootTurnAPIMicros: 60, RequestsPerMinute: 500}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	var wg sync.WaitGroup
	for i, root := range []string{"first", "second", "third"} {
		holds := make(chan store.Attempt, 50)
		for j := range 50 {
			wg.Go(func() {
				h, err := stores[j%2].Reserve(request(fmt.Sprintf("%d-%d", i, j), root), a)
				if err == nil {
					holds <- h
				} else if !errors.Is(err, store.ErrQuota) {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		close(holds)
		if len(holds) != []int{6, 4, 0}[i] {
			t.Fatalf("root %s got %d holds", root, len(holds))
		}
		for h := range holds {
			for j := range 5 {
				wg.Go(func() {
					if err := stores[j%2].Settle(h.ID, store.Result{Status: "succeeded", CostMicros: 10, InputTokens: 3}); err != nil {
						t.Error(err)
					}
				})
			}
		}
		wg.Wait()
	}
	summary, err := db.QueryUsage(contract.UsageFilter{UserID: "u", From: start, Until: time.Now()})
	if err != nil || summary.CostMicros != 100 || summary.InputTokens != 30 || len(summary.Attempts) != 10 {
		t.Fatal(summary, err)
	}
	summary, err = db.QueryUsage(contract.UsageFilter{RootTurnID: "second"})
	if err != nil || summary.CostMicros != 40 {
		t.Fatal(summary, err)
	}
	summary, err = db.QueryUsage(contract.UsageFilter{Until: start})
	if err != nil || len(summary.Attempts) != 0 {
		t.Fatal(summary, err)
	}
}

func TestReleaseAndBreaker(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "gateway.db"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	l := New(db)
	tok := issue(t, l, "root", "", "root")
	a := store.Account{ID: "api-account", Auth: contract.AuthAPIKey, Metadata: store.Metadata{ReserveMicros: 10}}
	r := request("one", "root")
	if err = db.SyncUserQuota("u", contract.UserQuota{DailyAPIMicros: 10, RootTurnAPIMicros: 10, RequestsPerMinute: 2}); err != nil {
		t.Fatal(err)
	}
	h, err := l.Reserve(r, a)
	if err != nil {
		t.Fatal(err)
	}
	if err = l.Settle(h.ID, store.Result{Status: "canceled"}); err != nil {
		t.Fatal(err)
	}
	if err = l.Settle(h.ID, store.Result{Status: "succeeded", CostMicros: 10}); err != nil {
		t.Fatal(err)
	}
	h, err = l.Reserve(r, a)
	if err != nil {
		t.Fatal(err)
	}
	if err = l.Settle(h.ID, store.Result{Status: "succeeded", CostMicros: 4}); err != nil {
		t.Fatal(err)
	}
	summary, err := db.QueryUsage(contract.UsageFilter{TurnID: r.Claims.TurnID})
	if err != nil || summary.CostMicros != 4 || len(summary.Attempts) != 2 {
		t.Fatal(summary, err)
	}
	if _, err = l.Reserve(request("two", "root"), a); !errors.Is(err, store.ErrRate) {
		t.Fatal(err)
	}
	if _, err = l.VerifyLease(tok, contract.ScopeGatewayProxy); err == nil {
		t.Fatal("breaker did not revoke")
	}
	db.Close()
	if _, err = l.Reserve(r, a); err == nil {
		t.Fatal("closed ledger failed open")
	}
}

func TestBindingsAndUserRevocation(t *testing.T) {
	l := New(nil)
	req := contract.LeaseRequest{UserID: "u", UserRole: "member", SandboxID: "s", ThreadID: "th", RootTurnID: "one", TurnID: "one", Engine: contract.EngineCodex, Model: "gpt-6", Effort: "high", PolicyRevision: 7, Scopes: []contract.LeaseScope{contract.ScopeGatewayProxy}, TTLSeconds: 100}
	token, err := l.IssueLease(req)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel, c, err := l.Authorize(t.Context(), token.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if c.UserRole != req.UserRole || c.Engine != req.Engine || c.Model != req.Model || c.Effort != req.Effort || c.PolicyRevision != req.PolicyRevision {
		t.Fatal(c)
	}
	req.UserRole = "admin"
	if _, err = l.IssueLease(req); !errors.Is(err, ErrLease) {
		t.Fatal("change to bound role", err)
	}
	other := issue(t, l, "two", "", "two")
	child := issue(t, l, "three", "two", "two")
	req.UserID = "v"
	req.TurnID, req.RootTurnID = "four", "four"
	v, err := l.IssueLease(req)
	if err != nil || l.ActiveRoots("u") != 2 {
		t.Fatal(err)
	}
	l.RevokeUser("u")
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("running stream survived revocation")
	}
	for _, raw := range []string{token.Token, other, child} {
		if _, err = l.VerifyLease(raw, contract.ScopeGatewayProxy); !errors.Is(err, ErrLease) {
			t.Fatal(err)
		}
	}
	if _, err = l.VerifyLease(v.Token, contract.ScopeGatewayProxy); err != nil {
		t.Fatal(err)
	}
}
