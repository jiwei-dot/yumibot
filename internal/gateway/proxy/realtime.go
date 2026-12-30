package proxy

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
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
	Type                               string                      `json:"type"`
	Session                            struct{ ID string }         `json:"session"`
	Response                           struct{ ID, Status string } `json:"response"`
	Error                              struct{ Type, Code, Message string } `json:"error"`
	ResponseID                         string                      `json:"response_id"`
	CallID                             string                      `json:"call_id"`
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

// Bound the entire handshake, including both provider acknowledgements. Never
// forward an upstream error body, WebSocket close reason or dial error.
func (s *Server) openRealtime(ctx context.Context, v contract.RealtimeSettings, setup *contract.RealtimeClientFrame) (*websocket.Conn, contract.RealtimeTestResult) {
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
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	up, err := g.DialWSS(ctx, u.String(), http.Header{"Authorization": {"Bearer " + v.APIKey}})
	if err != nil {
		result.Error = "Connection failed. Check the endpoint, API key and gateway network."
		return nil, result
	}
	stop := context.AfterFunc(ctx, func() { up.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	up.SetReadLimit(4 << 20)
	up.SetReadDeadline(deadline)
	up.SetWriteDeadline(deadline)
	var created, updated qwenEvent
	if up.ReadJSON(&created) != nil || created.Type != "session.created" || up.WriteJSON(sessionUpdate(v, setup)) != nil {
		up.Close()
		result.Error = "The provider could not start a realtime session."
		return nil, result
	}
	err = up.ReadJSON(&updated)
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
	u := websocket.Upgrader{}
	client, err := u.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer closeRealtime(client)
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	client.SetReadLimit(4 << 20)
	client.SetReadDeadline(time.Now().Add(8 * time.Second))
	var setup contract.RealtimeClientFrame
	if client.ReadJSON(&setup) != nil || setup.Type != "setup" {
		realtimeError(client, "invalid_setup", "Send setup first.")
		return
	}
	for i, tool := range setup.Tools {
		if (tool.Type != "" && tool.Type != "function") || tool.Name == "" {
			realtimeError(client, "invalid_setup", "Only function tools are supported.")
			return
		}
		setup.Tools[i].Type = "function"
	}
	client.SetReadDeadline(time.Time{})
	up, result := s.openRealtime(ctx, v, &setup)
	if !result.OK {
		realtimeError(client, "connection_failed", result.Error)
		return
	}
	defer closeRealtime(up)
	stopUp := context.AfterFunc(ctx, func() { up.Close() })
	defer stopUp()
	if realtimeWrite(client, contract.RealtimeServerFrame{Type: "ready", Provider: v.Provider, Model: v.Model, Voice: v.Voice,
		IdleTimeoutSeconds: v.IdleTimeoutSeconds, ImageMinIntervalMS: v.ImageMinIntervalMS}) != nil {
		return
	}
	b := realtimeBridge{client: client, up: up, generation: 1, imageInterval: time.Duration(v.ImageMinIntervalMS) * time.Millisecond}
	b.run(ctx, time.Duration(v.IdleTimeoutSeconds)*time.Second, v.APIKey)
}

type realtimeBridge struct {
	client, up    *websocket.Conn
	imageInterval time.Duration
	lastImage     time.Time
	audioSent     bool
	generation    uint64
	responseID    string
	canceled      bool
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

// One owner serializes both writes and advances the cancellation barrier.
func (b *realtimeBridge) run(ctx context.Context, timeout time.Duration, key string) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	input := realtimeRead[contract.RealtimeClientFrame](ctx, b.client)
	events := realtimeRead[qwenEvent](ctx, b.up)
	idle := time.NewTimer(timeout)
	defer idle.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-idle.C:
			realtimeError(b.client, "idle_timeout", "Realtime session went idle.")
			return
		case f, ok := <-input:
			if !ok {
				return
			}
			if f.Type == "audio" && f.PCM16B64 != "" || f.Type == "tool_result" || f.Type == "text" && f.Text != "" {
				idle.Reset(timeout)
			}
			if err := b.forward(f); err != nil {
				realtimeError(b.client, "send_failed", "Could not send realtime input.")
				return
			}
		case e, ok := <-events:
			if !ok {
				realtimeError(b.client, "disconnected", "Realtime provider disconnected.")
				return
			}
			if e.Type == "error" {
				msg := strings.ReplaceAll(e.Error.Message, key, "[redacted]")
				log.Printf("gateway realtime upstream_error type=%q code=%q message=%q", e.Error.Type, e.Error.Code, msg)
			}
			out := b.translate(e)
			if out.Type == "" {
				continue
			}
			// A misconfigured upstream could echo credentials outside its error envelope.
			if strings.Contains(out.Text, key) || strings.Contains(out.PCM16B64, key) ||
				strings.Contains(out.Arguments, key) || strings.Contains(out.CallID, key) || strings.Contains(out.Name, key) {
				realtimeError(b.client, "provider_error", "Unsafe realtime provider response.")
				return
			}
			if out.Type == "audio_delta" || out.Type == "tool_call" {
				idle.Reset(timeout)
			}
			if realtimeWrite(b.client, out) != nil || out.Type == "error" {
				return
			}
		}
	}
}

