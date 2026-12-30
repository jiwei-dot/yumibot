// Package live owns the authenticated browser's short-lived desktop session.
package live

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/store"
)

type VoiceprintStore interface {
	GetVoiceprint(context.Context, string) (store.Voiceprint, bool, error)
	SaveVoiceprint(context.Context, string, []float32, bool) error
	SetVoiceprintEnabled(context.Context, string, bool) error
	DeleteVoiceprint(context.Context, string) error
}

type Config struct {
	Voiceprints VoiceprintStore
	ProxyURL    string // sandboxd to gatewayd
	GatewayURL  string // sandbox to gatewayd
	DelegateURL string
	ASRURL      string
}

type User struct {
	ID, Role        string
	RealtimeEnabled bool
	CodexModel      string
	BackgroundJobs  BackgroundJobs
	Gateway         contract.GatewayControlClient
	PrepareLease    func(context.Context, string) (contract.UserQuota, error)
	Allowed         func(context.Context, contract.EngineKind, string) bool
}

type Hub struct {
	cfg          Config
	tickets      sync.Map // ticket -> *codexWake
	capabilities sync.Map // digest of desktop bearer -> *codexWake
	active       sync.Map // user ID -> occupied until cleanup finishes
}

func NewHub(cfg Config) *Hub { return &Hub{cfg: cfg} }

type session struct {
	hub      *Hub
	cfg      Config
	user     User
	threadID string
	desktop  contract.DesktopClient
	epoch    atomic.Int64
	playback atomic.Uint64
	ducked   atomic.Bool
	source   atomic.Pointer[screenshotSize]
	finished chan desktopCompletion
	muted    atomic.Bool
	resetMu  sync.Mutex
	workers  sync.WaitGroup
	out      chan contract.LiveServerEvent
	cancel   context.CancelFunc

	audioStart  time.Time // input loop only, for empty recording diagnostics
	audioFrames int
	checked     <-chan speechDecision
	cancelCheck context.CancelFunc
	warm        <-chan contract.DesktopFrame
	warmExpiry  <-chan time.Time
	warmStart   time.Time
	warmEpoch   int64

	mu             sync.Mutex
	snapshots      *desktopSnapshot
	memory         workingMemory
	pending        question
	calls          []time.Time
	canvasRevision int
	hasCanvas      bool
	replyID        string
	active         *execution
}

type input struct {
	speaker *speakerCommand // loopback only, never decoded from browser input
	event   contract.LiveClientEvent
	pcm     []byte
}

