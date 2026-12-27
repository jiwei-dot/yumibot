package contract

type DelegateMode string

const (
	DelegateModeWait  DelegateMode = "wait"
	DelegateModeAsync DelegateMode = "async"
)

// DelegateRequest is the entire C4 input. Identity, ancestry and quota
// come exclusively from the authenticated parent lease and server state.
type DelegateRequest struct {
	Prompt     string       `json:"prompt"`
	EngineHint EngineKind   `json:"engine_hint,omitempty"`
	Mode       DelegateMode `json:"mode,omitempty"`
}

type DelegateResult struct {
	TaskID string     `json:"task_id"`
	Status TurnStatus `json:"status"`
	Answer string     `json:"answer,omitempty"`
	Error  string     `json:"error,omitempty"`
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
	Events []TurnEvent
	Err    error
}

type ProjectedResponse struct {
	TurnID string           `json:"turn_id,omitempty"`
	Status TurnStatus       `json:"status,omitempty"`
	Engine EngineKind       `json:"engine,omitempty"`
	Model  string           `json:"model,omitempty"`
	Effort string           `json:"effort,omitempty"`
	Events []ProjectedEvent `json:"events,omitempty"`
	Error  *ProjectedError  `json:"error,omitempty"`
}

type ProjectedEvent struct {
	TurnID   string         `json:"turn_id"`
	Sequence int64          `json:"sequence"`
	Kind     TurnEventKind  `json:"kind"`
	Status   TurnStatus     `json:"status,omitempty"`
	Text     string         `json:"text,omitempty"`
	File     *ProjectedFile `json:"file,omitempty"`
}

type ProjectedFile struct {
	ID        string `json:"attachment_id"`
	Name      string `json:"name"`
	SizeBytes int64  `json:"size_bytes"`
}

type ProjectedError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
