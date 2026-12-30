package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/pricing"
	"github.com/jiwei-dot/yumibot/internal/gateway/store"
)

type realtimePolicy interface {
	ValidateWSS(string) error
	DialWSS(context.Context, string, http.Header) (*websocket.Conn, error)
}

var realtimeID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

func publicRealtime(v contract.RealtimeSettings) contract.RealtimePublicSettings {
	out := contract.RealtimePublicSettings{RealtimeConfig: v.RealtimeConfig, APIKeyConfigured: v.APIKey != ""}
	if len(v.APIKey) >= 8 {
		out.APIKeyHint = "••••" + v.APIKey[len(v.APIKey)-4:]
	}
	return out
}

func (s *Server) realtimeSettings(w http.ResponseWriter, r *http.Request) {
	in := &contract.RealtimeUpdateRequest{RealtimeConfig: contract.DefaultRealtimeConfig()}
	if r.Method == http.MethodPut {
		if !decode(w, r, &in) {
			return
		}
		if in == nil {
			reply(w, nil, store.ErrInvalid)
			return
		}
		// Keep read/modify/write atomic with key rotations and host updates.
		s.networkMu.Lock()
		defer s.networkMu.Unlock()
	}
	v, err := s.db.Realtime()
	if err == nil && r.Method == http.MethodPut {
		v.RealtimeConfig = in.RealtimeConfig
		if in.APIKey != nil {
			v.APIKey = strings.TrimSpace(*in.APIKey)
			if v.APIKey == "" && *in.APIKey != "" {
				reply(w, nil, store.ErrInvalid)
				return
			}
		}
		v.Model = strings.TrimSpace(v.Model)
		v.Voice = strings.TrimSpace(v.Voice)
		v.EndpointURL = strings.TrimSpace(v.EndpointURL)
		v.IdleTimeoutSeconds = max(15, min(600, v.IdleTimeoutSeconds))
		v.ImageMinIntervalMS = max(500, min(30000, v.ImageMinIntervalMS))
		v.VADThreshold = max(0.1, min(0.95, v.VADThreshold))
		v.SilenceDurationMS = max(200, min(3000, v.SilenceDurationMS))
		g, ok := s.guard.(realtimePolicy)
		if !ok || v.Provider != contract.QwenOmniRealtime || !realtimeID.MatchString(v.Model) ||
			!realtimeID.MatchString(v.Voice) || v.DailyBudgetMicros < -1 || len(v.APIKey) > 4096 ||
			strings.IndexFunc(v.APIKey, func(r rune) bool { return r < 33 || r > 126 }) >= 0 ||
			len(v.EndpointURL) > 2048 || g.ValidateWSS(v.EndpointURL) != nil ||
			(len(v.APIKey) >= 8 && (strings.Contains(v.EndpointURL, v.APIKey) || strings.Contains(v.Model, v.APIKey) || strings.Contains(v.Voice, v.APIKey))) {
			reply(w, nil, store.ErrInvalid)
			return
		}
		err = s.db.PutRealtime(v)
	}
	reply(w, publicRealtime(v), err)
}

type qwenEvent struct {
	Type     string              `json:"type"`
	Session  struct{ ID string } `json:"session"`
	Response struct {
		ID, Status string
		Usage      json.RawMessage
	} `json:"response"`
	Error                              struct{ Type, Code, Message string } `json:"error"`
	ResponseID                         string                               `json:"response_id"`
	ItemID                             string                               `json:"item_id"`
	AudioStartMS                       int                                  `json:"audio_start_ms"`
	AudioEndMS                         int                                  `json:"audio_end_ms"`
	CallID                             string                               `json:"call_id"`
	Name, Arguments, Delta, Transcript string
}

type qwenMessage map[string]any

