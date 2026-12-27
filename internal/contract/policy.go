package contract

import "time"

type DelegateMode string

const (
	DelegateModeWait  DelegateMode = "wait"
	DelegateModeAsync DelegateMode = "async"
)

// DelegateRequest is the entire C4 input. Identity, ancestry and quota
// come exclusively from the authenticated parent lease and server state.
type DelegateRequest struct {
	Task       string       `json:"task,omitempty"`
	Prompt     string       `json:"prompt,omitempty"`
	Engine     EngineKind   `json:"engine,omitempty"`
	Model      string       `json:"model,omitempty"`
	Effort     string       `json:"effort,omitempty"`
	Role       string       `json:"role,omitempty"`
	Title      string       `json:"title,omitempty"`
	EngineHint EngineKind   `json:"engine_hint,omitempty"`
	Mode       DelegateMode `json:"mode,omitempty"`
}

type DelegateResult struct {
	TaskID string     `json:"task_id"`
	Status TurnStatus `json:"status"`
	Answer string     `json:"answer,omitempty"`
	Error  string     `json:"error,omitempty"`
}

type TaskStatusRequest struct {
	TaskID string `json:"task_id"`
}

type TaskStatusResult struct {
	TaskID  string     `json:"task_id"`
	Status  TurnStatus `json:"status"`
	Engine  EngineKind `json:"engine"`
	Model   string     `json:"model"`
	Effort  string     `json:"effort"`
	Title   string     `json:"title"`
	Role    string     `json:"role"`
	Summary string     `json:"summary,omitempty"`
	Error   string     `json:"error,omitempty"`
}

type WaitTasksRequest struct {
	TaskIDs []string `json:"task_ids"`
}

type WaitTasksResult struct {
	Tasks []DelegateResult `json:"tasks"`
}

type CancelTaskRequest struct {
	TaskID string `json:"task_id"`
}

// PolicyProjector is the single C5 boundary for live events, replay,
// REST responses and errors. Only the projected types may reach the web.
type PolicyProjector interface {
	Project(policy ProductPolicy, payload ProjectionInput) ProjectedResponse
}

type ProjectionInput struct {
	Turn   *Turn
	Prompt string // Stored display prompt only, without engine input or handoff.
	Events []TurnEvent
	Err    error
}

type ProjectedResponse struct {
	TurnID       string           `json:"turn_id,omitempty"`
	ParentTurnID string           `json:"parent_turn_id,omitempty"`
	CreatedAt    time.Time        `json:"created_at,omitempty,omitzero"`
	Status       TurnStatus       `json:"status,omitempty"`
	Prompt       string           `json:"prompt,omitempty"`
	Title        string           `json:"title,omitempty"`
	Role         string           `json:"role,omitempty"`
	Engine       EngineKind       `json:"engine,omitempty"`
	Model        string           `json:"model,omitempty"`
	Effort       string           `json:"effort,omitempty"`
	Events       []ProjectedEvent `json:"events,omitempty"`
	Error        *ProjectedError  `json:"error,omitempty"`
}

type ProjectedEvent struct {
	TurnID   string         `json:"turn_id"`
	Sequence int64          `json:"sequence"`
	Time     time.Time      `json:"time,omitempty,omitzero"`
	Kind     TurnEventKind  `json:"kind"`
	Status   TurnStatus     `json:"status,omitempty"`
	Text     string         `json:"text,omitempty"`
	Work     *ProjectedWork `json:"work,omitempty"`
	File     *ProjectedFile `json:"file,omitempty"`
}

// ProjectedWork is an explicit C5 allowlist, independent of engine metadata.
type ProjectedWork struct {
	ID     string `json:"id,omitempty"`
	Kind   string `json:"kind"`
	Phase  string `json:"phase,omitempty"`
	Name   string `json:"name,omitempty"`
	Target string `json:"target,omitempty"`
}

type ProjectedFile struct {
	ID        string `json:"attachment_id"`
	Name      string `json:"name"`
	SizeBytes int64  `json:"size_bytes"`
}

const (
	ErrCodeQuotaWindowExceeded = "quota_window_exceeded"
	ErrCodeQuotaRootExceeded   = "quota_root_exceeded"
	ErrCodeRateLimited         = "rate_limited"
	ErrCodeConcurrencyExceeded = "concurrency_exceeded"
	ErrCodeModelNotAllowed     = "model_not_allowed"
	ErrCodeUserDisabled        = "user_disabled"
	ErrCodeCapacityUnavailable = "capacity_unavailable"
)

type ProjectedError struct {
	Code              string    `json:"code"`
	Message           string    `json:"message"`
	RetryAfterSeconds int       `json:"retry_after_seconds,omitempty"`
	NextReleaseAt     time.Time `json:"next_release_at,omitempty,omitzero"`
}
