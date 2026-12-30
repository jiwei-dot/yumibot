package live

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

// TurnMetrics is the turn log allowlist. Only generated IDs, fixed
// categories, configured provider names, counts and timings belong here.
type TurnMetrics struct {
	TraceID              string              `json:"trace_id"`
	Kind                 string              `json:"kind"`
	Engine               contract.EngineKind `json:"engine"`
	Model                string              `json:"model"`
	FallbackCount        int                 `json:"fallback_count"`
	VisionCalls          int                 `json:"vision_calls"`
	AppliedActions       int                 `json:"applied_actions"`
	UnchangedBatches     int                 `json:"unchanged_batches"`
	RoutineSayCount      int                 `json:"routine_say_count"` // emitted speech outside questions
	ReplyCount           int                 `json:"reply_count"`
	AnnotationCount      int                 `json:"annotation_count"` // individual items
	AskCount             int                 `json:"ask_count"`
	DoneReason           string              `json:"done_reason"`
	CaptureMS            int64               `json:"capture_ms"`
	ModelTTFBMS          int64               `json:"model_ttfb_ms"`
	DecisionReadyMS      int64               `json:"decision_ready_ms"`
	ModelTotalMS         int64               `json:"model_total_ms"`
	ActMS                int64               `json:"act_ms"`
	SettleMS             int64               `json:"settle_ms"` // wall time including settle captures
	TTFA_MS              int64               `json:"ttfa_ms"`
	GoalMS               int64               `json:"goal_ms"`
	FinishedMS           int64               `json:"finished_ms"`
	FinalToFirstActionMS int64               `json:"final_to_first_action_ms"`
	FinalToFinishMS      int64               `json:"final_to_finish_ms"`
	ReusedPreflight      bool                `json:"reused_preflight"`
}

// Each worker owns its recorder, even while a new utterance interrupts it.
type turnRecorder struct {
	TurnMetrics
	start time.Time
}

func newTurnRecorder(start time.Time, local bool) *turnRecorder {
	m := &turnRecorder{start: start}
	m.TraceID = uuid.NewString()
	m.Kind = "vision"
	if local {
		m.Kind = "local"
	}
	return m
}

type modelTiming struct {
	start, firstData, decision time.Time
}

// Model timings sum per-attempt latencies, including retries. The final
// provider identifies the model that returned the last decision or error.
func (m *turnRecorder) modelCall(p provider, timing modelTiming) {
	m.Engine, m.Model = p.engine, p.model
	m.VisionCalls++
	if !timing.firstData.IsZero() {
		m.ModelTTFBMS += timing.firstData.Sub(timing.start).Milliseconds()
	}
	if !timing.decision.IsZero() {
		m.DecisionReadyMS += timing.decision.Sub(timing.start).Milliseconds()
	}
	m.ModelTotalMS += time.Since(timing.start).Milliseconds()
}

// Count a delivered reply or annotation as a first result, without
// inflating desktop action counts. A sub-millisecond result is valid.
func (m *turnRecorder) firstResult(elapsed int64) {
	if m.AppliedActions == 0 && m.ReplyCount == 0 && m.AnnotationCount == 0 {
		m.TTFA_MS, m.FinalToFirstActionMS = elapsed, elapsed
	}
}

func (m *turnRecorder) applied() {
	m.GoalMS = time.Since(m.start).Milliseconds()
	m.firstResult(m.GoalMS)
	m.AppliedActions++
}

func (m *turnRecorder) finish(ctx context.Context, err error) {
	switch {
	case errors.Is(err, errIgnored):
		m.DoneReason = "ignored"
	case errors.Is(err, errWaiting):
		m.DoneReason = "ask_user"
	case errors.Is(err, context.Canceled) || ctx.Err() != nil:
		m.DoneReason = "canceled"
	case err != nil:
		m.DoneReason = "error"
	case m.DoneReason == "":
		m.DoneReason = "done"
	}
	m.FinishedMS = time.Since(m.start).Milliseconds()
	m.FinalToFinishMS = m.FinishedMS
	recentTurns.add(m.TurnMetrics)
	queueMetrics(m.TurnMetrics)
}

