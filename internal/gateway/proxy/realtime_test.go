package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/netguard"
)

const realtimeSecret = "private-service-abcd"

func TestRealtimeControl(t *testing.T) {
	s, token := testServer(t)
	h := s.Control("admin")
	const path = "/control/realtime"
	if send(h, "GET", path, token, "").Code != 401 {
		t.Fatal("lease allowed on control")
	}
	for _, body := range []string{`null`, `{"provider":"other"}`, `{"endpoint_url":"ws://127.0.0.1"}`, `{"daily_budget_micros":-2}`, `{"api_key":"x\ny"}`} {
		if send(h, "PUT", path, "admin", body).Code != 400 {
			t.Error("expected invalid settings")
		}
	}
	call := func(method, body string) contract.RealtimePublicSettings {
		t.Helper()
		w := send(h, method, path, "admin", body)
		var out contract.RealtimePublicSettings
		if w.Code != 200 || strings.Contains(w.Body.String(), realtimeSecret) || strings.Contains(w.Body.String(), `"api_key"`) ||
			json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal("unsafe or invalid response", w.Code)
		}
		return out
	}
	if call("GET", "").RealtimeConfig != contract.DefaultRealtimeConfig() {
		t.Fatal("defaults")
	}
	got := call("PUT", `{"api_key":"`+realtimeSecret+`","idle_timeout_seconds":2,"image_min_interval_ms":99999,"vad_threshold":1,"silence_duration_ms":50}`)
	if got.APIKeyHint != "••••abcd" || !got.APIKeyConfigured || got.IdleTimeoutSeconds != 15 || got.ImageMinIntervalMS != 30000 || got.VADThreshold != 0.95 || got.SilenceDurationMS != 200 || call("GET", "") != got {
		t.Fatal("normalization or projection")
	}
	call("PUT", `{"enabled":true}`)
	if cfg, err := s.db.Realtime(); err != nil || !cfg.Enabled || cfg.APIKey != realtimeSecret {
		t.Fatal("omitted key was lost")
	}
	if got := call("PUT", `{"api_key":"short"}`); got.APIKeyHint != "" || !got.APIKeyConfigured {
		t.Fatal("short key exposed")
	}
	if call("PUT", `{"api_key":""}`).APIKeyConfigured {
		t.Fatal("key not cleared")
	}
}

// The only alternate dial target is a TLS server owned by this test.
type mockRealtimePolicy struct {
	*netguard.Guard
	server *httptest.Server
}

func (p mockRealtimePolicy) DialWSS(ctx context.Context, raw string, h http.Header) (*websocket.Conn, error) {
	u, err := url.Parse(raw)
	if err != nil || p.ValidateWSS(raw) != nil {
		return nil, netguard.ErrDestination
	}
	d := websocket.Dialer{TLSClientConfig: p.server.Client().Transport.(*http.Transport).TLSClientConfig}
	c, _, err := d.DialContext(ctx, "wss"+strings.TrimPrefix(p.server.URL, "https")+u.RequestURI(), h)
	return c, err
}

type realtimeMock struct {
	conn   *websocket.Conn
	update qwenMessage
}

func mockRealtime(t *testing.T, s *Server, fail bool) <-chan realtimeMock {
	t.Helper()
	cfg, err := s.db.Realtime()
	if err != nil {
		t.Fatal(err)
	}
	cfg.APIKey, cfg.Enabled, cfg.AllowInvited = realtimeSecret, true, false
	if err := s.db.PutRealtime(cfg); err != nil {
		t.Fatal(err)
	}
	sessions := make(chan realtimeMock, 2)
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+realtimeSecret || r.URL.RawQuery != "model="+cfg.Model {
			t.Error("authorization or model missing")
		}
		u := websocket.Upgrader{}
		c, err := u.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		id := "sess_123"
		if fail {
			id = realtimeSecret
		}
		c.WriteJSON(qwenMessage{"type": "session.created", "session": qwenMessage{"id": id}})
		var msg struct {
			Type    string
			Session qwenMessage
		}
		if c.ReadJSON(&msg) != nil || msg.Type != "session.update" || msg.Session["voice"] != cfg.Voice {
			t.Error("session.update missing")
			c.Close()
			return
		}
		if fail {
			c.WriteJSON(qwenMessage{"type": "error", "error": qwenMessage{"message": realtimeSecret}})
			c.Close()
			return
		}
		c.WriteJSON(qwenMessage{"type": "session.updated"})
		sessions <- realtimeMock{c, msg.Session}
	}))
	t.Cleanup(up.Close)
	s.guard = mockRealtimePolicy{netguard.New(), up}
	return sessions
}