// Serve owns the socket until all readers, actions and lease cleanups finish.
// The caller keeps the sandbox activity reference for this entire interval.
func (h *Hub) Serve(parent context.Context, conn *websocket.Conn, desktop contract.DesktopClient, user User, ping func() bool) {
	defer conn.Close()
	if _, busy := h.active.LoadOrStore(user.ID, true); busy {
		_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
		_ = conn.WriteJSON(contract.LiveServerEvent{Type: "error", Code: "live_busy", Message: "另一个窗口正在控制桌面，请先关闭该窗口。"})
		return
	}
	defer h.active.Delete(user.ID)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	s := &session{hub: h, cfg: h.cfg, user: user, threadID: uuid.NewString(), desktop: desktop, cancel: cancel, out: make(chan contract.LiveServerEvent, 64)}
	// Microseconds fit exactly in a JS number and keep a reconnect ahead of
	// earlier epochs on a still-running desktop.
	s.epoch.Store(time.Now().UnixMicro())
	s.muted.Store(true)
	in := make(chan input)
	conn.SetReadLimit(64 << 10)
	s.workers.Go(func() {
		defer cancel()
		for {
			kind, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var msg input
			if kind == websocket.BinaryMessage {
				msg.pcm = data
			} else if json.Unmarshal(data, &msg.event) != nil {
				continue
			}
			select {
			case in <- msg:
			case <-ctx.Done():
				return
			}
		}
	})
	s.workers.Go(func() { s.write(ctx, conn, ping) })
	defer func() {
		cancel()
		_ = conn.Close()
		s.reset(context.Background(), s.epoch.Add(1))
		s.workers.Wait()
	}()
	if user.RealtimeEnabled && (s.serveCodexRealtime(ctx, in) || s.serveRealtime(ctx, in)) {
		return
	}
	mic := listener{session: s}
	mic.connect(ctx)
	stop := func() {}
	for {
		select {
		case <-ctx.Done():
			stop()
			return
		case <-mic.retry:
			mic.connect(ctx)
		case <-s.warmExpiry:
			s.warm, s.warmExpiry = nil, nil
		case decision := <-s.checked:
			s.cancelSpeechCheck()
			if decision.turn != nil {
				stop = s.beginTurn(ctx, stop, decision.event, &decision, nil)
			} else {
				// End the partial transcript without changing the current goal.
				s.emit(s.epoch.Load(), contract.LiveServerEvent{Type: "transcript", UtteranceID: decision.event.UtteranceID, Final: true, Empty: true})
			}
		case <-mic.capabilityWait:
			// Older ASR servers do not announce speaker support.
			mic.capabilityWait = nil
			mic.voiceprintState()
		case <-mic.finalWait:
			s.warm = nil
			log.Print("live asr reset reason=final_timeout")
			mic.empty()
			mic.reset()
			mic.state("off", nil)
		case result, ok := <-mic.results:
			if !ok {
				s.warm = nil
				mic.disconnected()
				continue
			}
			if result.Type == "capabilities" || result.Type == "speaker_enrolled" {
				mic.speakerResult(ctx, result)
				continue
			}
			ev := result.LiveServerEvent
			if ev.ASRAvailable != nil {
				mic.backoff, mic.modeProbe = 0, false
				if mic.cfg.Voiceprints != nil {
					mic.capabilityWait = time.After(time.Second)
				}
				state := "off"
				if mic.recording {
					state = "listening"
					if mic.finalWait != nil {
						state = "decoding"
					}
				}
				mic.state(state, ev.ASRAvailable)
				continue
			}
			if !mic.recording || ev.UtteranceID != mic.stream.UtteranceID {
				continue
			}
			if mic.enrolling || mic.loadFailed || mic.voiceprint.Enabled && !mic.speakerAvailable {
				continue
			}
			if !ev.Final && !ev.Empty {
				if strings.TrimSpace(ev.Text) != "" {
					s.preCapture(ctx)
				}
				if mic.finalWait == nil {
					mic.state("speech", nil)
				}
				s.emit(s.epoch.Load(), ev)
				continue
			}
			mic.finalWait = nil
			ev.Text = strings.TrimSpace(ev.Text)
			if ev.Empty || ev.Text == "" {
				s.warm = nil
				mic.empty()
			} else {
				stop = s.begin(ctx, stop, contract.LiveClientEvent{Type: "transcript", Text: ev.Text, UtteranceID: ev.UtteranceID})
			}
			if mic.stream.Mode == "continuous" {
				s.audioStart, s.audioFrames = time.Now(), 0
				mic.state("listening", nil)
			} else {
				mic.recording = false
				mic.state("off", nil)
			}
		case msg := <-in:
			ev := msg.event
			switch {
			case msg.pcm != nil:
				if mic.recording && mic.client != nil && !mic.loadFailed && mic.finalWait == nil && len(msg.pcm)%2 == 0 {
					s.audioFrames++
					mic.client.send(msg)
				}
			case ev.Type == "voiceprint_enroll" || ev.Type == "voiceprint_toggle" || ev.Type == "voiceprint_clear":
				mic.voiceprintControl(ctx, ev)
			case ev.Type == "set_mode":
				if ev.VoiceOut != nil {
					s.muted.Store(!*ev.VoiceOut)
				}
				// Allow one immediate probe per outage. Repeated mode
				// announcements cannot defeat the retry backoff.
				if ev.HandsFree != nil && *ev.HandsFree && mic.client == nil && mic.retry != nil && !mic.modeProbe {
					mic.modeProbe = true
					mic.connect(ctx)
				}
			case ev.Type == "audio_start":
				s.warm = nil
				mic.start(ctx, ev)
			case ev.Type == "audio_commit" || ev.Type == "audio_stop":
				if ev.UtteranceID != "" && ev.UtteranceID != mic.stream.UtteranceID {
					continue
				}
				if ev.Type == "audio_commit" {
					mic.commit()
				} else {
					s.warm = nil
					mic.reset()
					mic.state("off", nil)
				}
			case ev.Type == "confirm" || ev.Type == "interrupt" || ev.Type == "reset" || ev.Type == "utterance":
				if mic.stream.Mode == "single" && (ev.Type == "interrupt" || ev.Type == "reset") {
					mic.reset()
					mic.state("off", nil)
				}
				stop = s.begin(ctx, stop, ev)
			}
		}
	}
}

