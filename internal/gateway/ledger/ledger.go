// Package ledger binds short-lived in-memory capabilities to durable spending
// limits. A gateway restart invalidates all outstanding bearer tokens.
package ledger

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/store"
)

var ErrLease = errors.New("invalid or expired lease")

type digest = [sha256.Size]byte
type turn struct {
	claims   contract.LeaseClaims
	children map[string]bool
	tokens   map[digest]bool
	ctx      context.Context
	revoke   context.CancelFunc
}

type Ledger struct {
	db        *store.Store
	mu        sync.Mutex
	tokens    map[digest]contract.LeaseClaims
	turns     map[string]*turn
	nextSweep time.Time
}

func New(db *store.Store) *Ledger {
	return &Ledger{db: db, tokens: make(map[digest]contract.LeaseClaims), turns: make(map[string]*turn)}
}

func (l *Ledger) IssueLease(r contract.LeaseRequest) (contract.Lease, error) {
	var empty contract.Lease
	if r.UserID == "" || r.ThreadID == "" || r.SandboxID == "" || r.TurnID == "" || r.RootTurnID == "" ||
		(r.ParentTurnID == "") != (r.TurnID == r.RootTurnID) || len(r.Scopes) == 0 || r.TTLSeconds <= 0 || r.TTLSeconds > 3600 {
		return empty, ErrLease
	}
	for _, scope := range r.Scopes {
		if scope != contract.ScopeGatewayProxy && scope != contract.ScopeGatewayRealtime && scope != contract.ScopeDelegateTask && scope != contract.ScopeHumanHandoff {
			return empty, ErrLease
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if !now.Before(l.nextSweep) {
		l.sweep(now)
		l.nextSweep = now.Add(time.Minute)
	}
	var parent *turn
	if r.ParentTurnID != "" {
		parent = l.turns[r.ParentTurnID]
		if parent == nil || parent.claims.UserID != r.UserID || parent.claims.SandboxID != r.SandboxID || parent.claims.RootTurnID != r.RootTurnID || !parent.claims.ExpiresAt.After(now) {
			return empty, ErrLease
		}
	}
	c := contract.LeaseClaims{
		UserID: r.UserID, UserRole: r.UserRole,
		Engine: r.Engine, Model: r.Model, Effort: r.Effort, PolicyRevision: r.PolicyRevision,
		ThreadID: r.ThreadID, SandboxID: r.SandboxID,
		TurnID: r.TurnID, RootTurnID: r.RootTurnID, ParentTurnID: r.ParentTurnID,
		Scopes: slices.Clone(r.Scopes), ExpiresAt: now.Add(time.Duration(r.TTLSeconds) * time.Second),
	}
	t := l.turns[r.TurnID]
	if t == nil {
		ctx, cancel := context.WithCancel(context.Background())
		t = &turn{claims: c, children: map[string]bool{}, tokens: map[digest]bool{}, ctx: ctx, revoke: cancel}
		l.turns[r.TurnID] = t
		if parent != nil {
			parent.children[r.TurnID] = true
		}
	} else {
		prev := t.claims
		if prev.UserRole != c.UserRole || prev.Engine != c.Engine || prev.Model != c.Model ||
			prev.Effort != c.Effort || prev.PolicyRevision != c.PolicyRevision ||
			prev.ParentTurnID != c.ParentTurnID || prev.RootTurnID != c.RootTurnID ||
			prev.UserID != c.UserID || prev.ThreadID != c.ThreadID || prev.SandboxID != c.SandboxID {
			return empty, ErrLease
		}
		if c.ExpiresAt.After(prev.ExpiresAt) {
			t.claims = c
		}
	}
	var raw [32]byte
	rand.Read(raw[:])
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	key := sha256.Sum256([]byte(token))
	t.tokens[key] = true
	l.tokens[key] = c
	return contract.Lease{Token: token, ExpiresAt: c.ExpiresAt}, nil
}

func (l *Ledger) sweep(now time.Time) {
	for key, c := range l.tokens {
		if !now.Before(c.ExpiresAt) {
			delete(l.tokens, key)
			delete(l.turns[c.TurnID].tokens, key)
			// Keep intermediate edges for still-valid descendants.
			for id := c.TurnID; id != ""; {
				t := l.turns[id]
				if len(t.tokens)+len(t.children) > 0 {
					break
				}
				t.revoke()
				delete(l.turns, id)
				if parent := l.turns[t.claims.ParentTurnID]; parent != nil {
					delete(parent.children, id)
				}
				id = t.claims.ParentTurnID
			}
		}
	}
}

func (l *Ledger) verify(token string, scope contract.LeaseScope) (contract.LeaseClaims, error) {
	c, ok := l.tokens[sha256.Sum256([]byte(token))]
	if !ok || !time.Now().Before(c.ExpiresAt) || !slices.Contains(c.Scopes, scope) {
		return contract.LeaseClaims{}, ErrLease
	}
	c.Scopes = slices.Clone(c.Scopes)
	return c, nil
}

func (l *Ledger) VerifyLease(token string, scope contract.LeaseScope) (contract.LeaseClaims, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.verify(token, scope)
}

// Authorize ties an in-flight stream (including retries) to both the
// requesting client and the lifetime of the turn and token.
func (l *Ledger) Authorize(ctx context.Context, token string) (context.Context, context.CancelFunc, contract.LeaseClaims, error) {
	return l.AuthorizeScope(ctx, token, contract.ScopeGatewayProxy)
}

func (l *Ledger) AuthorizeScope(ctx context.Context, token string, scope contract.LeaseScope) (context.Context, context.CancelFunc, contract.LeaseClaims, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, err := l.verify(token, scope)
	if err != nil {
		return nil, nil, c, err
	}
	ctx, cancel := context.WithDeadline(ctx, c.ExpiresAt)
	stop := context.AfterFunc(l.turns[c.TurnID].ctx, cancel)
	return ctx, func() { stop(); cancel() }, c, nil
}

func (l *Ledger) RevokeTree(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.revokeTree(id)
}

func (l *Ledger) RevokeUser(user string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, t := range l.turns {
		if t.claims.UserID == user && t.claims.ParentTurnID == "" {
			l.revokeTree(id)
		}
	}
}

func (l *Ledger) ActiveRoots(user string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	roots := map[string]bool{}
	for _, c := range l.tokens {
		if c.UserID == user && now.Before(c.ExpiresAt) {
			roots[c.RootTurnID] = true
		}
	}
	return len(roots)
}

func (l *Ledger) revokeTree(id string) {
	pending := []string{id}
	for len(pending) > 0 {
		n := len(pending) - 1
		id, pending = pending[n], pending[:n]
		t := l.turns[id]
		if t == nil {
			continue
		}
		t.revoke()
		for key := range t.tokens {
			delete(l.tokens, key)
		}
		for child := range t.children {
			pending = append(pending, child)
		}
		if parent := l.turns[t.claims.ParentTurnID]; parent != nil {
			delete(parent.children, id)
		}
		delete(l.turns, id)
	}
}

func (l *Ledger) Reserve(r store.Request, a store.Account) (store.Attempt, error) {
	hold, err := l.db.Reserve(r, a)
	// A refused parallel request must not interrupt the already admitted one.
	if d, ok := errors.AsType[*store.Denied](err); ok && d.Code == contract.ErrCodeConcurrencyExceeded {
		return hold, err
	}
	if errors.Is(err, store.ErrRate) || errors.Is(err, store.ErrQuota) {
		l.RevokeTree(r.Claims.RootTurnID)
	}
	return hold, err
}

func (l *Ledger) Settle(id string, result store.Result) error { return l.db.Settle(id, result) }