func TestRealtimeProbe(t *testing.T) {
	for _, fail := range []bool{false, true} {
		s, _ := testServer(t)
		sessions := mockRealtime(t, s, fail)
		cfg, _ := s.db.Realtime()
		cfg.EndpointURL += "?model=" + cfg.Model
		cfg.Enabled = false
		if err := s.db.PutRealtime(cfg); err != nil {
			t.Fatal(err)
		}
		w := send(s.Control("admin"), "POST", "/control/realtime/test", "admin", `{"api_key":"override"}`)
		var got contract.RealtimeTestResult
		if w.Code != 200 || strings.Contains(w.Body.String(), realtimeSecret) || json.Unmarshal(w.Body.Bytes(), &got) != nil ||
			got.OK == fail || (got.Error != "") != fail {
			t.Fatal("unsafe or incorrect probe result")
		}
		if !fail {
			mock := <-sessions
			mock.conn.Close()
			if got.SessionID != "sess_123" || len(mock.update) != 2 {
				t.Fatal("unexpected probe")
			}
		}
	}
}

func realtimeLease(t *testing.T, s *Server, role string) string {
	t.Helper()
	l, err := s.ledger.IssueLease(contract.LeaseRequest{UserID: role, UserRole: role, ThreadID: "th", SandboxID: "sb", TurnID: role, RootTurnID: role, TTLSeconds: 60, Scopes: []contract.LeaseScope{contract.ScopeGatewayRealtime}})
	if err != nil {
		t.Fatal(err)
	}
	return l.Token
}

func connectRealtime(t *testing.T, s *Server, token string) *websocket.Conn {
	t.Helper()
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	c, _, err := new(websocket.Dialer).Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/realtime/session", http.Header{"Authorization": {"Bearer " + token}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err := c.WriteJSON(contract.RealtimeClientFrame{Type: "setup", Instructions: "Help", Tools: []contract.RealtimeTool{{Name: "inspect"}}}); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRealtimeBridge(t *testing.T) {
	s, proxyToken := testServer(t)
	sessions := mockRealtime(t, s, false)
	token := realtimeLease(t, s, "user")
	for bearer, status := range map[string]int{proxyToken: 401, token: 403, "invalid": 401} {
		if got := send(s, "GET", "/realtime/session", bearer, "").Code; got != status {
			t.Fatal("lease or role gate", got)
		}
	}
	cfg, _ := s.db.Realtime()
	cfg.AllowInvited = true
	if err := s.db.PutRealtime(cfg); err != nil {
		t.Fatal(err)
	}
	client := connectRealtime(t, s, token)
	read := func(kind string) contract.RealtimeServerFrame {
		t.Helper()
		var f contract.RealtimeServerFrame
		if err := client.ReadJSON(&f); err != nil || f.Type != kind {
			t.Fatal("expected", kind, "got", f.Type, err)
		}
		return f
	}
	if f := read("ready"); f.Model != cfg.Model || f.IdleTimeoutSeconds != 60 || f.ImageMinIntervalMS != 3000 {
		t.Fatal("ready settings")
	}
	mock := <-sessions
	up, session := mock.conn, mock.update
	defer up.Close()
	vad := session["turn_detection"].(map[string]any)
	if session["input_audio_format"] != "pcm16" || session["output_audio_format"] != "pcm16" || session["instructions"] != "Help" ||
		len(session["tools"].([]any)) != 1 || vad["type"] != "server_vad" || vad["threshold"] != 0.5 || vad["silence_duration_ms"] != float64(600) {
		t.Fatal("provider setup")
	}
	expect := func(kind string) qwenMessage {
		t.Helper()
		var m qwenMessage
		if err := up.ReadJSON(&m); err != nil || m["type"] != kind {
			t.Fatal("expected", kind, "got", m["type"], err)
		}
		return m
	}
	for _, f := range []contract.RealtimeClientFrame{
		{Type: "image", JPEGB64: "early"}, {Type: "audio", PCM16B64: "YWE="}, {Type: "image", JPEGB64: "first"},
		{Type: "image", JPEGB64: "too-soon"}, {Type: "audio", PCM16B64: "YmI="},
	} {
		if err := client.WriteJSON(f); err != nil {
			t.Fatal(err)
		}
	}
	if expect("input_audio_buffer.append")["audio"] != "YWE=" || expect("input_image_buffer.append")["image"] != "first" ||
		expect("input_audio_buffer.append")["audio"] != "YmI=" {
		t.Fatal("frame ordering/cooldown")
	}
	up.WriteJSON(qwenMessage{"type": "input_audio_buffer.speech_started"})
	up.WriteJSON(qwenMessage{"type": "input_audio_buffer.speech_stopped"})
	up.WriteJSON(qwenMessage{"type": "conversation.item.input_audio_transcription.completed", "transcript": "hello"})
	read("speech_started")
	read("speech_stopped")
	if f := read("user_transcript"); !f.Final || f.Text != "hello" {
		t.Fatal("transcript")
	}
	up.WriteJSON(qwenMessage{"type": "response.created", "response": qwenMessage{"id": "old"}})
	audio := func(id string) {
		up.WriteJSON(qwenMessage{"type": "response.audio.delta", "response_id": id, "delta": id})
	}
	audio("old")
	first := read("audio_delta")
	if first.SampleRate != 24000 || first.PCM16B64 != "old" {
		t.Fatal("audio format")
	}
	client.WriteJSON(contract.RealtimeClientFrame{Type: "cancel"})
	expect("response.cancel")
	audio("old")
	up.WriteJSON(qwenMessage{"type": "response.done", "response": qwenMessage{"id": "old"}})
	up.WriteJSON(qwenMessage{"type": "response.created", "response": qwenMessage{"id": "new"}})
	audio("old")
	audio("new")
	second := read("audio_delta")
	if second.Generation != first.Generation+1 || second.PCM16B64 != "new" {
		t.Fatal("late audio passed cancellation barrier")
	}
	up.WriteJSON(qwenMessage{"type": "response.audio_transcript.delta", "delta": "hi"})
	if f := read("text_delta"); f.Text != "hi" || f.Generation != second.Generation {
		t.Fatal("text delta")
	}
	up.WriteJSON(qwenMessage{"type": "response.function_call_arguments.done", "call_id": "call", "name": "inspect", "arguments": "{}"})
	if f := read("tool_call"); f.CallID != "call" || f.Name != "inspect" || f.Arguments != "{}" {
		t.Fatal("function call")
	}
	up.WriteJSON(qwenMessage{"type": "response.done"})
	if read("response_done").Generation != second.Generation {
		t.Fatal("wrong generation")
	}
	client.WriteJSON(contract.RealtimeClientFrame{Type: "tool_result", CallID: "call", Output: "ok"})
	item := expect("conversation.item.create")["item"].(map[string]any)
	if item["type"] != "function_call_output" || item["call_id"] != "call" || item["output"] != "ok" {
		t.Fatal("tool result")
	}
	expect("response.create")
	client.WriteJSON(contract.RealtimeClientFrame{Type: "text", Text: "more"})
	if expect("conversation.item.create")["item"].(map[string]any)["role"] != "user" {
		t.Fatal("user text")
	}
	expect("response.create")
	client.WriteJSON(contract.RealtimeClientFrame{Type: "commit"})
	expect("input_audio_buffer.commit")
	expect("response.create")
	up.WriteJSON(qwenMessage{"type": "error", "error": qwenMessage{"message": realtimeSecret}})
	if f := read("error"); f.Code != "provider_error" || strings.Contains(f.Message, realtimeSecret) {
		t.Fatal("unsafe error")
	}
}

