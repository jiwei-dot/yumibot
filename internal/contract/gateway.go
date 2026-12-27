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
	ScopeGatewayProxy LeaseScope = "gateway_proxy"
	ScopeDelegateTask LeaseScope = "delegate_task"
)

type LeaseRequest struct {
	UserID       string       `json:"user_id"`
	SandboxID    string       `json:"sandbox_id"`
	ThreadID     string       `json:"thread_id"`
	TurnID       string       `json:"turn_id"`
	ParentTurnID string       `json:"parent_turn_id,omitempty"`
	RootTurnID   string       `json:"root_turn_id"`
	Scopes       []LeaseScope `json:"scopes"`
	TTLSeconds   int64        `json:"ttl_seconds"`
}

// LeaseClaims is the authoritative identity returned by gatewayd after verifying
// a short-lived lease token.
type LeaseClaims struct {
	UserID       string       `json:"user_id"`
	SandboxID    string       `json:"sandbox_id"`
	ThreadID     string       `json:"thread_id"`
	TurnID       string       `json:"turn_id"`
	ParentTurnID string       `json:"parent_turn_id,omitempty"`
	RootTurnID   string       `json:"root_turn_id"`
	Scopes       []LeaseScope `json:"scopes"`
	ExpiresAt    time.Time    `json:"expires_at"`
}

// Lease.Token is the opaque short-lived bearer for C3 and, when scoped, C4.
// Provider credentials stay in gatewayd.
type Lease struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// UsageFilter matches optional IDs and the half-open interval [From, Until).
type UsageFilter struct {
	UserID     string    `json:"user_id,omitempty"`
	RootTurnID string    `json:"root_turn_id,omitempty"`
	TurnID     string    `json:"turn_id,omitempty"`
	From       time.Time `json:"from,omitzero"`
	Until      time.Time `json:"until,omitzero"`
}

type UsageSummary struct {
	InputTokens  int64            `json:"input_tokens"`
	OutputTokens int64            `json:"output_tokens"`
	CostMicros   int64            `json:"cost_micros"`
	Attempts     []AttemptSummary `json:"attempts"`
}

// AttemptSummary preserves account attribution across retries of a single request.
type AttemptSummary struct {
	ID                string      `json:"id"`
	RequestID         string      `json:"request_id"`
	TurnID            string      `json:"turn_id"`
	AccountID         string      `json:"account_id"`
	ProviderRequestID string      `json:"provider_request_id,omitempty"`
	Engine            EngineKind  `json:"engine"`
	AuthKind          AuthKind    `json:"auth_kind"`
	UsageSource       UsageSource `json:"usage_source"`
	InputTokens       int64       `json:"input_tokens"`
	OutputTokens      int64       `json:"output_tokens"`
	CostMicros        int64       `json:"cost_micros"`
	Status            string      `json:"status"`
}
