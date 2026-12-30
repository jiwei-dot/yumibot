package contract

import "context"

// DesktopFrame is a resized JPEG snapshot of the sandbox X11 display paired
// with a monotonically increasing screen_epoch and frame_hash so stale
// coordinates and real visual transitions can be detected reliably.
type DesktopFrame struct {
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	SourceWidth  int    `json:"source_width,omitempty"` // X11 pixels before resizing
	SourceHeight int    `json:"source_height,omitempty"`
	ScreenEpoch  int64  `json:"screen_epoch"`
	FrameHash    string `json:"frame_hash,omitempty"`
	ImageJPEG    []byte `json:"image_jpeg"`
}

type DesktopActionKind string

const (
	DesktopClick       DesktopActionKind = "click"
	DesktopDoubleClick DesktopActionKind = "double_click"
	DesktopRightClick  DesktopActionKind = "right_click"
	DesktopMove        DesktopActionKind = "move"
	DesktopDrag        DesktopActionKind = "drag"
	DesktopScroll      DesktopActionKind = "scroll"
	DesktopTypeText    DesktopActionKind = "type_text"
	DesktopPressKey    DesktopActionKind = "press_key"
	DesktopReleaseAll  DesktopActionKind = "release_all"
	DesktopOpenApp     DesktopActionKind = "open_app"
	DesktopWait        DesktopActionKind = "wait"
)

// DesktopAction carries normalized [0..1000] coordinates and epoch guards.
// The sandbox turn-runner validates control_epoch and screen_epoch before applying.
type DesktopAction struct {
	Kind         DesktopActionKind `json:"kind"`
	X            int               `json:"x,omitempty"`
	Y            int               `json:"y,omitempty"`
	ToX          int               `json:"to_x,omitempty"`
	ToY          int               `json:"to_y,omitempty"`
	DeltaY       int               `json:"delta_y,omitempty"`
	Text         string            `json:"text,omitempty"`
	Keys         []string          `json:"keys,omitempty"`
	App          string            `json:"app,omitempty"`
	WaitMS       int               `json:"wait_ms,omitempty"`
	ControlEpoch int64             `json:"control_epoch"`
	ScreenEpoch  int64             `json:"screen_epoch,omitempty"`
}

type DesktopActionResult struct {
	Applied     bool   `json:"applied"`
	Stale       bool   `json:"stale,omitempty"`
	Reason      string `json:"reason,omitempty"`
	ScreenEpoch int64  `json:"screen_epoch"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
}

// DesktopClient is the authenticated C2 desktop capture and actuation interface
// served by turn-runner inside a user's isolated sandbox.
type DesktopClient interface {
	CaptureDesktop(ctx context.Context, maxWidth int) (DesktopFrame, error)
	PerformDesktopAction(ctx context.Context, action DesktopAction) (DesktopActionResult, error)
	ResetDesktopControl(ctx context.Context, controlEpoch int64) error
}

// A11yDesktopClient optionally supplies a snapshot of the active desktop window.
type A11yDesktopClient interface {
	InspectA11y(ctx context.Context) (DesktopA11yTree, error)
}

// LiveState represents the browser-visible Live Drive session state (C5).
type LiveState string

const (
	LiveIdle      LiveState = "idle"
	LiveListening LiveState = "listening"
	LiveThinking  LiveState = "thinking"
	LiveActing    LiveState = "acting"
	LiveSpeaking  LiveState = "speaking"
	LiveWaiting   LiveState = "waiting"
	LivePaused    LiveState = "paused"
)

// LiveClientEvent is a JSON control message sent from the browser over /api/sandbox/live.
// Binary WebSocket frames on the same socket carry raw 16 kHz mono PCM16 audio chunks.
type LiveClientEvent struct {
	Type        string `json:"type"` // audio_start | audio_commit | audio_stop | utterance | interrupt | set_mode | confirm | voiceprint_enroll | voiceprint_toggle | voiceprint_clear
	UtteranceID string `json:"utterance_id,omitempty"`
	Mode        string `json:"mode,omitempty"` // continuous | single
	SampleRate  int    `json:"sample_rate,omitempty"`
	Text        string `json:"text,omitempty"`
	Reason      string `json:"reason,omitempty"` // barge_in | esc | take_control | human_input | stop | disconnect | snip | reset
	HandsFree   *bool  `json:"hands_free,omitempty"`
	VoiceOut    *bool  `json:"voice_out,omitempty"`
	Enabled     *bool  `json:"enabled,omitempty"`
	ActionID    string `json:"action_id,omitempty"`
	Approved    *bool  `json:"approved,omitempty"`
}

// LiveAnnotation is one normalized [0..1000] hand-drawn visual overlay item
// rendered on top of the desktop canvas (Skydive-style box, circle, arrow, line, callout).
type LiveAnnotation struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`            // box | circle | arrow | line | callout
	Color  string `json:"color,omitempty"` // blue | orange | green | red
	Box    []int  `json:"box,omitempty"`   // [x1, y1, x2, y2] in [0..1000]
	From   []int  `json:"from,omitempty"`  // [x, y] in [0..1000]
	To     []int  `json:"to,omitempty"`    // [x, y] in [0..1000]
	Anchor []int  `json:"anchor,omitempty"`
	Text   string `json:"text,omitempty"`
}