func TestRealtimeUnavailable(t *testing.T) {
	s, _ := testServer(t)
	token := realtimeLease(t, s, "admin")
	for _, reason := range []string{"disabled", "missing key", "zero budget"} {
		cfg := contract.RealtimeSettings{RealtimeConfig: contract.DefaultRealtimeConfig(), APIKey: realtimeSecret}
		cfg.Enabled = true
		switch reason {
		case "disabled":
			cfg.Enabled = false
		case "missing key":
			cfg.APIKey = ""
		case "zero budget":
			cfg.DailyBudgetMicros = 0
		}
		if err := s.db.PutRealtime(cfg); err != nil {
			t.Fatal(err)
		}
		if send(s, "GET", "/realtime/session", token, "").Code != 403 {
			t.Error("expected denial for", reason)
		}
	}
}

func TestRealtimeAdminAndRevocation(t *testing.T) {
	s, _ := testServer(t)
	sessions := mockRealtime(t, s, false)
	client := connectRealtime(t, s, realtimeLease(t, s, "admin"))
	var ready contract.RealtimeServerFrame
	if client.ReadJSON(&ready) != nil || ready.Type != "ready" {
		t.Fatal("admin denied")
	}
	up := (<-sessions).conn
	defer up.Close()
	s.ledger.RevokeUser("admin")
	if _, _, err := up.ReadMessage(); err == nil || strings.Contains(err.Error(), "timeout") {
		t.Fatal("provider connection survived lease")
	}
}

func TestRealtimeIdleAndProviderEcho(t *testing.T) {
	for _, test := range []string{"idle_timeout", "provider_error"} {
		t.Run(test, func(t *testing.T) {
			s, _ := testServer(t)
			sessions := mockRealtime(t, s, false)
			cfg, _ := s.db.Realtime()
			// Use a short timeout here. Control writes clamp it to at least 15 seconds.
			cfg.IdleTimeoutSeconds = 1
			if err := s.db.PutRealtime(cfg); err != nil {
				t.Fatal(err)
			}
			client := connectRealtime(t, s, realtimeLease(t, s, "admin"))
			var frame contract.RealtimeServerFrame
			if client.ReadJSON(&frame) != nil || frame.Type != "ready" {
				t.Fatal("missing ready")
			}
			up := (<-sessions).conn
			defer up.Close()
			if test == "provider_error" {
				up.WriteJSON(qwenMessage{"type": "response.audio_transcript.delta", "delta": "Bearer " + realtimeSecret})
			}
			if client.ReadJSON(&frame) != nil || frame.Type != "error" || frame.Code != test || strings.Contains(frame.Message, realtimeSecret) {
				t.Fatal("wrong close reason")
			}
			if _, _, err := client.ReadMessage(); !websocket.IsCloseError(err, websocket.CloseNormalClosure) {
				t.Fatal("missing clean close", err)
			}
		})
	}
}