func (s *session) write(ctx context.Context, conn *websocket.Conn, ping func() bool) {
	defer s.cancel()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	state := contract.LiveIdle
	listenState := "off"
	speaking := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if ping != nil && !ping() {
				return
			}
		case ev := <-s.out:
			// Voice and durable jobs outlive a desktop epoch. Rebase them
			// here, after queueing, and suppress already queued stale audio.
			independent := ev.ControlEpoch == 0
			if independent {
				ev.ControlEpoch = s.epoch.Load()
			}
			if (ev.Type == "audio" || ev.Generation != 0) && ev.Generation < s.playback.Load() {
				continue
			}
			// Transcripts are queued in input order. A final transcript may
			// advance the epoch before its partial transcript is written.
			if !independent && ev.ControlEpoch != s.epoch.Load() && ev.Type != "transcript" && ev.Type != "voiceprint" && ev.ListenState == "" {
				continue
			}
			if s.playback.Load() != 0 && !independent {
				// L2 presentation fields are also model-generated.
				ev.Text = publicText(ev.Text, 2048)
				ev.Title = publicText(ev.Title, 40)
				ev.Label = publicText(ev.Label, 40)
				for i := range ev.Items {
					ev.Items[i].Text = publicText(ev.Items[i].Text, 80)
				}
			}
			if ev.Type == "voiceprint" {
				ev.ControlEpoch = s.epoch.Load()
			}
			if ev.Type == "say" && s.muted.Load() {
				continue
			}
			if ev.Type == "state" {
				// Serialize the independent execution and microphone state changes
				// in wire order. A late ASR update cannot rewind desktop state.
				if ev.ListenState != "" {
					listenState = ev.ListenState
					ev.ControlEpoch = s.epoch.Load()
				}
				if independent && ev.State != "" {
					speaking = ev.State == contract.LiveSpeaking
					if !speaking && state == contract.LivePaused {
						state = contract.LiveIdle
					}
				} else if ev.State != "" {
					state = ev.State
				}
				ev.State, ev.ListenState = state, listenState
				if speaking {
					ev.State = contract.LiveSpeaking
				}
			}
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			// Keep false explicit on the wire for non-terminal notices and
			// coordinate-free HUD events despite the shared omitempty tags.
			var payload any = ev
			switch ev.Type {
			case "notice":
				payload = struct {
					contract.LiveServerEvent
					Done bool `json:"done"`
				}{ev, ev.Done}
			case "hud":
				payload = struct {
					contract.LiveServerEvent
					HasCoords bool `json:"has_coords"`
				}{ev, ev.HasCoords}
			}
			if conn.WriteJSON(payload) != nil {
				return
			}
		}
	}
}

func (s *session) emit(epoch int64, ev contract.LiveServerEvent) {
	// vision emits questions and replies while holding mu. Keep the
	// legacy untyped question compatible with explicit confirmations.
	if ev.Type == "ask" {
		s.acceptPresentation(epoch)
		if ev.AskKind == "" {
			ev.AskKind = s.pending.kind
			if ev.AskKind == "" {
				ev.AskKind = "confirm"
			}
		}
		if s.active != nil {
			s.active.askKind = ev.AskKind
		}
	}
	if ev.Type == "reply" && ev.Status == "blocked" && s.active != nil {
		s.active.blocked = true
	}
	ev.ControlEpoch = epoch
	select {
	case s.out <- ev:
	default:
		s.cancel() // a stalled browser must not block an interrupt
	}
}

