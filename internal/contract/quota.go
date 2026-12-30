package contract

import (
	"context"
	"errors"
	"slices"
	"time"
)

// QuotaUnlimited explicitly removes a numeric cap when configured by an admin.
const QuotaUnlimited int64 = -1

type UserStatus string

const (
	UserActive   UserStatus = "active"
	UserDisabled UserStatus = "disabled"
)

type AccessScope string

const (
	AccessOwnerOnly AccessScope = "owner_only"
	AccessShared    AccessScope = "shared"
)

type CostSource string

const (
	CostProviderReported CostSource = "provider_reported"
	CostPriceTable       CostSource = "price_table"
	CostReservation      CostSource = "reservation"
	CostUnpriced         CostSource = "unpriced"
)

type QuotaPreset string

const (
	PresetInvited QuotaPreset = "invited"
	PresetTrusted QuotaPreset = "trusted"
	PresetAdmin   QuotaPreset = "admin"
	PresetCustom  QuotaPreset = "custom"
)

func Int64Ptr(v int64) *int64 { return &v }
func IntPtr(v int) *int       { return &v }

// PresetQuota returns the canonical quota policy for a named preset.
// Returns false for unknown or custom presets.
func PresetQuota(preset QuotaPreset) (UserQuota, bool) {
	switch preset {
	case PresetInvited:
		return UserQuota{
			Preset:              PresetInvited,
			Status:              UserActive,
			Rolling5hMicros:     Int64Ptr(QuotaUnlimited),
			Rolling7dMicros:     Int64Ptr(QuotaUnlimited),
			Rolling30dMicros:    Int64Ptr(20_000_000),
			RootBudgetMicros:    Int64Ptr(5_000_000),
			DailyAPIMicros:      20_000_000,
			RootTurnAPIMicros:   5_000_000,
			RequestsPerMinute:   90,
			MaxActiveRoots:      IntPtr(1),
			MaxParallelRequests: IntPtr(4),
			AllowAPIFallback:    false,
		}, true
	case PresetTrusted:
		return UserQuota{
			Preset:              PresetTrusted,
			Status:              UserActive,
			Rolling5hMicros:     Int64Ptr(5_000_000),
			Rolling7dMicros:     Int64Ptr(25_000_000),
			Rolling30dMicros:    Int64Ptr(75_000_000),
			RootBudgetMicros:    Int64Ptr(2_000_000),
			DailyAPIMicros:      2_000_000,
			RootTurnAPIMicros:   1_000_000,
			RequestsPerMinute:   30,
			MaxActiveRoots:      IntPtr(2),
			MaxParallelRequests: IntPtr(4),
			AllowAPIFallback:    true,
		}, true
	case PresetAdmin:
		return UserQuota{
			Preset:              PresetAdmin,
			Status:              UserActive,
			Rolling5hMicros:     Int64Ptr(QuotaUnlimited),
			Rolling7dMicros:     Int64Ptr(QuotaUnlimited),
			Rolling30dMicros:    Int64Ptr(QuotaUnlimited),
			RootBudgetMicros:    Int64Ptr(QuotaUnlimited),
			DailyAPIMicros:      QuotaUnlimited,
			RootTurnAPIMicros:   QuotaUnlimited,
			RequestsPerMinute:   120,
			MaxActiveRoots:      IntPtr(4),
			MaxParallelRequests: IntPtr(8),
			AllowAPIFallback:    true,
		}, true
	default:
		return UserQuota{}, false
	}
}

var ErrInvalidQuota = errors.New("invalid quota policy")

func validCap(v int64) bool { return v >= 0 || v == QuotaUnlimited }

func validCapPtr(v *int64) bool { return v == nil || validCap(*v) }

func validCountPtr(v *int) bool { return v == nil || *v >= 0 || int64(*v) == QuotaUnlimited }

// ValidateQuota enforces non-negative caps (or explicit QuotaUnlimited = -1).
func ValidateQuota(q UserQuota) error {
	if q.Status != "" && q.Status != UserActive && q.Status != UserDisabled {
		return ErrInvalidQuota
	}
	if q.Preset != "" && !slices.Contains([]QuotaPreset{PresetInvited, PresetTrusted, PresetAdmin, PresetCustom}, q.Preset) {
		return ErrInvalidQuota
	}
	if !validCap(q.DailyAPIMicros) || !validCap(q.RootTurnAPIMicros) {
		return ErrInvalidQuota
	}
	if q.RequestsPerMinute < 0 && int64(q.RequestsPerMinute) != QuotaUnlimited {
		return ErrInvalidQuota
	}
	if !validCapPtr(q.Rolling5hMicros) || !validCapPtr(q.Rolling7dMicros) ||
		!validCapPtr(q.Rolling30dMicros) || !validCapPtr(q.RootBudgetMicros) {
		return ErrInvalidQuota
	}
	if !validCountPtr(q.MaxActiveRoots) || !validCountPtr(q.MaxParallelRequests) {
		return ErrInvalidQuota
	}
	return nil
}

