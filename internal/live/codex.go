package live

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/engine"
)

type codexInput struct {
	gatedInput
	generation uint64
}

// A wake owns one app-server and one realtime connection. Only its worker
// does RPC or socket I/O. The gate loop can always interrupt a cold start.
type codexWake struct {
	*session
	ctx      context.Context
	cancel   context.CancelFunc
	parked   chan struct{}
	input    chan codexInput
	attached chan *websocket.Conn
	spec     contract.LiveCodexSpec
	expires  time.Time
	stream   contract.LiveCodexStream
	thread   string
	rpcID    int
}

func (s *session) serveCodexRealtime(ctx context.Context, in <-chan input) bool {
	runner, ok := s.desktop.(contract.LiveCodexRunner)
	if !ok || s.cfg.DelegateURL == "" || s.user.Gateway == nil || s.user.CodexModel == "" ||
		s.user.Allowed != nil && !s.user.Allowed(ctx, contract.EngineCodex, s.user.CodexModel) {
		return false
	}
	s.emit(0, contract.LiveServerEvent{Type: "state", State: contract.LiveIdle, ListenState: "off", RealtimeActive: new(true)})
	gated := make(chan gatedInput)
	s.workers.Go(func() { newSpeechGate(s).Run(ctx, in, gated) })
	group, reset := context.WithCancel(ctx)
	defer func() { reset() }()
	var wake *codexWake
	var parked <-chan struct{}
	recording := false
	clear := func() {
		s.ducked.Store(false)
		gen := s.playback.Add(1)
		s.emit(0, contract.LiveServerEvent{Type: "audio_clear", Generation: gen})
		s.emit(0, contract.LiveServerEvent{Type: "state", State: contract.LiveIdle})
	}
	stop := func() {
		reset()
		group, reset = context.WithCancel(ctx)
		wake, parked, recording = nil, nil, false
		s.state(s.epoch.Load(), contract.LiveIdle)
		clear()
	}
	for {
		select {
		case <-ctx.Done():
			return true
		case <-parked:
			wake, parked, recording = nil, nil, false
			s.state(s.epoch.Load(), contract.LiveIdle)
			s.emit(0, contract.LiveServerEvent{Type: "state", State: contract.LiveIdle})
		case ev, ok := <-gated:
			if !ok {
				return true
			}
			switch ev.Kind {
			case gatedCandidate:
				s.ducked.Store(true)
				s.emit(0, contract.LiveServerEvent{Type: "audio_duck"})
				continue
			case gatedReject:
				s.ducked.Store(false)
				s.emit(0, contract.LiveServerEvent{Type: "audio_resume"})
				if recording {
					stop()
				}
				continue
			case gatedControl:
				e := ev.Event
				switch e.Type {
				case "interrupt", "reset", "human_input":
					epoch := s.epoch.Add(1)
					s.workers.Go(func() { s.reset(ctx, epoch) })
					if e.Type == "human_input" || e.Type == "interrupt" && e.Reason == "human_input" {
						continue
					}
					if e.Type == "reset" || e.Reason != "barge_in" || recording {
						stop()
						continue
					}
					clear()
					if wake == nil {
						continue
					}
				case "utterance":
					if strings.TrimSpace(e.Text) == "" {
						continue
					}
					if recording {
						stop()
					}
				default:
					continue
				}
			case gatedAudio, gatedClose:
				if !recording {
					continue
				}
				if ev.Kind == gatedClose {
					recording = false
				}
			}
			if ev.Kind == gatedOpen || ev.Event.Type == "utterance" {
				clear()
				recording = ev.Kind == gatedOpen
				select {
				case <-parked:
					wake = nil
				default:
				}
				if wake == nil {
					child, cancel := context.WithTimeout(group, time.Hour)
					c := &codexWake{
						session: s, ctx: child, cancel: cancel, parked: make(chan struct{}),
						input: make(chan codexInput, 256), attached: make(chan *websocket.Conn),
					}
					wake, parked = c, c.parked
					s.workers.Go(func() { c.run(runner) })
				}
			}
			select {
			case wake.input <- codexInput{ev, s.playback.Load()}:
			default:
				stop() // Never commit a partial segment after queue overflow.
			}
		}
	}
}

