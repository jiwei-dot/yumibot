// Package contract defines the shared YumiBot wire types and component interfaces.
// Implementations, validation and persistence belong to the owning components.
package contract

import "time"

type EngineKind string

const (
	EngineClaude      EngineKind = "claude"
	EngineCodex       EngineKind = "codex"
	EngineGrok        EngineKind = "grok"
	EngineAntigravity EngineKind = "antigravity"
	EngineDSH         EngineKind = "dsh"
)

type AuthKind string

const (
	AuthOAuthSubscription AuthKind = "oauth_subscription"
	AuthAPIKey            AuthKind = "api_key"
)

type UsageSource string

const (
	UsageProviderExact UsageSource = "provider_exact"
	UsageEstimated     UsageSource = "estimated"
	UsageMissing       UsageSource = "missing"
)

type ProductPolicy struct {
	AllowModelSelection  bool `json:"allow_model_selection"`
	ShowExecutionDetails bool `json:"show_execution_details"`
	AllowMultiAgent      bool `json:"allow_multi_agent"`
}

// UserQuota expresses spending and concurrency limits in millionths of a US dollar.
// A root turn's limits include all descendants.
// For optional pointer fields: nil means unspecified/inherit, 0 blocks spending,
// and QuotaUnlimited (-1) explicitly disables the cap.
type UserQuota struct {
	Revision            int64       `json:"revision,omitempty"`
	Status              UserStatus  `json:"status,omitempty"`
	Preset              QuotaPreset `json:"preset,omitempty"`
	Rolling5hMicros     *int64      `json:"rolling_5h_micros,omitempty"`
	Rolling7dMicros     *int64      `json:"rolling_7d_micros,omitempty"`
	Rolling30dMicros    *int64      `json:"rolling_30d_micros,omitempty"`
	RootBudgetMicros    *int64      `json:"root_budget_micros,omitempty"`
	DailyAPIMicros      int64       `json:"daily_api_micros"`
	RootTurnAPIMicros   int64       `json:"root_turn_api_micros"`
	RequestsPerMinute   int         `json:"requests_per_minute"`
	MaxActiveRoots      *int        `json:"max_active_roots,omitempty"`
	MaxParallelRequests *int        `json:"max_parallel_requests,omitempty"`
	AllowAPIFallback    bool        `json:"allow_api_fallback,omitempty"`
	AllowedModels       []string    `json:"allowed_models,omitempty"`
}

type TurnStatus string

const (
	TurnPending        TurnStatus = "pending"
	TurnRunning        TurnStatus = "running"
	TurnWaitingForUser TurnStatus = "waiting_for_user"
	TurnSucceeded      TurnStatus = "succeeded"
	TurnFailed         TurnStatus = "failed"
	TurnCanceled       TurnStatus = "canceled"
)

// Turn is the control plane's authoritative task. A root has RootTurnID == ID.
type Turn struct {
	ID             string     `json:"id"`
	UserID         string     `json:"user_id"`
	SandboxID      string     `json:"sandbox_id"`
	ThreadID       string     `json:"thread_id"`
	ParentTurnID   string     `json:"parent_turn_id,omitempty"`
	RootTurnID     string     `json:"root_turn_id"`
	ReviewOfTurnID string        `json:"review_of_turn_id,omitempty"`
	ResumeOfTurnID string        `json:"resume_of_turn_id,omitempty"`
	Workspace      *WorkspaceRef `json:"workspace,omitempty"`
	Title          string        `json:"title,omitempty"`
	Role           string     `json:"role,omitempty"`
	Engine         EngineKind `json:"engine"`
	Model          string     `json:"model"`
	Effort         string     `json:"effort,omitempty"`
	RequestedMode  string     `json:"requested_mode"`
	Status         TurnStatus `json:"status"`
	CreatedAt      time.Time  `json:"created_at,omitzero"`
}

type TurnEventKind string

const (
	EventStatus   TurnEventKind = "status"
	EventProgress TurnEventKind = "progress"
	EventDetail   TurnEventKind = "detail"
	EventAnswer   TurnEventKind = "answer"
	EventFile     TurnEventKind = "file"
	EventError    TurnEventKind = "error"
)

// WorkDetail identifies a single operation across engine lifecycle events.
type WorkDetail struct {
	ID     string `json:"id,omitempty"`
	Kind   string `json:"kind"`            // reasoning | command | file | tool | delegation | commentary
	Phase  string `json:"phase,omitempty"` // running | succeeded | failed | canceled
	Name   string `json:"name,omitempty"`
	Target string `json:"target,omitempty"`
}

const MaxWorkTargetRunes = 240

// BriefTarget bounds a work label without splitting a UTF-8 character.
func BriefTarget(target string) string {
	n := 0
	for i := range target {
		if n == MaxWorkTargetRunes {
			return target[:i]
		}
		n++
	}
	return target
}

// HumanHandoffRequest asks the user to take over the cloud desktop or confirm an action.
type HumanHandoffRequest struct {
	Reason      string `json:"reason"`
	Instruction string `json:"instruction"`
	OpenDesktop bool   `json:"open_desktop"`
}

// DeliverableFile summarizes a workspace file created or modified during a root turn.
type DeliverableFile struct {
	Path      string `json:"path"`
	Name      string `json:"name"`
	SizeBytes int64  `json:"size_bytes"`
	Kind      string `json:"kind"` // image | video | audio | pdf | html | markdown | code | file
}

// TurnEvent is internal. Sequence orders replay within a turn.
type TurnEvent struct {
	TurnID           string               `json:"turn_id"`
	Sequence         int64                `json:"sequence"`
	Time             time.Time            `json:"time"`
	Kind             TurnEventKind        `json:"kind"`
	Status           TurnStatus           `json:"status,omitempty"`
	Text             string               `json:"text,omitempty"`
	ProviderThreadID string               `json:"provider_thread_id,omitempty"`
	Work             *WorkDetail          `json:"work,omitempty"`
	File             *AttachmentRef       `json:"file,omitempty"`
	Handoff          *HumanHandoffRequest `json:"handoff,omitempty"`
	Deliverables     []DeliverableFile    `json:"deliverables,omitempty"`
	ThreadStatus     TurnStatus           `json:"thread_status,omitempty"`
	ThreadRevision   int64                `json:"thread_revision,omitempty"`
}

// AttachmentRef is resolved by the control plane after checking ownership.
type AttachmentRef struct {
	ID            string `json:"attachment_id"`
	UserID        string `json:"user_id"`
	ThreadID      string `json:"thread_id"`
	Name          string `json:"name"`
	WorkspacePath string `json:"workspace_path"`
	SizeBytes     int64  `json:"size_bytes"`
}

type SandboxState string

const (
	SandboxRunning SandboxState = "running"
	SandboxPaused  SandboxState = "paused"
	SandboxStopped SandboxState = "stopped"
)

type SandboxInfo struct {
	ID     string       `json:"id"`
	UserID string       `json:"user_id"`
	State  SandboxState `json:"state"`
}