func sessionUpdate(v contract.RealtimeSettings, setup *contract.RealtimeClientFrame) qwenMessage {
	session := qwenMessage{"modalities": []string{"text", "audio"}, "voice": v.Voice}
	if setup != nil {
		session["input_audio_format"] = "pcm16"
		session["output_audio_format"] = "pcm16"
		session["input_audio_transcription"] = qwenMessage{"model": "qwen3-asr-flash-realtime"}
		session["turn_detection"] = qwenMessage{"type": "server_vad", "threshold": v.VADThreshold, "silence_duration_ms": v.SilenceDurationMS}
		if setup.Instructions != "" {
			session["instructions"] = setup.Instructions
		}
		if len(setup.Tools) > 0 {
			session["tools"] = setup.Tools
		}
	}
	return qwenMessage{"type": "session.update", "session": session}
}

func (s *Server) dialRealtime(ctx context.Context, v contract.RealtimeSettings) (*websocket.Conn, contract.RealtimeTestResult) {
	var result contract.RealtimeTestResult
	g, ok := s.guard.(realtimePolicy)
	if !ok || v.Provider != contract.QwenOmniRealtime || v.APIKey == "" {
		result.Error = "Configure a realtime provider and API key first."
		return nil, result
	}
	u, err := url.Parse(v.EndpointURL)
	if err != nil || g.ValidateWSS(v.EndpointURL) != nil {
		result.Error = "Check the WebSocket endpoint and allowed domains."
		return nil, result
	}
	if !u.Query().Has("model") {
		u.RawQuery = url.Values{"model": {v.Model}}.Encode()
	}
	up, err := g.DialWSS(ctx, u.String(), http.Header{"Authorization": {"Bearer " + v.APIKey}})
	if err != nil {
		result.Error = "Connection failed. Check the endpoint, API key and gateway network."
		return nil, result
	}
	up.SetReadLimit(4 << 20)
	result.OK = true
	return up, result
}