func (c *codexWake) run(runner contract.LiveCodexRunner) {
	root := uuid.NewString()
	if killer, ok := runner.(interface {
		KillTree(context.Context, string) error
	}); ok {
		defer func() {
			if c.stream == nil {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = killer.KillTree(ctx, root)
		}()
	}
	defer c.revoke(root)
	park := sync.OnceFunc(func() { close(c.parked) })
	defer park()
	defer c.cancel()
	watchdog := time.AfterFunc(20*time.Second, c.cancel)
	defer watchdog.Stop()
	var quota contract.UserQuota
	var err error
	if c.user.Allowed != nil && !c.user.Allowed(c.ctx, contract.EngineCodex, c.user.CodexModel) {
		return
	}
	if c.user.PrepareLease != nil {
		quota, err = c.user.PrepareLease(c.ctx, c.user.ID)
		if err != nil {
			return
		}
	}
	req := contract.LeaseRequest{UserID: c.user.ID, UserRole: c.user.Role, SandboxID: "yumibot-" + c.user.ID,
		ThreadID: c.threadID, RootTurnID: root, TurnID: root, PolicyRevision: quota.Revision, Engine: contract.EngineCodex, Model: c.user.CodexModel,
		Scopes: []contract.LeaseScope{contract.ScopeGatewayProxy}, TTLSeconds: 3600}
	proxy, err := c.user.Gateway.IssueLease(c.ctx, req)
	if err != nil || proxy.Token == "" {
		return
	}
	c.spec, err = engine.BuildLiveCodexSpec(contract.RunBuildInput{
		Turn: contract.Turn{ID: root, RootTurnID: root, Model: req.Model}, Lease: proxy,
		GatewayURL: cmp.Or(c.cfg.GatewayURL, c.cfg.ProxyURL), DelegateURL: c.cfg.DelegateURL}, uuid.NewString(), uuid.NewString())
	if err != nil {
		return
	}
	c.expires = time.Now().Add(20 * time.Second)
	key := sha256.Sum256([]byte(c.spec.MCPToken))
	c.hub.tickets.Store(c.spec.WSTicket, c)
	defer c.hub.tickets.Delete(c.spec.WSTicket)
	c.hub.capabilities.Store(key, c)
	defer c.hub.capabilities.Delete(key)
	c.stream, err = runner.OpenLiveCodex(c.ctx, c.spec)
	if err != nil {
		return
	}
	closeStream := sync.OnceFunc(func() { _ = c.stream.Close() })
	context.AfterFunc(c.ctx, closeStream)
	defer func() { c.cancel(); closeStream() }()
	events := c.receiveRPC()
	ws := c.startThread(events)
	if ws == nil {
		return
	}
	defer ws.Close()
	c.connectRealtime(req, ws, events, watchdog, park)
}

func (c *codexWake) receiveRPC() <-chan codexRPC {
	events := make(chan codexRPC)
	c.workers.Go(func() {
		defer close(events)
		for {
			data, err := c.stream.Recv()
			var rpc codexRPC
			if err != nil || json.Unmarshal(data, &rpc) != nil {
				return
			}
			select {
			case events <- rpc:
			case <-c.ctx.Done():
				return
			}
		}
	})
	return events
}

func (c *codexWake) startThread(events <-chan codexRPC) *websocket.Conn {
	if !c.request("initialize", object{"clientInfo": object{"name": "yumibot", "version": "1.0.0"}, "capabilities": object{"experimentalApi": true}}) {
		return nil
	}
	var ws *websocket.Conn
	for ws == nil {
		select {
		case <-c.ctx.Done():
			return nil
		case rpc, ok := <-events:
			if !ok || rpc.Error != nil {
				return nil
			}
			switch rpc.ID {
			case 1:
				if !c.send(object{"method": "initialized", "params": object{}}) || !c.request("thread/start", object{"ephemeral": true, "model": c.spec.Model, "approvalPolicy": "never", "sandbox": "read-only"}) {
					return nil
				}
			case 2:
				c.thread = rpc.Result.Thread.ID
				if c.thread == "" || !c.request("thread/realtime/start", object{"threadId": c.thread, "version": "v2", "transport": object{"type": "websocket"}, "outputModality": "audio", "includeStartupContext": false}) {
					return nil
				}
			}
		case ws = <-c.attached:
		}
	}
	return ws
}

// Only sandboxd gets the child bearer. RevokeTree(root) also covers a
// canceled or failed child issuance.
func (c *codexWake) connectRealtime(req contract.LeaseRequest, ws *websocket.Conn, events <-chan codexRPC, watchdog *time.Timer, park func()) {
	req.ParentTurnID, req.TurnID = req.RootTurnID, uuid.NewString()
	req.Engine, req.Model, req.Scopes = "", "", []contract.LeaseScope{contract.ScopeGatewayRealtime}
	child, err := c.user.Gateway.IssueLease(c.ctx, req)
	if err != nil || child.Token == "" {
		return
	}
	endpoint, ok := realtimeEndpoint(c.cfg.ProxyURL, "/realtime/openai")
	if !ok {
		return
	}
	d := websocket.Dialer{HandshakeTimeout: 8 * time.Second}
	up, _, err := d.DialContext(c.ctx, endpoint, http.Header{"Authorization": {"Bearer " + child.Token}})
	if err != nil {
		return
	}
	defer up.Close()
	relay := codexRelay{codexWake: c, ws: ws, up: up}
	if !relay.run(events, watchdog) {
		if c.ctx.Err() == nil {
			c.emit(0, contract.LiveServerEvent{Type: "notice", Text: "实时语音连接已断开，下次输入时重连。"})
		}
		return
	}
	park()
	up.Close()
	if relay.backing {
		c.revoke(req.TurnID)
		c.finishBacking(events)
	}
}

func (c *codexWake) finishBacking(events <-chan codexRPC) {
	// Let Codex finish the unified thread without holding a paid voice
	// session open. Reset and disconnect also cancel these retired wakes.
	timer := time.NewTimer(2 * time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-timer.C:
			return
		case rpc, ok := <-events:
			if !ok || rpc.Method == "turn/completed" {
				return
			}
		}
	}
}

func (c *codexWake) revoke(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = c.user.Gateway.RevokeTree(ctx, id)
}

type codexRPC struct {
	ID     int
	Error  json.RawMessage
	Method string
	Result struct{ Thread struct{ ID string } }
	Params struct {
		ThreadID, Role, Text, Delta string
		Audio                       struct {
			Data       string
			SampleRate int
		}
	}
}

func (c *codexWake) send(msg object) bool {
	raw, err := json.Marshal(msg)
	return err == nil && c.stream.Send(raw) == nil
}

func (c *codexWake) request(method string, params object) bool {
	c.rpcID++
	return c.send(object{"id": c.rpcID, "method": method, "params": params})
}