// AccountBudgetConfig protects shared owner subscriptions from collective drain.
type AccountBudgetConfig struct {
	AccessScope         AccessScope `json:"access_scope,omitempty"`
	Shared5hMicros      *int64      `json:"shared_5h_micros,omitempty"`
	Shared7dMicros      *int64      `json:"shared_7d_micros,omitempty"`
	OwnerReservePercent int         `json:"owner_reserve_percent,omitempty"`
	MaxParallelRequests int         `json:"max_parallel_requests,omitempty"`
}

// QuotaWindowSnapshot is a safe, user-facing budget window view.
type QuotaWindowSnapshot struct {
	Kind            string    `json:"kind"` // rolling_5h | rolling_7d | rolling_30d | daily_api | root_budget
	LimitMicros     int64     `json:"limit_micros"`
	UsedMicros      int64     `json:"used_micros"`
	ReservedMicros  int64     `json:"reserved_micros"`
	RemainingMicros int64     `json:"remaining_micros"`
	Unlimited       bool      `json:"unlimited,omitempty"`
	NextReleaseAt   time.Time `json:"next_release_at,omitempty,omitzero"`
}

type CounterSnapshot struct {
	Used      int  `json:"used"`
	Limit     int  `json:"limit"`
	Unlimited bool `json:"unlimited,omitempty"`
}

type TodayUsageSnapshot struct {
	InputTokens          int64 `json:"input_tokens"`
	CachedInputTokens    int64 `json:"cached_input_tokens"`
	CacheCreationTokens  int64 `json:"cache_creation_tokens"`
	OutputTokens         int64 `json:"output_tokens"`
	ReasoningTokens      int64 `json:"reasoning_tokens"`
	APICostMicros        int64 `json:"api_cost_micros"`
	EquivalentCostMicros int64 `json:"equivalent_cost_micros"`
	BudgetChargeMicros   int64 `json:"budget_charge_micros"`
}

// QuotaSnapshot is returned by GET /api/usage/me. It MUST NEVER contain
// operator account IDs, pool IDs, provider request IDs, or other users' data.
type QuotaSnapshot struct {
	AsOf        time.Time             `json:"as_of"`
	Status      UserStatus            `json:"status"`
	Preset      QuotaPreset           `json:"preset,omitempty"`
	Windows     []QuotaWindowSnapshot `json:"windows"`
	Requests    CounterSnapshot       `json:"requests"`
	ActiveRoots CounterSnapshot       `json:"active_roots"`
	Today       TodayUsageSnapshot    `json:"today"`
}

// TurnUsageSummary is a safe, per-root-turn usage rollup for the owning user.
type TurnUsageSummary struct {
	RootTurnID           string     `json:"root_turn_id"`
	InputTokens          int64      `json:"input_tokens"`
	CachedInputTokens    int64      `json:"cached_input_tokens"`
	CacheCreationTokens  int64      `json:"cache_creation_tokens"`
	OutputTokens         int64      `json:"output_tokens"`
	ReasoningTokens      int64      `json:"reasoning_tokens"`
	APICostMicros        int64      `json:"api_cost_micros"`
	EquivalentCostMicros int64      `json:"equivalent_cost_micros"`
	BudgetChargeMicros   int64      `json:"budget_charge_micros"`
	ReservedMicros       int64      `json:"reserved_micros"`
	Attempts             int        `json:"attempts"`
	UpdatedAt            time.Time  `json:"updated_at,omitempty,omitzero"`
	CostSource           CostSource `json:"cost_source,omitempty"`
}

// UsageBucket aggregates usage by user, engine, or model for admin analytics.
type UsageBucket struct {
	Key                  string `json:"key"`
	Label                string `json:"label,omitempty"`
	Attempts             int    `json:"attempts"`
	InputTokens          int64  `json:"input_tokens"`
	CachedInputTokens    int64  `json:"cached_input_tokens"`
	CacheCreationTokens  int64  `json:"cache_creation_tokens"`
	OutputTokens         int64  `json:"output_tokens"`
	ReasoningTokens      int64  `json:"reasoning_tokens"`
	APICostMicros        int64  `json:"api_cost_micros"`
	EquivalentCostMicros int64  `json:"equivalent_cost_micros"`
	BudgetChargeMicros   int64  `json:"budget_charge_micros"`
	ReservedMicros       int64  `json:"reserved_micros"`
}

// TurnDenial is a trusted, typed C3 rejection reason persisted by gatewayd
// and projected safely to the user via C5.
type TurnDenial struct {
	Code              string    `json:"code"`
	Window            string    `json:"window,omitempty"`
	RetryAfterSeconds int       `json:"retry_after_seconds,omitempty"`
	NextReleaseAt     time.Time `json:"next_release_at,omitempty,omitzero"`
	OccurredAt        time.Time `json:"occurred_at,omitempty,omitzero"`
}

// GatewayQuotaExt extends GatewayControlClient with W21 user revocation,
// safe quota snapshots, and trusted turn-denial lookup without breaking
// existing minimal mocks.
type GatewayQuotaExt interface {
	RevokeUser(ctx context.Context, userID string) error
	QueryQuotaSnapshot(ctx context.Context, userID string) (QuotaSnapshot, error)
	QueryTurnUsage(ctx context.Context, userID, rootTurnID string) (TurnUsageSummary, error)
	QueryTurnDenial(ctx context.Context, turnID string) (*TurnDenial, error)
}