func (b *realtimeBridge) forward(f contract.RealtimeClientFrame) error {
	var item qwenMessage
	switch f.Type {
	case "audio":
		if f.PCM16B64 == "" {
			return nil
		}
		b.audioSent = true
		return realtimeWrite(b.up, qwenMessage{"type": "input_audio_buffer.append", "audio": f.PCM16B64})
	case "image":
		if !b.audioSent || f.JPEGB64 == "" || time.Since(b.lastImage) < b.imageInterval {
			return nil
		}
		b.lastImage = time.Now()
		return realtimeWrite(b.up, qwenMessage{"type": "input_image_buffer.append", "image": f.JPEGB64})
	case "cancel":
		b.generation++
		b.canceled = true
		return realtimeWrite(b.up, qwenMessage{"type": "response.cancel"})
	case "commit":
		b.audioSent = false
		if err := realtimeWrite(b.up, qwenMessage{"type": "input_audio_buffer.commit"}); err != nil {
			return err
		}
	case "text":
		item = qwenMessage{"type": "message", "role": "user", "content": []qwenMessage{{"type": "input_text", "text": f.Text}}}
	case "tool_result":
		item = qwenMessage{"type": "function_call_output", "call_id": f.CallID, "output": f.Output}
	default:
		return store.ErrInvalid
	}
	if item != nil {
		if err := realtimeWrite(b.up, qwenMessage{"type": "conversation.item.create", "item": item}); err != nil {
			return err
		}
	}
	return realtimeWrite(b.up, qwenMessage{"type": "response.create"})
}

func (b *realtimeBridge) translate(e qwenEvent) contract.RealtimeServerFrame {
	var out contract.RealtimeServerFrame
	switch e.Type {
	case "input_audio_buffer.committed":
		b.audioSent = false
	case "input_audio_buffer.speech_started":
		out.Type = "speech_started"
	case "input_audio_buffer.speech_stopped":
		out.Type = "speech_stopped"
	case "conversation.item.input_audio_transcription.completed":
		out.Type, out.Text, out.Final = "user_transcript", e.Transcript, true
	case "error":
		out.Type, out.Code, out.Message = "error", "provider_error", "The realtime provider rejected the request."
	case "response.created":
		if !b.canceled || e.Response.ID == "" || e.Response.ID != b.responseID {
			b.responseID, b.canceled = e.Response.ID, false
		}
	default:
		id := e.ResponseID
		if id == "" {
			id = e.Response.ID
		}
		if b.canceled || (id != "" && b.responseID != "" && id != b.responseID) {
			return out
		}
		if id != "" {
			b.responseID = id
		}
		switch e.Type {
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
	}
	return out
}