// Caller holds mu. An ignored utterance never reaches a decision that
// replaces the old task's presentation.
func (s *session) acceptPresentation(epoch int64) {
	if s.active != nil && s.active.replace && s.epoch.Load() == epoch {
		s.active.replace = false
		s.clearPresentation(epoch, false)
		s.emit(epoch, contract.LiveServerEvent{Type: "hud", Kind: "clear"})
	}
}

func (s *session) state(epoch int64, state contract.LiveState) {
	if state == contract.LiveActing {
		s.mu.Lock()
		s.acceptPresentation(epoch)
		s.mu.Unlock()
	}
	s.emit(epoch, contract.LiveServerEvent{Type: "state", State: state})
}

func (s *session) reset(ctx context.Context, epoch int64) {
	s.resetMu.Lock()
	defer s.resetMu.Unlock()
	if ctx.Err() != nil || s.epoch.Load() != epoch {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	_ = s.desktop.ResetDesktopControl(ctx, epoch)
}

func (q question) valid() bool {
	return q.id != "" && (q.expiresAt.IsZero() || time.Now().Before(q.expiresAt))
}

// The worker owns the snapshot. Feedback from presentation events and
// cancellation is recorded under session.mu until this turn is detached.
type execution struct {
	epoch                 int64
	before                workingMemory
	pending               question
	replace, blocked      bool
	askKind, cancelSource string
}

const warmTTL = 750 * time.Millisecond

// Only the input loop owns the cache. Dropping its channel also invalidates
// a capture still in flight. Never wait for a speculative RPC on final.
func (s *session) preCapture(parent context.Context) {
	if time.Since(s.warmStart) < 500*time.Millisecond || s.checked != nil {
		return
	}
	s.mu.Lock()
	idle := s.active == nil && !s.pending.valid()
	s.mu.Unlock()
	if !idle {
		return
	}
	result := make(chan contract.DesktopFrame, 1)
	s.warm, s.warmEpoch, s.warmStart = result, s.epoch.Load(), time.Now()
	s.warmExpiry = time.After(warmTTL)
	ctx, cancel := context.WithTimeout(parent, warmTTL)
	s.workers.Go(func() {
		defer cancel()
		if frame, err := s.desktop.CaptureDesktop(ctx, captureWidth()); err == nil && len(frame.ImageJPEG) != 0 {
			result <- frame
		}
	})
}

type speechDecision struct {
	event  contract.LiveClientEvent
	frames int
	turn   *visionTurn // nil for ignored or failed checks
	frame  contract.DesktopFrame
	plan   step
}

// Only the input loop can accept or supersede a speech check.
func (s *session) cancelSpeechCheck() {
	if s.cancelCheck != nil {
		s.cancelCheck()
		s.cancelCheck, s.checked = nil, nil
	}
}

// The old turn retains control until the model accepts the utterance.
// An unbuffered handoff transfers lease ownership only to a live consumer.
func (s *session) checkSpeech(parent context.Context, ev contract.LiveClientEvent, start time.Time, u UtteranceMetrics) {
	handoff, cancel := context.WithCancel(parent)
	result := make(chan speechDecision)
	s.cancelCheck, s.checked = cancel, result
	metrics := newTurnRecorder(start, false)
	turn := s.newVisionTurn(s.epoch.Load(), metrics)
	turn.checking = true
	s.workers.Go(func() {
		defer cancel()
		ctx, stop := context.WithDeadline(handoff, start.Add(turnTimeout))
		defer stop()
		d := speechDecision{event: ev, frames: u.AudioFrames, turn: turn}
		err := turn.prepare(ctx, ev.Text)
		if err == nil {
			d.frame, err = turn.capture(ctx)
		}
		if err == nil {
			d.plan, err = turn.next(ctx, turn.prompt(ev.Text), d.frame)
			if err == nil && d.plan.Actions[0].Action == "ignore" {
				err = errIgnored
			}
		}
		if err == nil {
			select {
			case result <- d:
				return
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
		turn.revoke()
		metrics.finish(ctx, err)
		u.TraceID = metrics.TraceID
		u.finish(metrics, &execution{}, parent.Err(), ctx.Err())
		select {
		case result <- speechDecision{event: ev}:
		case <-handoff.Done():
		}
	})
}

// Only the input loop advances the epoch. No model request, desktop RPC or
// socket write runs on that loop.
func (s *session) begin(parent context.Context, stop context.CancelFunc, ev contract.LiveClientEvent) context.CancelFunc {
	return s.beginTurn(parent, stop, ev, nil, nil)
}

func (s *session) beginTurn(parent context.Context, stop context.CancelFunc, ev contract.LiveClientEvent, checked *speechDecision, launch []contract.DesktopAction) context.CancelFunc {
	start := time.Now()
	u := UtteranceMetrics{Source: "text"}
	text := strings.TrimSpace(ev.Text)
	transcript := text
	switch ev.Type {
	case "transcript":
		u.Source, u.AudioFrames = "asr", s.audioFrames
		if checked != nil {
			start, u.AudioFrames = checked.turn.metrics.start, checked.frames
		}
	case "confirm":
		u.Source, text = "confirm", ""
	case "reset", "interrupt":
		text = ""
	case "utterance", "desktop_act", "open_app":
	default:
		return stop
	}
	u.Chars = utf8.RuneCountInString(text)
	if (ev.Type == "utterance" || ev.Type == "transcript") && text == "" {
		u.record(start, "empty")
		return stop
	}

	s.mu.Lock()
	q := s.pending
	valid := q.valid()
	confirm := valid && (q.kind == "" || q.kind == "confirm")
	if ev.Type == "confirm" {
		if !confirm || ev.Approved == nil || q.id != ev.ActionID {
			s.mu.Unlock()
			return stop
		}
	} else if text != "" && confirm && checked == nil && ev.Type != "desktop_act" && ev.Type != "open_app" {
		if approved, ok := ParseConfirmation(text); ok {
			ev.Type, ev.Approved = "confirm", &approved
		}
	}
	s.cancelSpeechCheck()
	if ev.Type == "confirm" {
		s.pending = question{}
		if !*ev.Approved {
			epoch := s.epoch.Load()
			s.memory.ApprovedQuestion = ""
			s.mu.Unlock()
			if u.Source == "asr" {
				s.emit(epoch, contract.LiveServerEvent{Type: "transcript", UtteranceID: ev.UtteranceID, Text: text, Final: true})
			}
			u.CancelSource = u.Source
			u.record(start, "canceled")
			s.notice(epoch, "已取消", 0, 0, false)
			s.state(epoch, contract.LiveIdle)
			return stop
		}
		ev.Text = q.text
		text = "User explicitly approved: " + ev.Text
		q = question{} // Consumed approvals must never be replayed on ignore.
	}

	var action contract.DesktopAction
	var label, hud string
	var local bool
	if len(launch) > 0 {
		action, label, hud, local = launch[0], text, "cursor", true
	} else if checked == nil && ev.Type != "confirm" && ev.Type != "desktop_act" && !(valid && q.kind == "clarify") {
		action, label, hud, local = ParseCommand(text)
	}
	paused := text == "" || local && action.Kind == ""
	// Explicit confirmations were consumed above. An unrelated utterance
	// must not dismiss an ask that the active worker has just delivered.
	if ev.Type == "transcript" && !local && checked == nil && s.active != nil {
		s.checkSpeech(parent, ev, start, u)
		s.mu.Unlock()
		return stop
	}
	if s.active != nil {
		s.active.cancelSource = u.Source
		if ev.Type == "interrupt" || ev.Type == "reset" {
			s.active.cancelSource = ev.Type
		}
	}
	var frame contract.DesktopFrame
	if ev.Type == "transcript" && checked == nil && !local && s.warmEpoch == s.epoch.Load() && time.Since(s.warmStart) < warmTTL {
		select {
		case frame = <-s.warm:
		default:
		}
	}
	s.warm, s.warmExpiry = nil, nil
	epoch := s.epoch.Add(1)
	stop()
	ctx, cancel := context.WithDeadline(parent, start.Add(turnTimeout))
	s.pending = question{}
	turn := &execution{epoch: epoch, replace: !paused && ev.Type != "confirm"}
	s.active = turn
	if text == "" {
		s.active = nil
	}
	if !local && !paused {
		turn.before, turn.pending = s.memory, q
		turn.before.SteeringHistory = slices.Clone(s.memory.SteeringHistory)
		turn.before.Steps = slices.Clone(s.memory.Steps)
	}
	if ev.Type == "reset" || ev.Type == "interrupt" && ev.Reason == "reset" {
		s.memory = workingMemory{}
		s.clearPresentation(epoch, false)
	}
	// Approval is scoped to this continuation, never inserted in history.
	s.memory.ApprovedQuestion = ""
	if ev.Type == "confirm" {
		s.memory.ApprovedQuestion = ev.Text
	} else if !paused && !local && u.Chars <= 2048 {
		s.memory.steer(text)
	}
	s.mu.Unlock()
	if u.Source == "asr" {
		s.emit(epoch, contract.LiveServerEvent{Type: "transcript", UtteranceID: ev.UtteranceID, Text: transcript, Final: true})
	}
	switch {
	case paused:
		s.emit(epoch, contract.LiveServerEvent{Type: "hud", Kind: "clear"})
		if local {
			s.notice(epoch, label, 1, 1, false)
		}
		s.state(epoch, contract.LivePaused)
	case local:
		s.state(epoch, contract.LiveActing)
	default:
		s.state(epoch, contract.LiveThinking)
	}
	s.workers.Go(func() {
		defer cancel()
		s.reset(ctx, epoch)
		if text == "" {
			return
		}
		var metrics *turnRecorder
		var vision *visionTurn
		var plan step
		if checked != nil {
			vision, frame, plan = checked.turn, checked.frame, checked.plan
			vision.controlEpoch, vision.checking = epoch, false
			metrics = vision.metrics
		} else {
			metrics = newTurnRecorder(start, local)
			if !local {
				vision = s.newVisionTurn(epoch, metrics)
			}
		}
		u.TraceID, u.SwitchedEpoch = metrics.TraceID, true
		err := ctx.Err()
		if vision != nil {
			err = vision.run(ctx, text, frame, plan)
		} else if !paused && err == nil {
			if len(launch) == 0 {
				launch = []contract.DesktopAction{action}
			}
			var screen int64
			for _, a := range launch {
				a.ScreenEpoch = screen
				var result contract.DesktopActionResult
				result, err = s.perform(ctx, epoch, a, contract.LiveServerEvent{Type: "hud", Kind: hud, Label: label}, metrics)
				if err != nil {
					break
				}
				screen = result.ScreenEpoch
			}
			if err == nil && ctx.Err() == nil && s.epoch.Load() == epoch {
				s.notice(epoch, label, 1, 1, true)
			}
		}
		s.endTurn(parent, ctx, turn, metrics, u, err, paused)
		if s.finished != nil && !paused && epoch == s.epoch.Load() {
			select {
			case s.finished <- desktopCompletion{epoch, metrics.DoneReason}:
			case <-parent.Done():
			}
		}
	})
	return cancel
}

func (s *session) endTurn(parent, ctx context.Context, turn *execution, metrics *turnRecorder, u UtteranceMetrics, err error, paused bool) {
	// The legacy vision loop reports ignore through DoneReason.
	if err == nil && metrics.DoneReason == "ignored" {
		err = errIgnored
	}
	metrics.finish(ctx, err)
	epoch := turn.epoch
	state := contract.LiveIdle
	s.mu.Lock()
	current := s.epoch.Load() == epoch && parent.Err() == nil
	if current {
		if errors.Is(err, errIgnored) {
			s.memory, s.pending = turn.before, turn.pending
			if s.pending.valid() {
				state = contract.LiveWaiting
				// Replaying the question must not accept the ignored turn
				// and clear the presentation it was meant to preserve.
				turn.replace = false
				q := s.pending
				s.state(epoch, state)
				s.emit(epoch, contract.LiveServerEvent{Type: "ask", ActionID: q.id, AskKind: q.kind, Text: q.text})
			}
		} else if err == nil {
			s.acceptPresentation(epoch)
		}
	}
	if s.active == turn {
		s.active = nil
	}
	s.mu.Unlock()

	u.finish(metrics, turn, parent.Err(), ctx.Err())
	if !current || state == contract.LiveWaiting || errors.Is(err, errWaiting) || paused {
		return
	}
	switch {
	case errors.Is(err, context.Canceled):
		s.emit(epoch, contract.LiveServerEvent{Type: "hud", Kind: "clear"})
		state = contract.LivePaused
	case err != nil && !errors.Is(err, errIgnored):
		s.emit(epoch, contract.LiveServerEvent{Type: "hud", Kind: "clear"})
		ev := contract.LiveServerEvent{Type: "error", Code: "live_unavailable", Message: "暂时无法操作桌面，请稍后再试。"}
		if errors.Is(err, errRateLimit) {
			ev.Code, ev.Message = contract.ErrCodeRateLimited, "操作太频繁了，请稍等一分钟再试。"
		}
		s.emit(epoch, ev)
	}
	s.state(epoch, state)
}

var errScreenChanged = errors.New("desktop screen changed")

func (s *session) perform(ctx context.Context, epoch int64, action contract.DesktopAction, hud contract.LiveServerEvent, metrics *turnRecorder) (contract.DesktopActionResult, error) {
	if ctx.Err() != nil || epoch != s.epoch.Load() {
		return contract.DesktopActionResult{}, context.Canceled
	}
	action.ControlEpoch = epoch
	start := time.Now()
	result, err := s.desktop.PerformDesktopAction(ctx, action)
	metrics.ActMS += time.Since(start).Milliseconds()
	if err != nil {
		return result, err
	}
	if result.Stale {
		reason := strings.ToLower(result.Reason)
		if !strings.Contains(reason, "control") && (strings.Contains(reason, "screen") ||
			result.ScreenEpoch != 0 && result.ScreenEpoch != action.ScreenEpoch) {
			return result, errScreenChanged
		}
		return result, context.Canceled
	}
	if !result.Applied {
		return result, errors.New("desktop action rejected")
	}
	if result.Width > 0 && result.Height > 0 {
		s.source.Store(&screenshotSize{result.Width, result.Height})
	}
	metrics.applied()
	s.remember(epoch, action, hud)
	s.emit(epoch, hud)
	return result, nil
}

func liveBearer(r *http.Request, token string) bool {
	return token != "" && len(r.Header.Values("Authorization")) == 1 &&
		subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) == 1
}

// HandleCodexRealtime transfers the upgraded socket to the wake's sole
// relay writer. A bad bearer cannot burn someone else's ticket.
func (h *Hub) HandleCodexRealtime(w http.ResponseWriter, r *http.Request) {
	ticket := r.PathValue("ticket")
	v, _ := h.tickets.Load(ticket)
	c, ok := v.(*codexWake)
	if !ok || c.ctx.Err() != nil || !time.Now().Before(c.expires) || !liveBearer(r, c.spec.ProxyLease) ||
		!websocket.IsWebSocketUpgrade(r) || !h.tickets.CompareAndDelete(ticket, c) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	up := websocket.Upgrader{}
	conn, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	select {
	case c.attached <- conn:
	case <-c.ctx.Done():
		conn.Close()
	}
}

func (h *Hub) HandleDesktopMCP(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	v, _ := h.capabilities.Load(sha256.Sum256([]byte(token)))
	c, ok := v.(*codexWake)
	if !ok || c.ctx.Err() != nil || !liveBearer(r, c.spec.MCPToken) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	c.serveDesktopMCP(w, r.WithContext(ctx))
}