// Bound the entire legacy handshake, including both provider acknowledgements.
func (s *Server) openRealtime(ctx context.Context, v contract.RealtimeSettings, setup *contract.RealtimeClientFrame) (*websocket.Conn, contract.RealtimeTestResult) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	up, result := s.dialRealtime(ctx, v)
	if up == nil {
		return nil, result
	}
	result.OK = false
	stop := context.AfterFunc(ctx, func() { up.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	up.SetReadDeadline(deadline)
	up.SetWriteDeadline(deadline)
	var created, updated qwenEvent
	if up.ReadJSON(&created) != nil || created.Type != "session.created" || up.WriteJSON(sessionUpdate(v, setup)) != nil {
		up.Close()
		result.Error = "The provider could not start a realtime session."
		return nil, result
	}
	err := up.ReadJSON(&updated)
	if !(err == nil && updated.Type == "session.updated") && !(setup == nil && websocket.IsCloseError(err, websocket.CloseNormalClosure)) {
		up.Close()
		result.Error = "The provider did not confirm the session settings."
		return nil, result
	}
	if id := created.Session.ID; realtimeID.MatchString(id) && !strings.Contains(id, v.APIKey) {
		result.SessionID = id
	}
	up.SetReadDeadline(time.Time{})
	result.OK = true
	return up, result
}

func (s *Server) testRealtime(w http.ResponseWriter, r *http.Request) {
	v, err := s.db.Realtime()
	if err != nil {
		reply(w, nil, err)
		return
	}
	start := time.Now()
	up, result := s.openRealtime(r.Context(), v, nil)
	result.LatencyMS = time.Since(start).Milliseconds()
	if up != nil {
		closeRealtime(up)
	}
	reply(w, result, nil)
}

func closeRealtime(c *websocket.Conn) {
	c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	c.Close()
}

func realtimeWrite(c *websocket.Conn, frame any) error {
	c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return c.WriteJSON(frame)
}

func realtimeError(c *websocket.Conn, code, message string) {
	realtimeWrite(c, contract.RealtimeServerFrame{Type: "error", Code: code, Message: message})
}

func (s *Server) realtimeSession(w http.ResponseWriter, r *http.Request) {
	ctx, cancel, claims, err := s.ledger.AuthorizeScope(r.Context(), bearer(r), contract.ScopeGatewayRealtime)
	if err != nil {
		http.Error(w, "invalid lease", 401)
		return
	}
	defer cancel()
	v, err := s.db.Realtime()
	if err != nil || !v.Enabled || v.APIKey == "" || v.DailyBudgetMicros == 0 || (claims.UserRole != "admin" && !v.AllowInvited) {
		http.Error(w, "realtime unavailable", 403)
		return
	}
	// The configured endpoint can pin a model. Bill the model actually dialed.
	endpoint, err := url.Parse(v.EndpointURL)
	if err != nil {
		http.Error(w, "realtime unavailable", 403)
		return
	}
	if model := endpoint.Query().Get("model"); model != "" {
		v.Model = model
	}
	if !realtimeID.MatchString(v.Model) || strings.Contains(v.Model, v.APIKey) || strings.Contains(v.Voice, v.APIKey) {
		http.Error(w, "realtime unavailable", 403)
		return
	}
	u := websocket.Upgrader{}
	client, err := u.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer closeRealtime(client)
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	client.SetReadLimit(4 << 20)
	b := realtimeBridge{
		client: client, db: s.db, ctx: ctx, cfg: v, sessionID: uuid.NewString(), userID: claims.UserID,
		openAI: r.URL.Path == "/realtime/openai", generation: 1, vad: true,
		responses: make(map[string]*realtimeResponse), calls: make(map[string]bool),
		imageInterval: time.Duration(v.ImageMinIntervalMS) * time.Millisecond,
	}
	if b.openAI {
		dialCtx, stopDial := context.WithTimeout(ctx, 8*time.Second)
		var result contract.RealtimeTestResult
		b.up, result = s.dialRealtime(dialCtx, v)
		stopDial()
		if b.up == nil {
			b.fail("connection_failed", result.Error)
			return
		}
	} else {
		b.up = s.legacyRealtime(ctx, client, v)
		if b.up == nil {
			return
		}
	}
	b.rates = pricing.RealtimePricing(v.Model, strings.ToLower(endpoint.Hostname()))
	defer func() {
		if err := s.db.CloseRealtime(context.Background(), b.sessionID); err != nil {
			log.Print("gateway realtime failed to reconcile session")
		}
	}()
	defer closeRealtime(b.up)
	stopUp := context.AfterFunc(ctx, func() { b.up.Close() })
	defer stopUp()
	b.run()
}

func (s *Server) legacyRealtime(ctx context.Context, client *websocket.Conn, v contract.RealtimeSettings) *websocket.Conn {
	client.SetReadDeadline(time.Now().Add(8 * time.Second))
	var setup contract.RealtimeClientFrame
	if client.ReadJSON(&setup) != nil || setup.Type != "setup" {
		realtimeError(client, "invalid_setup", "Send setup first.")
		return nil
	}
	for i, tool := range setup.Tools {
		if (tool.Type != "" && tool.Type != "function") || tool.Name == "" {
			realtimeError(client, "invalid_setup", "Only function tools are supported.")
			return nil
		}
		setup.Tools[i].Type = "function"
	}
	client.SetReadDeadline(time.Time{})
	up, result := s.openRealtime(ctx, v, &setup)
	if !result.OK {
		realtimeError(client, "connection_failed", result.Error)
		return nil
	}
	if realtimeWrite(client, contract.RealtimeServerFrame{Type: "ready", Provider: v.Provider, Model: v.Model, Voice: v.Voice,
		IdleTimeoutSeconds: v.IdleTimeoutSeconds, ImageMinIntervalMS: v.ImageMinIntervalMS}) != nil {
		closeRealtime(up)
		return nil
	}
	return up
}

type realtimeResponse struct {
	id             string
	canceled, done bool
}

type realtimeBridge struct {
	client, up                         *websocket.Conn
	ctx                                context.Context
	cfg                                contract.RealtimeSettings
	db                                 *store.Store
	rates                              pricing.RealtimeRates
	sessionID, userID, providerSession string
	openAI, vad                        bool
	imageInterval                      time.Duration
	lastImage                          time.Time
	audioSent                          bool
	commitAcks                         int
	generation                         uint64
	responseID                         string
	vadHold                            *realtimeResponse
	pending                            []*realtimeResponse
	responses                          map[string]*realtimeResponse
	calls                              map[string]bool
}

func realtimeRead[T any](ctx context.Context, c *websocket.Conn) <-chan T {
	frames := make(chan T)
	go func() {
		defer close(frames)
		for {
			var frame T
			if c.ReadJSON(&frame) != nil {
				return
			}
			select {
			case frames <- frame:
			case <-ctx.Done():
				return
			}
		}
	}()
	return frames
}

func (b *realtimeBridge) fail(code, message string) {
	if b.openAI {
		realtimeWrite(b.client, qwenMessage{"type": "error", "event_id": "event_" + uuid.NewString(), "error": qwenMessage{"type": "invalid_request_error", "code": code, "message": message}})
	} else {
		realtimeError(b.client, code, message)
	}
}

// One owner serializes writes, budget transitions and the cancellation barrier.
func (b *realtimeBridge) run() {
	ctx, cancel := context.WithCancel(b.ctx)
	defer cancel()
	input := realtimeRead[realtimeInput](ctx, b.client)
	events := realtimeRead[qwenEvent](ctx, b.up)
	timeout := time.Duration(b.cfg.IdleTimeoutSeconds) * time.Second
	idle := time.NewTimer(timeout)
	defer idle.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-idle.C:
			b.fail("idle_timeout", "Realtime session went idle.")
			return
		case f, ok := <-input:
			if !ok {
				return
			}
			var err error
			if b.openAI {
				err = b.forwardOpenAI(f)
			} else {
				err = b.forward(f.RealtimeClientFrame)
			}
			switch {
			case errors.Is(err, store.ErrQuota):
				b.fail("budget_exceeded", "Daily realtime budget exhausted.")
			case errors.Is(err, store.ErrInvalid):
				b.fail("invalid_request", "Unsupported realtime input.")
			case err != nil:
				b.fail("send_failed", "Could not send realtime input.")
				return
			case f.Type == "audio" && f.PCM16B64 != "" || f.Type == "tool_result" || f.Type == "text" && f.Text != "" ||
				f.Type == "input_audio_buffer.append" && f.Audio != "" || f.Type == "response.create" || f.Type == "conversation.item.create":
				idle.Reset(timeout)
			}
		case e, ok := <-events:
			if !ok {
				b.fail("disconnected", "Realtime provider disconnected.")
				return
			}
			if e.Type == "error" {
				clean := func(val string) string { return strings.ReplaceAll(val, b.cfg.APIKey, "[redacted]") }
				log.Printf("gateway realtime upstream_error type=%q code=%q message=%q", clean(e.Error.Type), clean(e.Error.Code), clean(e.Error.Message))
				b.fail("provider_error", "The realtime provider rejected the request.")
				return
			}
			if !e.safe(b.cfg.APIKey) {
				b.fail("provider_error", "Unsafe realtime provider response.")
				return
			}
			send, err := b.track(&e)
			if err != nil {
				if errors.Is(err, store.ErrQuota) {
					realtimeWrite(b.up, qwenMessage{"type": "response.cancel"})
					b.fail("budget_exceeded", "Daily realtime budget exhausted.")
				} else {
					b.fail("provider_error", "Could not account for realtime response.")
				}
				return
			}
			if !send {
				continue
			}
			if e.Type == "response.audio.delta" || e.Type == "response.function_call_arguments.done" {
				idle.Reset(timeout)
			}
			if b.openAI {
				if out := b.openAIEvent(e); out != nil && realtimeWrite(b.client, out) != nil {
					return
				}
			} else if out := b.translate(e); out.Type != "" {
				if realtimeWrite(b.client, out) != nil || out.Type == "error" {
					return
				}
			}
		}
	}
}