// UtteranceMetrics never carries a client ID, text, action, or error string.
// A turn and its initiating utterance share a server-generated trace ID.
type UtteranceMetrics struct {
	TraceID              string `json:"trace_id"`
	Source               string `json:"source"`
	Outcome              string `json:"outcome"`
	AudioFrames          int    `json:"audio_frames"`
	Chars                int    `json:"chars"`
	SwitchedEpoch        bool   `json:"switched_epoch"`
	CancelSource         string `json:"cancel_source"`
	DurationMS           int64  `json:"duration_ms"`
	FinalToFirstActionMS int64  `json:"final_to_first_action_ms"`
	FinalToFinishMS      int64  `json:"final_to_finish_ms"`
	ReusedPreflight      bool   `json:"reused_preflight"`
}

func (m UtteranceMetrics) record(start time.Time, outcome string) {
	if m.TraceID == "" {
		m.TraceID = uuid.NewString()
	}
	m.Outcome = outcome
	m.DurationMS = time.Since(start).Milliseconds()
	recentUtterances.add(m)
	queueMetrics(m)
	log.Printf("live trace_id=%s source=%s outcome=%s audio_frames=%d chars=%d switched_epoch=%t cancel_source=%s duration_ms=%d f2fa_ms=%d f2fin_ms=%d reused_preflight=%t",
		m.TraceID, m.Source, m.Outcome, m.AudioFrames, m.Chars, m.SwitchedEpoch, m.CancelSource, m.DurationMS,
		m.FinalToFirstActionMS, m.FinalToFinishMS, m.ReusedPreflight)
}

type metric interface{ TurnMetrics | UtteranceMetrics }

func queueMetrics[T metric](m T) {
	if path := os.Getenv("LIVE_METRICS_LOG"); path != "" {
		select {
		case metricsQueue() <- logEntry{path, m}:
		default: // Drop disk output if the writer stalls.
		}
	}
}

type turnHistory = metricHistory[TurnMetrics]

var recentTurns turnHistory
var recentUtterances metricHistory[UtteranceMetrics]

type metricHistory[T metric] struct {
	mu          sync.Mutex
	entries     [64]T
	next, count int
}

func (h *metricHistory[T]) add(m T) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.entries[h.next] = m
	h.next = (h.next + 1) % len(h.entries)
	h.count = min(h.count+1, len(h.entries))
}

func (h *metricHistory[T]) snapshot() []T {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]T, h.count)
	for i := range out {
		out[i] = h.entries[(h.next+len(h.entries)-h.count+i)%len(h.entries)]
	}
	return out
}

type logEntry struct {
	path  string
	value any
}

// Only the single writer touches the filesystem. A missing or unwritable
// log must never surface as a Live error or delay desktop control.
var metricsQueue = sync.OnceValue(func() chan logEntry {
	queue := make(chan logEntry, 64)
	go func() {
		for entry := range queue {
			f, err := os.OpenFile(entry.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			if err == nil {
				_ = json.NewEncoder(f).Encode(entry.value)
				_ = f.Close()
			}
		}
	}()
	return queue
})

func (m UtteranceMetrics) finish(turn *turnRecorder, result *execution, parentErr, ctxErr error) {
	outcome := "done"
	switch turn.DoneReason {
	case "ask_user":
		outcome = "ask_confirm"
		if result.askKind == "clarify" {
			outcome = "ask_clarify"
		}
	case "ignored", "error":
		outcome = turn.DoneReason
	case "canceled":
		outcome = "canceled"
		switch {
		case parentErr != nil:
			m.CancelSource = "disconnect"
		case ctxErr == context.DeadlineExceeded:
			m.CancelSource = "timeout"
		case result.cancelSource != "":
			m.CancelSource = result.cancelSource
		default:
			m.CancelSource = "desktop"
		}
	case "max_steps":
		outcome = "blocked"
	default:
		if result.blocked {
			outcome = "blocked"
		} else if turn.Kind == "local" {
			outcome = "local"
		}
	}
	m.FinalToFirstActionMS = turn.FinalToFirstActionMS
	m.FinalToFinishMS = turn.FinalToFinishMS
	m.ReusedPreflight = turn.ReusedPreflight
	m.record(turn.start, outcome)
}
