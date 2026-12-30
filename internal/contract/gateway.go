package contract

import (
	"context"
	"time"
)

// GatewayControlClient is the authenticated C1 interface to gatewayd.
type GatewayControlClient interface {
	IssueLease(ctx context.Context, req LeaseRequest) (Lease, error)
	VerifyLease(ctx context.Context, token string, requiredScope LeaseScope) (LeaseClaims, error)
	RevokeTree(ctx context.Context, turnID string) error
	SyncUserQuota(ctx context.Context, userID string, quota UserQuota) error
	QueryUsage(ctx context.Context, filter UsageFilter) (UsageSummary, error)
}

type LeaseScope string

const (
	ScopeGatewayRealtime LeaseScope = "gateway_realtime"
	ScopeGatewayProxy    LeaseScope = "gateway_proxy"
	ScopeDelegateTask    LeaseScope = "delegate_task"
	ScopeHumanHandoff    LeaseScope = "human_handoff"
)

type LeaseRequest struct {
	UserID         string       `json:"user_id"`
	UserRole       string       `json:"user_role,omitempty"`
	SandboxID      string       `json:"sandbox_id"`
	ThreadID       string       `json:"thread_id"`
	TurnID         string       `json:"turn_id"`
	ParentTurnID   string       `json:"parent_turn_id,omitempty"`
	RootTurnID     string       `json:"root_turn_id"`
	Engine         EngineKind   `json:"engine,omitempty"`
	Model          string       `json:"model,omitempty"`
	Effort         string       `json:"effort,omitempty"`
	PolicyRevision int64        `json:"policy_revision,omitempty"`
	Scopes         []LeaseScope `json:"scopes"`
	TTLSeconds     int64        `json:"ttl_seconds"`
}

// LeaseClaims is the authoritative identity returned by gatewayd after verifying
// a short-lived lease token.
type LeaseClaims struct {
	UserID         string       `json:"user_id"`
	UserRole       string       `json:"user_role,omitempty"`
	SandboxID      string       `json:"sandbox_id"`
	ThreadID       string       `json:"thread_id"`
	TurnID         string       `json:"turn_id"`
	ParentTurnID   string       `json:"parent_turn_id,omitempty"`
	RootTurnID     string       `json:"root_turn_id"`
	Engine         EngineKind   `json:"engine,omitempty"`
	Model          string       `json:"model,omitempty"`
	Effort         string       `json:"effort,omitempty"`
	PolicyRevision int64        `json:"policy_revision,omitempty"`
	Scopes         []LeaseScope `json:"scopes"`
	ExpiresAt      time.Time    `json:"expires_at"`
}

// Lease.Token is the opaque short-lived bearer for C3 and, when scoped, C4.
// Provider credentials stay in gatewayd.
type Lease struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// UsageFilter matches optional IDs and the half-open interval [From, Until).
type UsageFilter struct {
	UserID     string     `json:"user_id,omitempty"`
	RootTurnID string     `json:"root_turn_id,omitempty"`
	TurnID     string     `json:"turn_id,omitempty"`
	Engine     EngineKind `json:"engine,omitempty"`
	Model      string     `json:"model,omitempty"`
	From       time.Time  `json:"from,omitzero"`
	Until      time.Time  `json:"until,omitzero"`
	Limit      int        `json:"limit,omitempty"`
	Cursor     string     `json:"cursor,omitempty"`
}

type UsageSummary struct {
	InputTokens          int64            `json:"input_tokens"`
	CachedInputTokens    int64            `json:"cached_input_tokens,omitempty"`
	CacheCreationTokens  int64            `json:"cache_creation_tokens,omitempty"`
	OutputTokens         int64            `json:"output_tokens"`
	ReasoningTokens      int64            `json:"reasoning_tokens,omitempty"`
	CostMicros           int64            `json:"cost_micros"`
	EquivalentCostMicros int64            `json:"equivalent_cost_micros,omitempty"`
	BudgetChargeMicros   int64            `json:"budget_charge_micros,omitempty"`
	ReservedMicros       int64            `json:"reserved_micros,omitempty"`
	UnpricedAttempts     int              `json:"unpriced_attempts,omitempty"`
	UnmeteredAttempts    int              `json:"unmetered_attempts,omitempty"`
	ByUser               []UsageBucket    `json:"by_user,omitempty"`
	ByEngine             []UsageBucket    `json:"by_engine,omitempty"`
	ByModel              []UsageBucket    `json:"by_model,omitempty"`
	NextCursor           string           `json:"next_cursor,omitempty"`
	Attempts             []AttemptSummary `json:"attempts"`
}

// AttemptSummary preserves account attribution across retries of a single request.
type AttemptSummary struct {
	ID                   string      `json:"id"`
	RequestID            string      `json:"request_id"`
	UserID               string      `json:"user_id,omitempty"`
	RootTurnID           string      `json:"root_turn_id,omitempty"`
	TurnID               string      `json:"turn_id"`
	AccountID            string      `json:"account_id"`
	ProviderRequestID    string      `json:"provider_request_id,omitempty"`
	Engine               EngineKind  `json:"engine"`
	Model                string      `json:"model,omitempty"`
	Effort               string      `json:"effort,omitempty"`
	AuthKind             AuthKind    `json:"auth_kind"`
	UsageSource          UsageSource `json:"usage_source"`
	CostSource           CostSource  `json:"cost_source,omitempty"`
	InputTokens          int64       `json:"input_tokens"`
	CachedInputTokens    int64       `json:"cached_input_tokens,omitempty"`
	CacheCreationTokens  int64       `json:"cache_creation_tokens,omitempty"`
	OutputTokens         int64       `json:"output_tokens"`
	ReasoningTokens      int64       `json:"reasoning_tokens,omitempty"`
	CostMicros           int64       `json:"cost_micros"`
	EquivalentCostMicros int64       `json:"equivalent_cost_micros,omitempty"`
	BudgetChargeMicros   int64       `json:"budget_charge_micros,omitempty"`
	ReservedMicros       int64       `json:"reserved_micros,omitempty"`
	Status               string      `json:"status"`
	CreatedAt            time.Time   `json:"created_at,omitempty,omitzero"`
	SettledAt            time.Time   `json:"settled_at,omitempty,omitzero"`
}