func (e qwenEvent) safe(key string) bool {
	for _, value := range []string{e.Session.ID, e.Response.ID, e.Response.Status, e.ResponseID, e.ItemID, e.CallID, e.Name, e.Arguments, e.Delta, e.Transcript} {
		if strings.Contains(value, key) {
			return false
		}
	}
	return true
}

func (b *realtimeBridge) reserve() (*realtimeResponse, error) {
	// A long-lived lease must not keep an old unlimited cap after an
	// administrator enables a budget.
	current, err := b.db.Realtime()
	if err != nil {
		return nil, err
	}
	if !current.Enabled || current.APIKey == "" {
		return nil, store.ErrQuota
	}
	r := &realtimeResponse{id: uuid.NewString()}
	err = b.db.ReserveRealtime(b.ctx, b.sessionID, r.id, b.userID, time.Now().UTC().Format(time.DateOnly), b.cfg.Model, current.DailyBudgetMicros, b.rates.HoldMicros())
	if err != nil {
		return nil, err
	}
	return r, nil
}

// The legacy protocol bundles one context or commit frame with a create.
// OpenAI sends each separately. In either case acquire the hold before
// forwarding any part of a generation request.
func (b *realtimeBridge) create(legacyInput qwenMessage) error {
	var r *realtimeResponse
	// A client commit consumes that buffer without generating a reply.
	// Reuse its VAD hold for the explicit create that follows.
	committed := legacyInput["type"] == "input_audio_buffer.commit" || b.openAI && !b.audioSent
	if committed && b.vadHold != nil {
		r, b.vadHold = b.vadHold, nil
	} else {
		var err error
		r, err = b.reserve()
		if err != nil {
			return err
		}
	}
	if legacyInput != nil {
		if err := realtimeWrite(b.up, legacyInput); err != nil {
			return err
		}
	}
	b.pending = append(b.pending, r)
	return realtimeWrite(b.up, qwenMessage{"type": "response.create"})
}

