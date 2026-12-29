// Package live owns the authenticated browser's short-lived desktop session.
package live

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

type Config struct {
	ProxyURL string
	ASRURL   string
}

type User struct {
	ID, Role     string
	Gateway      contract.GatewayControlClient
	PrepareLease func(context.Context, string) (contract.UserQuota, error)
	Allowed      func(context.Context, contract.EngineKind, string) bool
}

type Hub struct {
	cfg    Config
	active sync.Map // user ID -> occupied until cleanup finishes
}

func NewHub(cfg Config) *Hub { return &Hub{cfg: cfg} }

type session struct {
	cfg      Config
	user     User
	threadID string
	desktop  contract.DesktopClient
	epoch    atomic.Int64
	muted    atomic.Bool
	resetMu  sync.Mutex
	workers  sync.WaitGroup
	out      chan contract.LiveServerEvent
	cancel   context.CancelFunc

	audioStart time.Time // input loop only, carried through the final transcript

	mu             sync.Mutex
	memory         workingMemory
	pending        question
	calls          []time.Time
	canvasRevision int
	hasCanvas      bool
	replyID        string
}

type input struct {
	event contract.LiveClientEvent
	pcm   []byte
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
	s := &session{cfg: h.cfg, user: user, threadID: uuid.NewString(), desktop: desktop, cancel: cancel, out: make(chan contract.LiveServerEvent, 64)}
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
	var asr *asrClient
	var transcripts <-chan contract.LiveServerEvent
	var retryAfter time.Time
	var recording, committed, connected bool
	var utteranceID string
	availability := func(available bool, state contract.LiveState) {
		s.emit(s.epoch.Load(), contract.LiveServerEvent{Type: "state", State: state, ASRAvailable: &available})
	}
	connect := func() {
		asr = connectASR(ctx, h.cfg.ASRURL, &s.workers)
		if asr != nil {
			transcripts = asr.transcripts
		}
	}
	connect()
	if asr == nil {
		availability(false, contract.LiveIdle)
	}
	resetASR := func() {
		recording = false
		if asr != nil && utteranceID != "" {
			asr.send(input{event: contract.LiveClientEvent{Type: "reset", UtteranceID: utteranceID}})
		}
		utteranceID = ""
	}
	stop := func() {}
	for {
		select {
		case <-ctx.Done():
			stop()
			_ = conn.Close()
			s.reset(context.Background(), s.epoch.Add(1))
			s.workers.Wait()
			return
		case ev, ok := <-transcripts:
			if !ok {
				if !connected {
					retryAfter = time.Now().Add(2 * time.Second)
				}
				var state contract.LiveState
				if recording {
					state = contract.LiveIdle
				}
				transcripts, asr, recording, connected, utteranceID = nil, nil, false, false, ""
				availability(false, state)
				continue
			}
			if ev.ASRAvailable != nil {
				connected = true
				availability(true, "")
				continue
			}
			if !recording || ev.UtteranceID != utteranceID {
				continue
			}
			if !ev.Final && !ev.Empty {
				s.emit(s.epoch.Load(), ev)
				continue
			}
			recording = false
			ev.Text = strings.TrimSpace(ev.Text)
			if ev.Empty || ev.Text == "" {
				ev.Final, ev.Empty, ev.Text = true, true, ""
				s.emit(s.epoch.Load(), ev)
				s.state(s.epoch.Load(), contract.LiveIdle)
				continue
			}
			stop = s.begin(ctx, stop, contract.LiveClientEvent{Type: "transcript", Text: ev.Text, UtteranceID: utteranceID})
		case msg := <-in:
			ev := msg.event
			switch {
			case msg.pcm != nil:
				if recording && !committed && len(msg.pcm)%2 == 0 {
					asr.send(msg)
				}
			case ev.Type == "set_mode":
				if ev.VoiceOut != nil {
					s.muted.Store(!*ev.VoiceOut)
				}
			case ev.Type == "audio_start":
				if asr == nil && !time.Now().Before(retryAfter) {
					connect()
				}
				if asr == nil {
					availability(false, "")
					continue
				}
				if recording {
					resetASR()
				}
				utteranceID = ev.UtteranceID
				if utteranceID == "" {
					utteranceID = uuid.NewString()
				}
				rate := ev.SampleRate
				if rate < 8000 || rate > 48000 {
					rate = 16000
				}
				recording, committed = true, false
				stop = s.begin(ctx, stop, ev)
				asr.send(input{event: contract.LiveClientEvent{Type: "start", SampleRate: rate, UtteranceID: utteranceID}})
			case ev.Type == "audio_commit" && recording && !committed && (ev.UtteranceID == "" || ev.UtteranceID == utteranceID):
				committed = true
				asr.send(input{event: contract.LiveClientEvent{Type: "commit", UtteranceID: utteranceID}})
			case ev.Type == "confirm":
				s.mu.Lock()
				q := s.pending
				s.mu.Unlock()
				if ev.Approved == nil || q.id == "" || ev.ActionID != q.id {
					continue
				}
				resetASR()
				ev.Text = ""
				if *ev.Approved {
					ev.Text = q.text
				}
				stop = s.begin(ctx, stop, ev)
			case ev.Type == "interrupt" || ev.Type == "reset" || ev.Type == "utterance":
				resetASR()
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
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if ping != nil && !ping() {
				return
			}
		case ev := <-s.out:
			// Transcripts are queued in input order. A final transcript may
			// advance the epoch before its partial transcript is written.
			if ev.ControlEpoch != s.epoch.Load() && ev.Type != "transcript" && ev.ASRAvailable == nil {
				continue
			}
			if ev.Type == "say" && s.muted.Load() {
				continue
			}
			if ev.Type == "state" {
				if ev.State == "" {
					ev.State = state
				}
				state = ev.State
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
	ev.ControlEpoch = epoch
	select {
	case s.out <- ev:
	default:
		s.cancel() // a stalled browser must not block an interrupt
	}
}

func (s *session) state(epoch int64, state contract.LiveState) {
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

// Only the input loop advances the epoch. No model request, desktop RPC or
// socket write runs on that loop.
func (s *session) begin(parent context.Context, stop context.CancelFunc, ev contract.LiveClientEvent) context.CancelFunc {
	start := time.Now()
	if ev.Type == "audio_start" {
		s.audioStart = start
	} else if ev.Type == "transcript" && !s.audioStart.IsZero() {
		start = s.audioStart
	}
	epoch := s.epoch.Add(1)
	stop()
	ctx, cancel := context.WithTimeout(parent, turnTimeout)
	text := ""
	switch ev.Type {
	case "utterance", "transcript":
		text = strings.TrimSpace(ev.Text)
	case "confirm":
		if *ev.Approved {
			text = "User explicitly approved: " + ev.Text
		}
	}
	action, label, hud, local := ParseCommand(text)
	paused := text == "" || local && action.Kind == ""
	s.mu.Lock()
	s.pending = question{}
	reset := ev.Type == "reset" || ev.Type == "interrupt" && ev.Reason == "reset"
	if reset || text != "" && ev.Type != "confirm" && !paused {
		s.clearPresentation(epoch, false)
	}
	if reset {
		s.memory = workingMemory{}
	}
	// Approval is scoped to this continuation and is never replayed
	// as a standing instruction in steering history.
	s.memory.ApprovedQuestion = ""
	if ev.Type == "confirm" && *ev.Approved {
		s.memory.ApprovedQuestion = ev.Text
	} else if !paused && !local && utf8.RuneCountInString(text) <= 2048 {
		s.memory.steer(text)
	}
	s.mu.Unlock()
	s.emit(epoch, contract.LiveServerEvent{Type: "hud", Kind: "clear"})
	if ev.Type == "transcript" {
		s.emit(epoch, contract.LiveServerEvent{Type: "transcript", UtteranceID: ev.UtteranceID, Text: text, Final: true})
	}
	switch {
	case ev.Type == "audio_start":
		s.state(epoch, contract.LiveListening)
	case paused:
		if local {
			s.notice(epoch, label, 1, 1, true)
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
		metrics := newTurnRecorder(start, local)
		if paused || ctx.Err() != nil {
			metrics.finish(ctx, ctx.Err())
			return
		}
		var err error
		if local {
			_, err = s.perform(ctx, epoch, action, contract.LiveServerEvent{Type: "hud", Kind: hud, Label: label}, metrics)
			if err == nil && ctx.Err() == nil && s.epoch.Load() == epoch {
				s.notice(epoch, label, 1, 1, true)
			}
		} else {
			err = s.vision(ctx, epoch, text, metrics)
		}
		metrics.finish(ctx, err)
		if errors.Is(err, errWaiting) {
			return
		}
		if s.epoch.Load() != epoch || parent.Err() != nil {
			return
		}
		if errors.Is(err, context.Canceled) {
			s.emit(epoch, contract.LiveServerEvent{Type: "hud", Kind: "clear"})
			s.state(epoch, contract.LivePaused)
			return
		}
		if err != nil {
			s.emit(epoch, contract.LiveServerEvent{Type: "hud", Kind: "clear"})
			ev := contract.LiveServerEvent{Type: "error", Code: "live_unavailable", Message: "暂时无法操作桌面，请稍后再试。"}
			if errors.Is(err, errRateLimit) {
				ev.Code, ev.Message = contract.ErrCodeRateLimited, "操作太频繁了，请稍等一分钟再试。"
			}
			s.emit(epoch, ev)
		}
		s.state(epoch, contract.LiveIdle)
	})
	return cancel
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
	metrics.applied()
	s.remember(epoch, action, hud)
	s.emit(epoch, hud)
	return result, nil
}
