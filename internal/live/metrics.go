package live

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

// TurnMetrics is the complete log allowlist. Only generated IDs, fixed
// categories, configured provider names, counts and timings belong here.
type TurnMetrics struct {
	TraceID          string              `json:"trace_id"`
	Kind             string              `json:"kind"`
	Engine           contract.EngineKind `json:"engine"`
	Model            string              `json:"model"`
	FallbackCount    int                 `json:"fallback_count"`
	VisionCalls      int                 `json:"vision_calls"`
	AppliedActions   int                 `json:"applied_actions"`
	UnchangedBatches int                 `json:"unchanged_batches"`
	RoutineSayCount  int                 `json:"routine_say_count"` // emitted speech outside questions
	ReplyCount       int                 `json:"reply_count"`
	AnnotationCount  int                 `json:"annotation_count"` // individual items
	AskCount         int                 `json:"ask_count"`
	DoneReason       string              `json:"done_reason"`
	CaptureMS        int64               `json:"capture_ms"`
	ModelTTFBMS      int64               `json:"model_ttfb_ms"`
	DecisionReadyMS  int64               `json:"decision_ready_ms"`
	ModelTotalMS     int64               `json:"model_total_ms"`
	ActMS            int64               `json:"act_ms"`
	SettleMS         int64               `json:"settle_ms"` // wall time including settle captures
	TTFA_MS          int64               `json:"ttfa_ms"`
	GoalMS           int64               `json:"goal_ms"`
	FinishedMS       int64               `json:"finished_ms"`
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

func (m *turnRecorder) applied() {
	m.GoalMS = time.Since(m.start).Milliseconds()
	if m.AppliedActions == 0 {
		m.TTFA_MS = m.GoalMS
	}
	m.AppliedActions++
}

func (m *turnRecorder) finish(ctx context.Context, err error) {
	switch {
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
	recentTurns.add(m.TurnMetrics)
	if path := os.Getenv("LIVE_METRICS_LOG"); path != "" {
		select {
		case metricsQueue() <- logEntry{path, m.TurnMetrics}:
		default: // Drop disk output if the writer stalls.
		}
	}
}

var recentTurns turnHistory

type turnHistory struct {
	mu          sync.Mutex
	turns       [64]TurnMetrics
	next, count int
}

func (h *turnHistory) add(m TurnMetrics) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.turns[h.next] = m
	h.next = (h.next + 1) % len(h.turns)
	h.count = min(h.count+1, len(h.turns))
}

func (h *turnHistory) snapshot() []TurnMetrics {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]TurnMetrics, h.count)
	for i := range out {
		out[i] = h.turns[(h.next+len(h.turns)-h.count+i)%len(h.turns)]
	}
	return out
}

type logEntry struct {
	path string
	turn TurnMetrics
}

// Only the single writer touches the filesystem. A missing or unwritable
// log must never surface as a Live error or delay desktop control.
var metricsQueue = sync.OnceValue(func() chan logEntry {
	queue := make(chan logEntry, 64)
	go func() {
		for entry := range queue {
			f, err := os.OpenFile(entry.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			if err == nil {
				_ = json.NewEncoder(f).Encode(entry.turn)
				_ = f.Close()
			}
		}
	}()
	return queue
})
