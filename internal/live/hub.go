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

	mu      sync.Mutex
	history []string
	calls   []time.Time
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
	asr := connectASR(ctx, h.cfg.ASRURL, &s.workers)
	var transcripts <-chan contract.LiveServerEvent
	if asr != nil {
		transcripts = asr.transcripts
	}
	available := asr != nil
	s.emit(s.epoch.Load(), contract.LiveServerEvent{Type: "state", State: contract.LiveIdle, ASRAvailable: &available})
	var recording bool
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
				off := false
				state := contract.LiveServerEvent{Type: "state", ASRAvailable: &off}
				if recording {
					state.State = contract.LiveIdle
				}
				transcripts, asr, recording = nil, nil, false
				s.emit(s.epoch.Load(), state)
				continue
			}
			if !recording {
				continue
			}
			if ev.Final {
				recording = false
				stop = s.begin(ctx, stop, ev.Text, true)
			} else {
				s.emit(s.epoch.Load(), ev)
			}
		case msg := <-in:
			ev := msg.event
			switch {
			case msg.pcm != nil:
				if recording && len(msg.pcm)%2 == 0 {
					asr.send(msg)
				}
			case ev.Type == "set_mode":
				// The browser controls hands-free microphone capture.
				if ev.VoiceOut != nil {
					s.muted.Store(!*ev.VoiceOut)
				}
			case ev.Type == "audio_start" && asr != nil:
				recording = true
				asr.send(input{event: contract.LiveClientEvent{Type: "audio_start", SampleRate: 16000}})
				s.state(s.epoch.Load(), contract.LiveListening)
			case ev.Type == "audio_commit" && recording:
				asr.send(input{event: contract.LiveClientEvent{Type: "audio_commit"}})
			case ev.Type == "interrupt" || ev.Type == "reset" || ev.Type == "utterance":
				recording = false
				if asr != nil {
					asr.send(input{event: contract.LiveClientEvent{Type: "reset"}})
				}
				text := ""
				if ev.Type == "utterance" {
					text = ev.Text
				}
				stop = s.begin(ctx, stop, text, false)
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
			if conn.WriteJSON(ev) != nil {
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
func (s *session) begin(parent context.Context, stop context.CancelFunc, text string, transcript bool) context.CancelFunc {
	epoch := s.epoch.Add(1)
	stop()
	ctx, cancel := context.WithTimeout(parent, 55*time.Second)
	text = strings.TrimSpace(text)
	action, say, hud, local := ParseCommand(text)
	s.emit(epoch, contract.LiveServerEvent{Type: "hud", Kind: "clear"})
	if transcript {
		s.emit(epoch, contract.LiveServerEvent{Type: "transcript", Text: text, Final: true})
	}
	paused := text == "" || local && action.Kind == ""
	switch {
	case paused:
		s.state(epoch, contract.LivePaused)
	case local:
		s.state(epoch, contract.LiveActing)
	default:
		s.state(epoch, contract.LiveThinking)
	}
	s.workers.Go(func() {
		defer cancel()
		s.reset(ctx, epoch)
		if paused || ctx.Err() != nil {
			return
		}
		var err error
		if local {
			err = s.perform(ctx, epoch, action, contract.LiveServerEvent{Kind: hud, Label: say})
			if err == nil {
				s.remember(epoch, text, string(action.Kind), say)
				s.emit(epoch, contract.LiveServerEvent{Type: "say", Text: say})
			}
		} else {
			err = s.vision(ctx, epoch, text)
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

func (s *session) perform(ctx context.Context, epoch int64, action contract.DesktopAction, hud contract.LiveServerEvent) error {
	if ctx.Err() != nil || epoch != s.epoch.Load() {
		return context.Canceled
	}
	hud.Type = "hud"
	s.emit(epoch, hud)
	action.ControlEpoch = epoch
	if ctx.Err() != nil || epoch != s.epoch.Load() {
		return context.Canceled
	}
	result, err := s.desktop.PerformDesktopAction(ctx, action)
	if err != nil {
		return err
	}
	if result.Stale {
		reason := strings.ToLower(result.Reason)
		if !strings.Contains(reason, "control") && (strings.Contains(reason, "screen") ||
			result.ScreenEpoch != 0 && result.ScreenEpoch != action.ScreenEpoch) {
			return errScreenChanged
		}
		return context.Canceled
	}
	if !result.Applied {
		return errors.New("desktop action rejected")
	}
	return nil
}
