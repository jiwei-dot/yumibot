// Package pool schedules eligible accounts, keeping cooldown state durable.
package pool

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/store"
)

var ErrUnavailable = errors.New("no eligible accounts")

type group struct {
	engine   contract.EngineKind
	auth     contract.AuthKind
	priority int
}

type Scheduler struct {
	db   *store.Store
	mu   sync.Mutex
	next map[group]uint64
}

func New(db *store.Store) *Scheduler { return &Scheduler{db: db, next: make(map[group]uint64)} }

// Eligible is the shared HTTP inference check for routing and discovery.
// Antigravity ACP login slots have no bearer token for HTTP inference.
func Eligible(a store.Account, now time.Time) bool {
	return a.Status == store.Healthy && !a.CooldownUntil.After(now) &&
		(a.Auth == contract.AuthAPIKey || (a.Auth == contract.AuthOAuthSubscription && a.Engine != contract.EngineAntigravity))
}

// EligibleWorker is intentionally separate from raw HTTP eligibility. An
// ACP slot never authorizes a request to the Gemini pass-through endpoint.
func EligibleWorker(a store.Account, now time.Time, ready func(store.Account) bool) bool {
	return ready != nil && a.Engine == contract.EngineAntigravity && a.Auth == contract.AuthOAuthSubscription &&
		a.Status == store.Healthy && !a.CooldownUntil.After(now) && ready(a)
}

func (p *Scheduler) AvailableEngines(ready func(store.Account) bool) ([]contract.EngineKind, error) {
	accounts, err := p.db.Accounts("")
	if err != nil {
		return nil, err
	}
	now := time.Now()
	engines := []contract.EngineKind{}
	for _, a := range accounts {
		if (Eligible(a, now) || EligibleWorker(a, now, ready)) && !slices.Contains(engines, a.Engine) {
			engines = append(engines, a.Engine)
		}
	}
	slices.Sort(engines)
	return engines, nil
}

// Next rotates within the highest eligible priority tier. A per-request
// exclusion set also bounds retries if cooldown expires during a long request.
func (p *Scheduler) Next(engine contract.EngineKind, exclude map[string]bool) (store.Account, error) {
	return p.NextWithWorker(engine, exclude, nil)
}

func (p *Scheduler) NextWithWorker(engine contract.EngineKind, exclude map[string]bool, ready func(store.Account) bool) (store.Account, error) {
	return p.NextFor(engine, exclude, ready, "", true)
}

func (p *Scheduler) NextFor(engine contract.EngineKind, exclude map[string]bool, ready func(store.Account) bool, role string, allowAPI bool) (store.Account, error) {
	accounts, err := p.db.Accounts(engine)
	if err != nil {
		return store.Account{}, err
	}
	now := time.Now()
	for _, kind := range []contract.AuthKind{contract.AuthOAuthSubscription, contract.AuthAPIKey} {
		if kind == contract.AuthAPIKey && !allowAPI {
			continue
		}
		var tier []store.Account
		for _, a := range accounts {
			if a.Auth != kind || !a.Accessible(role) || exclude[a.ID] || !(Eligible(a, now) || EligibleWorker(a, now, ready)) {
				continue
			}
			if len(tier) > 0 && a.Priority != tier[0].Priority {
				break
			}
			tier = append(tier, a)
		}
		if len(tier) > 0 {
			key := group{engine, kind, tier[0].Priority}
			p.mu.Lock()
			n := p.next[key]
			p.next[key]++
			p.mu.Unlock()
			return tier[n%uint64(len(tier))], nil
		}
	}
	return store.Account{}, ErrUnavailable
}

type Failure string

const (
	RateLimited  Failure = "rate_limited"
	Exhausted    Failure = "window_exhausted"
	Unauthorized Failure = "unauthorized"
	Other        Failure = "failed"
)

// ClassifyDSH matches only provider error fields. Model output may itself
// contain the text "40003" and must never cause replay.
func ClassifyDSH(code int, body []byte) Failure {
	if code == http.StatusPaymentRequired {
		return Exhausted
	}
	var envelope struct{ Code, Error, Data json.RawMessage }
	if json.Unmarshal(body, &envelope) == nil {
		var nested struct{ Code json.RawMessage }
		var data struct {
			Code json.RawMessage `json:"biz_code"`
		}
		if len(envelope.Error) > 0 && envelope.Error[0] == '{' {
			_ = json.Unmarshal(envelope.Error, &nested)
		}
		if len(envelope.Data) > 0 && envelope.Data[0] == '{' {
			_ = json.Unmarshal(envelope.Data, &data)
		}
		for _, v := range []json.RawMessage{envelope.Code, nested.Code, data.Code} {
			if string(v) == "40003" || string(v) == `"40003"` {
				return Unauthorized
			}
		}
	}
	return Classify(code, body)
}

func Classify(code int, body []byte) Failure {
	if code == http.StatusUnauthorized {
		return Unauthorized
	}
	if code == 429 || code == 403 || code == 402 || code == 400 {
		text := strings.ToLower(string(body))
		for _, marker := range []string{"insufficient_quota", "quota_exceeded", "quota exhausted", "usage_limit_reached", "resource_exhausted", "window exhausted", "credit balance is too low"} {
			if strings.Contains(text, marker) {
				return Exhausted
			}
		}
		if code == 429 {
			return RateLimited
		}
	}
	return Other
}

func (p *Scheduler) Fail(a store.Account, reason Failure, retryAfter string) error {
	if reason == Unauthorized {
		return p.db.MarkUnhealthy(a.ID)
	}
	now := time.Now()
	until := now.Add(30 * time.Second)
	if reason == Exhausted {
		until = now.Add(time.Hour)
	}
	if seconds, err := strconv.ParseInt(strings.TrimSpace(retryAfter), 10, 32); err == nil && seconds > 0 {
		until = now.Add(time.Duration(seconds) * time.Second)
	} else if date, err := http.ParseTime(retryAfter); err == nil && date.After(now) {
		until = date
	}
	return p.db.Cooldown(a.ID, until)
}