// LiveServerEvent is a sanitized C5 JSON event pushed to the browser over /api/sandbox/live.
type LiveServerEvent struct {
	Type                string           `json:"type"` // state | transcript | hud | canvas | reply | notice | ask | say | voiceprint | audio | audio_clear | error
	State               LiveState        `json:"state,omitempty"`
	ListenState         string           `json:"listen_state,omitempty"` // off | listening | speech | decoding | unavailable
	ControlEpoch        int64            `json:"control_epoch,omitempty"`
	RealtimeActive      *bool            `json:"realtime_active,omitempty"`
	AudioPCM16B64       string           `json:"audio_pcm16_b64,omitempty"`
	SampleRate          int              `json:"sample_rate,omitempty"`
	Generation          uint64           `json:"generation,omitempty"`
	ASRAvailable        *bool            `json:"asr_available,omitempty"`
	VoiceprintAvailable *bool            `json:"voiceprint_available,omitempty"`
	VoiceprintEnrolled  *bool            `json:"voiceprint_enrolled,omitempty"`
	VoiceprintEnabled   *bool            `json:"voiceprint_enabled,omitempty"`
	VoiceprintEnrolling *bool            `json:"voiceprint_enrolling,omitempty"`
	VisionEngine        string           `json:"vision_engine,omitempty"`
	UtteranceID         string           `json:"utterance_id,omitempty"`
	Text                string           `json:"text,omitempty"`
	Final               bool             `json:"final,omitempty"`
	Empty               bool             `json:"empty,omitempty"`
	Step                int              `json:"step,omitempty"`
	MaxSteps            int              `json:"max_steps,omitempty"`
	Done                bool             `json:"done,omitempty"`
	Goal                string           `json:"goal,omitempty"`
	ActionID            string           `json:"action_id,omitempty"`
	AskKind             string           `json:"ask_kind,omitempty"` // confirm | clarify
	Revision            int              `json:"revision,omitempty"`
	Mode                string           `json:"mode,omitempty"` // replace | clear
	Items               []LiveAnnotation `json:"items,omitempty"`
	Spotlight           bool             `json:"spotlight,omitempty"`
	ReplyID             string           `json:"reply_id,omitempty"`
	Title               string           `json:"title,omitempty"`
	Status              string           `json:"status,omitempty"` // answer | summary | blocked
	Anchor              []int            `json:"anchor,omitempty"` // [x, y] or [x1, y1, x2, y2] in [0..1000]
	Kind                string           `json:"kind,omitempty"`   // cursor | click | double_click | right_click | drag | scroll | highlight | clear
	HasCoords           bool             `json:"has_coords,omitempty"`
	X                   int              `json:"x,omitempty"`
	Y                   int              `json:"y,omitempty"`
	ToX                 int              `json:"to_x,omitempty"`
	ToY                 int              `json:"to_y,omitempty"`
	Box                 []int            `json:"box,omitempty"` // optional [x1, y1, x2, y2] in [0..1000]
	Label               string           `json:"label,omitempty"`
	Code                string           `json:"code,omitempty"`
	Message             string           `json:"message,omitempty"`
}
