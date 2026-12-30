package proxy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/netguard"
	"github.com/jiwei-dot/yumibot/internal/gateway/pricing"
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

// httptest.Server.Close does not wait for hijacked WebSockets. Let the
// handler finish disconnect settlement before closing its SQLite store.
func realtimeTestServer(t *testing.T, s *Server) *httptest.Server {
	t.Helper()
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		s.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		server.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("realtime handler failed to exit")
		}
	})
	return server
}

func connectRealtime(t *testing.T, s *Server, token string) *websocket.Conn {
	t.Helper()
	server := realtimeTestServer(t, s)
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
		if send(s, "GET", "/realtime/session", token, "").Code != 403 || send(s, "GET", "/realtime/openai", token, "").Code != 403 {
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

func wsSend(t *testing.T, c *websocket.Conn, msg qwenMessage) {
	t.Helper()
	if err := c.WriteJSON(msg); err != nil {
		t.Fatal(err)
	}
}

func wsRead(t *testing.T, c *websocket.Conn, kind string) qwenMessage {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, raw, err := c.ReadMessage()
	if err != nil {
		t.Fatalf("waiting for %s: %v", kind, err)
	}
	var msg qwenMessage
	if bytes.Contains(raw, []byte(realtimeSecret)) {
		t.Fatal("secret in frame")
	}
	if json.Unmarshal(raw, &msg) != nil || msg["type"] != kind {
		t.Fatalf("expected %s, got %s", kind, msg["type"])
	}
	return msg
}

func openAIClient(t *testing.T, s *Server, sessions <-chan realtimeMock, session qwenMessage) (*websocket.Conn, realtimeMock) {
	t.Helper()
	server := realtimeTestServer(t, s)
	token := realtimeLease(t, s, "admin")
	c, _, err := new(websocket.Dialer).Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/realtime/openai", http.Header{"Authorization": {"Bearer " + token}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if wsRead(t, c, "session.created")["session"].(map[string]any)["id"] != "sess_123" {
		t.Fatal("missing session id")
	}
	wsSend(t, c, qwenMessage{"type": "session.update", "session": session})
	wsRead(t, c, "session.updated")
	mock := <-sessions
	t.Cleanup(func() { mock.conn.Close() })
	return c, mock
}

func TestOpenAIManualSingleGeneration(t *testing.T) {
	s, proxyToken := testServer(t)
	sessions := mockRealtime(t, s, false)
	for token, status := range map[string]int{proxyToken: 401, realtimeLease(t, s, "user"): 403, "invalid": 401} {
		if got := send(s, "GET", "/realtime/openai", token, "").Code; got != status {
			t.Fatalf("gate %d", got)
		}
	}
	c, mock := openAIClient(t, s, sessions, qwenMessage{
		"audio": qwenMessage{"input": qwenMessage{"turn_detection": nil}},
		"voice": "override", "instructions": "help", "input_audio_format": "g711",
		"tools": []qwenMessage{{"type": "function", "name": "background_agent"}, {"type": "function", "name": "remain_silent"}, {"name": "inspect"}, {"type": "mcp", "name": "background_agent"}},
	})
	up, session := mock.conn, mock.update
	if td, ok := session["turn_detection"]; !ok || td != nil || session["voice"] != "Tina" || session["instructions"] != "help" ||
		session["input_audio_format"] != "pcm16" || session["output_audio_format"] != "pcm16" || session["input_audio_transcription"].(map[string]any)["model"] != "qwen3-asr-flash-realtime" {
		t.Fatal("manual config", session)
	}
	tools := session["tools"].([]any)
	if len(tools) != 2 || tools[0].(map[string]any)["name"] != "background_agent" || tools[1].(map[string]any)["name"] != "remain_silent" {
		t.Fatal("tools", tools)
	}
	wsSend(t, c, qwenMessage{"type": "conversation.item.create", "item": qwenMessage{"type": "message", "role": "user", "content": []qwenMessage{{"type": "input_text", "text": "hello"}}}})
	wsSend(t, c, qwenMessage{"type": "conversation.item.create", "item": qwenMessage{"type": "function_call_output", "call_id": "call", "output": "ok"}})
	wsSend(t, c, qwenMessage{"type": "input_audio_buffer.append", "audio": "YWE="})
	wsSend(t, c, qwenMessage{"type": "input_audio_buffer.commit"})
	wsSend(t, c, qwenMessage{"type": "yumibot.image.append", "image": "YQ=="})
	wsSend(t, c, qwenMessage{"type": "response.create"})
	wsSend(t, c, qwenMessage{"type": "input_audio_buffer.append", "audio": "YmI="})
	if wsRead(t, up, "conversation.item.create")["item"].(map[string]any)["role"] != "user" {
		t.Fatal("message")
	}
	if item := wsRead(t, up, "conversation.item.create")["item"].(map[string]any); item["call_id"] != "call" || item["output"] != "ok" {
		t.Fatal(item)
	}
	if wsRead(t, up, "input_audio_buffer.append")["audio"] != "YWE=" {
		t.Fatal("audio changed")
	}
	wsRead(t, up, "input_audio_buffer.commit")
	wsRead(t, up, "response.create")
	wsRead(t, up, "input_audio_buffer.append")
	// A late commit acknowledgement must not clear the new audio buffer.
	wsSend(t, up, qwenMessage{"type": "input_audio_buffer.committed"})
	wsSend(t, up, qwenMessage{"type": "input_audio_buffer.speech_started"})
	wsRead(t, c, "input_audio_buffer.speech_started")
	wsSend(t, c, qwenMessage{"type": "yumibot.image.append", "image": "YQ=="})
	wsRead(t, up, "input_image_buffer.append")
}

func TestOpenAIImages(t *testing.T) {
	s, _ := testServer(t)
	sessions := mockRealtime(t, s, false)
	c, mock := openAIClient(t, s, sessions, qwenMessage{"turn_detection": nil})
	if value, ok := mock.update["turn_detection"]; !ok || value != nil {
		t.Fatal("flat manual mode")
	}
	image := func(data string) { wsSend(t, c, qwenMessage{"type": "yumibot.image.append", "image": data}) }
	image("YQ==")
	wsSend(t, c, qwenMessage{"type": "input_audio_buffer.append", "audio": "YWE="})
	image(base64.StdEncoding.EncodeToString(make([]byte, (2<<20)+1)))
	image("Yg==")
	image("Yw==")
	wsSend(t, c, qwenMessage{"type": "input_audio_buffer.commit"})
	wsRead(t, mock.conn, "input_audio_buffer.append")
	if wsRead(t, mock.conn, "input_image_buffer.append")["image"] != "Yg==" {
		t.Fatal("wrong image")
	}
	wsRead(t, mock.conn, "input_audio_buffer.commit")
}

func TestOpenAIEvents(t *testing.T) {
	s, _ := testServer(t)
	sessions := mockRealtime(t, s, false)
	c, mock := openAIClient(t, s, sessions, qwenMessage{})
	up := mock.conn
	if vad := mock.update["turn_detection"].(map[string]any); vad["type"] != "server_vad" || vad["threshold"] != 0.5 || vad["silence_duration_ms"] != float64(600) {
		t.Fatal(vad)
	}
	wsSend(t, c, qwenMessage{"type": "input_audio_buffer.append", "audio": "YWE="})
	wsRead(t, up, "input_audio_buffer.append")
	for _, kind := range []string{"input_audio_buffer.speech_started", "input_audio_buffer.speech_stopped", "conversation.item.input_audio_transcription.completed"} {
		wsSend(t, up, qwenMessage{"type": kind, "item_id": "mic", "transcript": "hello"})
		msg := wsRead(t, c, kind)
		if msg["item_id"] != "mic" || strings.HasSuffix(kind, "completed") && msg["transcript"] != "hello" {
			t.Fatal(msg)
		}
	}
	wsSend(t, up, qwenMessage{"type": "input_audio_buffer.committed"})
	wsSend(t, up, qwenMessage{"type": "response.created", "response": qwenMessage{"id": "r"}})
	wsRead(t, c, "response.created")
	for qwen, ga := range map[string]string{"response.audio.delta": "response.output_audio.delta", "response.text.delta": "response.output_audio_transcript.delta", "response.audio_transcript.delta": "response.output_audio_transcript.delta"} {
		wsSend(t, up, qwenMessage{"type": qwen, "response_id": "r", "item_id": "i", "delta": "data"})
		if got := wsRead(t, c, ga); got["response_id"] != "r" || got["item_id"] != "i" || got["delta"] != "data" {
			t.Fatal(got)
		}
	}
	for _, name := range []string{"inspect", "background_agent", "background_agent"} {
		wsSend(t, up, qwenMessage{"type": "response.function_call_arguments.done", "name": name, "call_id": "call", "arguments": "{}", "item_id": "tool"})
	}
	item := wsRead(t, c, "conversation.item.done")["item"].(map[string]any)
	if item["type"] != "function_call" || item["id"] != "tool" || item["status"] != "completed" || item["name"] != "background_agent" || item["call_id"] != "call" || item["arguments"] != "{}" {
		t.Fatal(item)
	}
	for range 2 {
		wsSend(t, up, qwenMessage{"type": "response.done", "response": qwenMessage{"id": "r"}})
	}
	wsSend(t, up, qwenMessage{"type": "input_audio_buffer.speech_started"})
	wsRead(t, c, "response.done")
	wsRead(t, c, "input_audio_buffer.speech_started")
}

func TestOpenAIBudgetAndCanceledSettlement(t *testing.T) {
	s, _ := testServer(t)
	sessions := mockRealtime(t, s, false)
	cfg, _ := s.db.Realtime()
	hold := pricing.RealtimePricing(cfg.Model, "dashscope.aliyuncs.com").HoldMicros()
	cfg.DailyBudgetMicros = hold + 1
	cfg.AllowInvited = true
	if err := s.db.PutRealtime(cfg); err != nil {
		t.Fatal(err)
	}
	c, mock := openAIClient(t, s, sessions, qwenMessage{"turn_detection": nil})
	up := mock.conn
	create := func(id string) {
		wsSend(t, c, qwenMessage{"type": "response.create"})
		wsRead(t, up, "response.create")
		wsSend(t, up, qwenMessage{"type": "response.created", "response": qwenMessage{"id": id}})
		wsRead(t, c, "response.created")
	}
	denied := func() {
		wsSend(t, c, qwenMessage{"type": "response.create"})
		if wsRead(t, c, "error")["error"].(map[string]any)["code"] != "budget_exceeded" {
			t.Fatal("wrong denial")
		}
		wsSend(t, c, qwenMessage{"type": "input_audio_buffer.commit"})
		wsRead(t, up, "input_audio_buffer.commit")
	}
	create("one")
	denied()
	legacy := connectRealtime(t, s, realtimeLease(t, s, "user"))
	wsRead(t, legacy, "ready")
	other := (<-sessions).conn
	defer other.Close()
	wsSend(t, legacy, qwenMessage{"type": "text", "text": "hello"})
	if wsRead(t, legacy, "error")["code"] != "budget_exceeded" {
		t.Fatal("legacy budget bypass")
	}
	wsSend(t, legacy, qwenMessage{"type": "audio", "pcm16_b64": "YWE="})
	if wsRead(t, legacy, "error")["code"] != "budget_exceeded" {
		t.Fatal("VAD budget bypass")
	}
	wsSend(t, c, qwenMessage{"type": "response.cancel"})
	wsRead(t, up, "response.cancel")
	wsSend(t, up, qwenMessage{"type": "response.audio.delta", "response_id": "one", "delta": "late"})
	for range 2 {
		wsSend(t, up, qwenMessage{"type": "response.done", "response": qwenMessage{"id": "one", "usage": qwenMessage{"input_tokens": 1, "output_tokens": 0}}})
	}
	if wsRead(t, c, "response.done")["response"].(map[string]any)["status"] != "cancelled" {
		t.Fatal("cancel status")
	}
	create("two") // Requires the canceled hold to have been settled exactly once at one micro.
	wsSend(t, up, qwenMessage{"type": "response.done", "response": qwenMessage{"id": "two"}})
	wsRead(t, c, "response.done")
	denied()
}

func TestOpenAIBudgetChangesDuringSession(t *testing.T) {
	s, _ := testServer(t)
	sessions := mockRealtime(t, s, false)
	cfg, _ := s.db.Realtime()
	cfg.DailyBudgetMicros = -1
	if err := s.db.PutRealtime(cfg); err != nil {
		t.Fatal(err)
	}
	c, mock := openAIClient(t, s, sessions, qwenMessage{})
	wsSend(t, c, qwenMessage{"type": "response.create"})
	wsRead(t, mock.conn, "response.create")
	cfg.DailyBudgetMicros = 1
	if err := s.db.PutRealtime(cfg); err != nil {
		t.Fatal(err)
	}
	wsSend(t, c, qwenMessage{"type": "response.create"})
	if wsRead(t, c, "error")["error"].(map[string]any)["code"] != "budget_exceeded" {
		t.Fatal("ignored budget change")
	}
	wsSend(t, c, qwenMessage{"type": "response.cancel"})
	wsRead(t, mock.conn, "response.cancel")
	wsSend(t, mock.conn, qwenMessage{"type": "response.created", "response": qwenMessage{"id": "delayed"}})
	wsSend(t, mock.conn, qwenMessage{"type": "response.audio.delta", "response_id": "delayed", "delta": "late"})
	wsSend(t, mock.conn, qwenMessage{"type": "response.done", "response": qwenMessage{"id": "delayed"}})
	wsRead(t, c, "response.created")
	wsRead(t, c, "response.done")
}

func TestOpenAISecretRedaction(t *testing.T) {
	var logs bytes.Buffer
	original := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(original)
	for _, event := range []qwenMessage{
		{"type": "error", "error": qwenMessage{"type": realtimeSecret, "code": realtimeSecret, "message": "Bearer " + realtimeSecret}},
		{"type": "response.audio.delta", "item_id": realtimeSecret, "delta": "safe"},
		{"type": "response.text.delta", "delta": realtimeSecret},
	} {
		s, _ := testServer(t)
		sessions := mockRealtime(t, s, false)
		c, mock := openAIClient(t, s, sessions, qwenMessage{})
		wsSend(t, mock.conn, event)
		if wsRead(t, c, "error")["error"].(map[string]any)["code"] != "provider_error" {
			t.Fatal("unsafe error")
		}
	}
	log.SetOutput(original)
	if !strings.Contains(logs.String(), "[redacted]") || strings.Contains(logs.String(), realtimeSecret) {
		t.Fatal("log redaction")
	}
}