func (b *realtimeBridge) audio(data string) error {
	if data == "" {
		return nil
	}
	// Server VAD can initiate a response without an explicit create. Gate
	// the first audio packet before the provider can start such a turn.
	if b.vad && b.vadHold == nil {
		r, err := b.reserve()
		if err != nil {
			return err
		}
		b.vadHold = r
	}
	b.audioSent = true
	return realtimeWrite(b.up, qwenMessage{"type": "input_audio_buffer.append", "audio": data})
}

func (b *realtimeBridge) image(data string) error {
	if !b.audioSent || data == "" || time.Since(b.lastImage) < b.imageInterval {
		return nil
	}
	b.lastImage = time.Now()
	return realtimeWrite(b.up, qwenMessage{"type": "input_image_buffer.append", "image": data})
}

func (b *realtimeBridge) cancelResponse(id string) error {
	b.generation++
	if id == "" {
		id = b.responseID
	}
	if r := b.responses[id]; r != nil && !r.done {
		r.canceled = true
	} else if len(b.pending) > 0 {
		b.pending[0].canceled = true
	} else if b.vadHold != nil {
		b.vadHold.canceled = true
	}
	return realtimeWrite(b.up, qwenMessage{"type": "response.cancel"})
}

// Bind in send order. A response can finish after cancellation or after a
// newer response starts, so settlement must precede any playback filtering.
func (b *realtimeBridge) track(e *qwenEvent) (bool, error) {
	switch e.Type {
	case "input_audio_buffer.committed":
		// The client may already have appended audio for the next turn.
		if b.commitAcks > 0 {
			b.commitAcks--
			return false, nil
		}
		b.audioSent = false
		if b.vadHold != nil {
			b.pending = append(b.pending, b.vadHold)
			b.vadHold = nil
		}
	case "response.created", "response.done":
		id := e.Response.ID
		if id == "" {
			id = e.ResponseID
		}
		if id == "" {
			id = b.responseID
		}
		if id == "" {
			return false, store.ErrInvalid
		}
		r := b.responses[id]
		if r == nil {
			switch {
			case len(b.pending) > 0:
				r, b.pending = b.pending[0], b.pending[1:]
			case b.vadHold != nil:
				r, b.vadHold = b.vadHold, nil
			default:
				// Provider-initiated turn without a preceding commit.
				var err error
				r, err = b.reserve()
				if err != nil {
					return false, err
				}
			}
			if err := b.db.BindRealtimeResponse(b.ctx, b.sessionID, r.id, id); err != nil {
				return false, err
			}
			r.id = id
			b.responses[id] = r
			b.responseID = id
		} else if r.done || e.Type == "response.created" {
			return false, nil
		}
		e.Response.ID = id
		if e.Type == "response.done" {
			if err := b.db.SettleRealtime(b.ctx, b.sessionID, id, b.rates.CostMicros(e.Response.Usage), b.rates.Version); err != nil {
				return false, err
			}
			r.done = true
			if r.canceled {
				e.Response.Status = "cancelled"
				return b.openAI, nil
			}
		}
	case "response.audio.delta", "response.audio_transcript.delta", "response.text.delta", "response.function_call_arguments.done":
		if e.ResponseID == "" {
			e.ResponseID = b.responseID
		}
		if r := b.responses[e.ResponseID]; r != nil && (r.done || r.canceled) {
			return false, nil
		}
		if !b.openAI && b.responseID != "" && e.ResponseID != b.responseID {
			return false, nil
		}
	}
	return true, nil
}

func (b *realtimeBridge) forward(f contract.RealtimeClientFrame) error {
	var item qwenMessage
	switch f.Type {
	case "audio":
		return b.audio(f.PCM16B64)
	case "image":
		return b.image(f.JPEGB64)
	case "cancel":
		return b.cancelResponse("")
	case "commit":
		if err := b.create(qwenMessage{"type": "input_audio_buffer.commit"}); err != nil {
			return err
		}
		b.audioSent = false
		b.commitAcks++
		return nil
	case "text":
		item = qwenMessage{"type": "message", "role": "user", "content": []qwenMessage{{"type": "input_text", "text": f.Text}}}
	case "tool_result":
		item = qwenMessage{"type": "function_call_output", "call_id": f.CallID, "output": f.Output}
	default:
		return store.ErrInvalid
	}
	return b.create(qwenMessage{"type": "conversation.item.create", "item": item})
}

func (b *realtimeBridge) translate(e qwenEvent) contract.RealtimeServerFrame {
	var out contract.RealtimeServerFrame
	switch e.Type {
	case "input_audio_buffer.speech_started":
		out.Type = "speech_started"
	case "input_audio_buffer.speech_stopped":
		out.Type = "speech_stopped"
	case "conversation.item.input_audio_transcription.completed":
		out.Type, out.Text, out.Final = "user_transcript", e.Transcript, true
	case "response.audio.delta":
		out.Type, out.PCM16B64, out.SampleRate, out.Generation = "audio_delta", e.Delta, 24000, b.generation
	case "response.audio_transcript.delta", "response.text.delta":
		out.Type, out.Text, out.Generation = "text_delta", e.Delta, b.generation
	case "response.function_call_arguments.done":
		out.Type, out.CallID, out.Name, out.Arguments = "tool_call", e.CallID, e.Name, e.Arguments
	case "response.done":
		if e.Response.Status == "failed" {
			out.Type, out.Code, out.Message = "error", "response_failed", "The realtime response failed."
		} else {
			out.Type, out.Generation = "response_done", b.generation
		}
	}
	return out
}
