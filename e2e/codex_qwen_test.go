package e2e_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
	"github.com/jiwei-dot/yumibot/internal/gateway/ledger"
	"github.com/jiwei-dot/yumibot/internal/gateway/netguard"
	"github.com/jiwei-dot/yumibot/internal/gateway/oauth"
	"github.com/jiwei-dot/yumibot/internal/gateway/pool"
	"github.com/jiwei-dot/yumibot/internal/gateway/pricing"
	"github.com/jiwei-dot/yumibot/internal/gateway/proxy"
	gwstore "github.com/jiwei-dot/yumibot/internal/gateway/store"
	"github.com/jiwei-dot/yumibot/internal/live"
	"github.com/jiwei-dot/yumibot/internal/store"
)

type wire = map[string]any

type localQwen struct {
	*netguard.Guard
	addr string
}

func (q localQwen) DialWSS(ctx context.Context, _ string, h http.Header) (*websocket.Conn, error) {
	c, _, err := new(websocket.Dialer).DialContext(ctx, "ws"+strings.TrimPrefix(q.addr, "http"), h)
	return c, err
}

type voiceDesktop struct {
	contract.LiveCodexRunner
	clicks, resets atomic.Int32
	blocked        atomic.Bool
}

func (d *voiceDesktop) KillTree(ctx context.Context, id string) error {
	if killer, ok := d.LiveCodexRunner.(contract.TurnRunnerClient); ok {
		return killer.KillTree(ctx, id)
	}
	return nil
}

func (d *voiceDesktop) CaptureDesktop(context.Context, int) (contract.DesktopFrame, error) {
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	var buf bytes.Buffer
	err := jpeg.Encode(&buf, img, nil)
	return contract.DesktopFrame{ImageJPEG: buf.Bytes(), Width: 100, Height: 100, SourceWidth: 100, SourceHeight: 100, ScreenEpoch: 1, FrameHash: "frame"}, err
}
func (d *voiceDesktop) InspectA11y(context.Context) (contract.DesktopA11yTree, error) {
	return contract.DesktopA11yTree{Available: true, Elements: []contract.DesktopA11yElement{{Sensitive: true, Focused: d.blocked.Load(), Bounds: [4]int{10, 10, 30, 30}}}}, nil
}
func (d *voiceDesktop) PerformDesktopAction(context.Context, contract.DesktopAction) (contract.DesktopActionResult, error) {
	d.clicks.Add(1)
	return contract.DesktopActionResult{Applied: true}, nil
}
func (d *voiceDesktop) ResetDesktopControl(context.Context, int64) error { d.resets.Add(1); return nil }

type voiceRig struct {
	browser, asr *websocket.Conn
	qwen         chan *websocket.Conn
	gateway      contract.GatewayControlClient
	db           *gwstore.Store
	desktop      *voiceDesktop
	done         chan struct{}
	tokens       chan string
	upstream     sync.WaitGroup
}

func take[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(12 * time.Second):
		t.Fatal("timed out waiting for fixture")
		panic("unreachable")
	}
}

func newVoiceRig(t *testing.T, runner contract.LiveCodexRunner, responses string) *voiceRig {
	t.Helper()
	v := &voiceRig{tokens: make(chan string, 8), qwen: make(chan *websocket.Conn, 8), desktop: &voiceDesktop{LiveCodexRunner: runner}, done: make(chan struct{})}
	up := websocket.Upgrader{}
	asr := make(chan *websocket.Conn, 1)
	asrURL := listen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err == nil {
			c.WriteJSON(wire{"type": "capabilities", "gate_v1": true, "speaker_available": true})
			asr <- c
		}
	}))
	qwen := listen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err == nil {
			c.WriteJSON(wire{"type": "session.created", "session": wire{"id": "sess_test"}})
			v.qwen <- c
		}
	}))
	db, err := gwstore.Open(filepath.Join(t.TempDir(), "gateway.db"), make([]byte, 32))
	check(t, err)
	t.Cleanup(func() { db.Close() })
	v.db = db
	cfg := contract.RealtimeSettings{RealtimeConfig: contract.DefaultRealtimeConfig(), APIKey: "test-qwen-key"}
	cfg.Enabled = true
	check(t, db.PutRealtime(cfg))
	g := proxy.New(db, ledger.New(db), pool.New(db), oauth.New(db, nil), localQwen{netguard.New(), qwen})
	v.gateway = control.NewGatewayClient(listen(t, g.Control(secret)), secret)
	t.Cleanup(v.upstream.Wait)
	c3 := listen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.upstream.Add(1)
		defer v.upstream.Done()
		if r.URL.Path != "/realtime/openai" {
			t.Error("wrong realtime endpoint")
		}
		v.tokens <- strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		g.ServeHTTP(w, r)
	}))
	users, err := store.Open(":memory:")
	check(t, err)
	t.Cleanup(func() { users.Close() })
	u, err := users.CreateUser(t.Context(), "voice@example.com", "voice", []byte("hash"))
	check(t, err)
	mux := http.NewServeMux()
	delegate := listen(t, mux)
	h := live.NewHub(live.Config{ASRURL: asrURL, ProxyURL: c3, GatewayURL: responses, DelegateURL: delegate, Voiceprints: users})
	mux.HandleFunc("GET /internal/live/realtime/{ticket}", h.HandleCodexRealtime)
	mux.HandleFunc("POST /internal/live/mcp", h.HandleDesktopMCP)
	addr := listen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer close(v.done)
		h.Serve(r.Context(), c, v.desktop, live.User{ID: u.ID, Role: "admin", RealtimeEnabled: true, CodexModel: "gpt-5.4", Gateway: v.gateway}, nil)
	}))
	v.browser, _, err = new(websocket.Dialer).Dial("ws"+strings.TrimPrefix(addr, "http"), nil)
	check(t, err)

	v.asr = take(t, asr)
	t.Cleanup(func() { v.browser.Close(); take(t, v.done); v.asr.Close() })
	ev := readVoice(t, v.browser, "state")
	if ev["realtime_active"] != true {
		t.Fatal("not parked in realtime mode")
	}
	readVoice(t, v.browser, "voiceprint")
	return v
}

func readVoice(t *testing.T, c *websocket.Conn, kind string) wire {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	var m wire
	check(t, c.ReadJSON(&m))
	if kind != "" && m["type"] != kind {
		t.Fatalf("want %s, got %v", kind, m["type"])
	}
	return m
}

func (v *voiceRig) start(t *testing.T, pcm []byte) {
	t.Helper()
	check(t, v.browser.WriteJSON(wire{"type": "audio_start", "mode": "continuous", "utterance_id": "mic", "sample_rate": 16000}))
	readVoice(t, v.asr, "start")
	v.pcm(t, pcm)
}
func (v *voiceRig) pcm(t *testing.T, pcm []byte) {
	t.Helper()
	check(t, v.browser.WriteMessage(websocket.BinaryMessage, pcm))
	v.asr.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, data, err := v.asr.ReadMessage()
	check(t, err)
	if !bytes.Equal(pcm, data) {
		t.Fatal("ASR PCM mismatch")
	}
}
func (v *voiceRig) gate(t *testing.T, state string, id, start, end int) {
	t.Helper()
	check(t, v.asr.WriteJSON(wire{"type": "speech_gate", "state": state, "utterance_id": "mic", "segment_id": id, "start_sample": start, "through_sample": end, "end_sample": end}))
}
func (v *voiceRig) session(t *testing.T) *websocket.Conn {
	t.Helper()
	q := take(t, v.qwen)
	t.Cleanup(func() { q.Close() })
	session := readVoice(t, q, "session.update")["session"].(wire)
	if td, ok := session["turn_detection"]; !ok || td != nil {
		t.Fatal("server VAD still active")
	}
	tools, _ := json.Marshal(session["tools"])
	if !bytes.Contains(tools, []byte("background_agent")) || !bytes.Contains(tools, []byte("remain_silent")) || session["instructions"] == nil {
		t.Fatal("Codex setup lost instructions or tools")
	}
	check(t, q.WriteJSON(wire{"type": "session.updated", "session": wire{"id": "sess_test"}}))
	return q
}

func realVoiceRunner(t *testing.T) (*control.RunnerClient, string) {
	t.Helper()
	dir := t.TempDir()
	binary := filepath.Join(dir, "turn-runner")
	build := exec.Command("go", "build", "-o", binary, "../cmd/turn-runner")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build runner %s: %v", out, err)
	}
	path, err := exec.LookPath("codex")
	check(t, err)
	path, err = filepath.EvalSymlinks(path)
	check(t, err)
	if strings.HasSuffix(path, ".js") {
		matches, err := filepath.Glob(filepath.Join(filepath.Dir(path), "../node_modules/@openai/codex-*/vendor/*/bin/codex"))
		check(t, err)
		if len(matches) != 1 {
			t.Fatal("native codex binary missing")
		}
		path = matches[0]
	}
	version, err := exec.Command(path, "--version").Output()
	check(t, err)
	if strings.TrimSpace(string(version)) != "codex-cli 0.180.0" {
		t.Fatalf("unexpected Codex version %s", version)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	addr := listener.Addr().String()
	listener.Close()
	cmd := exec.Command(binary, "-listen", addr, "-workspace", dir)
	cmd.Env = []string{"HOME=" + dir, "PATH=" + filepath.Dir(path) + ":/usr/bin:/bin", "RUNNER_TOKEN=test-runner"}
	check(t, cmd.Start())
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	client := control.NewRunnerClient("http://"+addr, "test-runner")
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	for client.Health(ctx) != nil {
		check(t, ctx.Err())
		time.Sleep(10 * time.Millisecond)
	}
	return client, dir
}

func TestCodexQwenRealtimeRealCLI(t *testing.T) {
	if os.Getenv("W36_REAL_CODEX") != "1" {
		t.Skip("set W36_REAL_CODEX=1 for installed Codex 0.180.0")
	}
	calls := make(chan string, 4)
	responses := listen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Authorization") == "" {
			t.Error("missing authenticated Responses POST")
		}
		var in wire
		if json.NewDecoder(r.Body).Decode(&in) != nil || in["model"] != "gpt-5.4" || !strings.Contains(fmt.Sprint(in["input"]), "say finished") {
			t.Error("invalid backing request")
		}
		calls <- r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\ndata: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"message\",\"id\":\"msg_1\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"finished\"}]}}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\"}}\n\n")
	}))
	runner, home := realVoiceRunner(t)
	v := newVoiceRig(t, runner, responses)
	pcm := bytes.Repeat([]byte{1, 2}, 3200)
	v.start(t, pcm)
	v.gate(t, "candidate", 1, 0, 0)
	v.gate(t, "open", 1, 0, 1600)
	v.gate(t, "closed", 1, 0, 3200)
	q := v.session(t)
	verifySegment(t, q, pcm)
	homes, err := filepath.Glob(filepath.Join(home, ".cache", "yumibot-codex-live", "session-*"))
	check(t, err)
	if len(homes) != 1 {
		t.Fatal("missing isolated CODEX_HOME")
	}
	if _, err := os.Stat(filepath.Join(homes[0], "auth.json")); !os.IsNotExist(err) {
		t.Fatal("unexpected local auth file")
	}
	toolCall(t, q, "r1", "background_agent")
	if take(t, calls) != "/openai/v1/responses" {
		t.Fatal("incorrect Responses endpoint")
	}
	readVoice(t, q, "conversation.item.create")
	result := readVoice(t, q, "conversation.item.create")
	if result["item"].(wire)["call_id"] != "r1-call" {
		t.Fatal("missing call result")
	}
	readVoice(t, q, "response.create")
	speak(t, q)
	v.spoken(t)
	v.typeText(t, "quiet")
	readVoice(t, q, "conversation.item.create")
	readVoice(t, q, "response.create")
	toolCall(t, q, "r3", "remain_silent")
	silent := readVoice(t, q, "conversation.item.create")["item"].(wire)
	if silent["call_id"] != "r3-call" || silent["output"] != "" {
		t.Fatal("silent tool not acknowledged")
	}
	v.typeText(t, "next")
	readVoice(t, q, "conversation.item.create")
	readVoice(t, q, "response.create")
	v.browser.Close()
	take(t, v.done)
	// The C2 handler removes the directory after reaping the process group.
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(homes[0]); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("runner did not clean up Codex home")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(calls) != 0 {
		t.Fatal("unexpected second backing turn")
	}
}

func toolCall(t *testing.T, q *websocket.Conn, id, name string) {
	t.Helper()
	args := "{}"
	if name == "background_agent" {
		args = `{"prompt":"say finished"}`
	}
	check(t, q.WriteJSON(wire{"type": "response.created", "response": wire{"id": id}}))
	check(t, q.WriteJSON(wire{"type": "response.function_call_arguments.done", "response_id": id, "call_id": id + "-call", "name": name, "arguments": args}))
	check(t, q.WriteJSON(wire{"type": "response.done", "response": wire{"id": id, "status": "completed"}}))
}
func speak(t *testing.T, q *websocket.Conn) {
	t.Helper()
	check(t, q.WriteJSON(wire{"type": "response.created", "response": wire{"id": "r2"}}))
	check(t, q.WriteJSON(wire{"type": "conversation.item.input_audio_transcription.completed", "item_id": "usr", "transcript": "hello"}))
	check(t, q.WriteJSON(wire{"type": "response.audio_transcript.delta", "item_id": "it", "response_id": "r2", "delta": "finished"}))
	check(t, q.WriteJSON(wire{"type": "response.audio.delta", "item_id": "it", "response_id": "r2", "delta": "YWE="}))
	check(t, q.WriteJSON(wire{"type": "response.done", "response": wire{"id": "r2", "status": "completed"}}))
}

func (v *voiceRig) until(t *testing.T, kind string) wire {
	t.Helper()
	for {
		ev := readVoice(t, v.browser, "")
		if ev["type"] == kind {
			return ev
		}
		if ev["type"] == "audio" || ev["type"] == "error" {
			t.Fatalf("unexpected browser event while waiting for %s: %v", kind, ev["type"])
		}
	}
}
func (v *voiceRig) spoken(t *testing.T) {
	t.Helper()
	if m := v.until(t, "transcript"); m["text"] != "hello" || m["final"] != true {
		t.Fatal("lost user transcript")
	}
	audio := v.until(t, "audio")
	if audio["sample_rate"] != float64(24000) || audio["audio_pcm16_b64"] != "YWE=" {
		t.Fatal("bad spoken audio")
	}
	if done := v.until(t, "audio"); done["done"] != true || done["generation"] != audio["generation"] {
		t.Fatal("duplicate audio or missing completion")
	}
	if m := v.until(t, "notice"); m["text"] != "finished" {
		t.Fatal("missing response transcript")
	}
}
func (v *voiceRig) typeText(t *testing.T, text string) {
	t.Helper()
	check(t, v.browser.WriteJSON(wire{"type": "utterance", "text": text}))
}

func verifySegment(t *testing.T, q *websocket.Conn, want []byte) {
	t.Helper()
	var pcm []byte
	imageSeen := false
	for {
		m := readVoice(t, q, "")
		switch m["type"] {
		case "input_audio_buffer.append":
			part, err := base64.StdEncoding.DecodeString(m["audio"].(string))
			check(t, err)
			pcm = append(pcm, part...)
		case "input_image_buffer.append":
			if imageSeen || len(pcm) == 0 {
				t.Fatal("image outside audio segment")
			}
			imageSeen = true
			verifyMask(t, m)
		case "input_audio_buffer.commit":
			if !imageSeen || !bytes.Equal(pcm, want) {
				t.Fatalf("early commit or clipped audio: %d of %d bytes, image %t", len(pcm), len(want), imageSeen)
			}
			readVoice(t, q, "response.create")
			return
		default:
			t.Fatalf("unexpected event before commit: %v", m["type"])
		}
	}
}

// Script C2 and C4 independently so the test can hold the last audio frame
// past gatedClose and delay a C2 playback notification across a barge-in.
type fixtureCodex chan *fixtureStream
type fixtureStream struct {
	spec       contract.LiveCodexSpec
	sent, recv chan wire
	closed     chan struct{}
	once       sync.Once
	ws         *websocket.Conn
	child      string
}

func (f fixtureCodex) OpenLiveCodex(ctx context.Context, spec contract.LiveCodexSpec) (contract.LiveCodexStream, error) {
	s := &fixtureStream{spec: spec, sent: make(chan wire, 32), recv: make(chan wire, 32), closed: make(chan struct{})}
	f <- s
	return s, nil
}
func (s *fixtureStream) Send(data json.RawMessage) error {
	var m wire
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	select {
	case s.sent <- m:
		return nil
	case <-s.closed:
		return io.EOF
	}
}
func (s *fixtureStream) Recv() (json.RawMessage, error) {
	select {
	case m := <-s.recv:
		return json.Marshal(m)
	case <-s.closed:
		return nil, io.EOF
	}
}
func (s *fixtureStream) Close() error { s.once.Do(func() { close(s.closed) }); return nil }
func (s *fixtureStream) rpc(t *testing.T, method string) wire {
	t.Helper()
	msg := take(t, s.sent)
	if msg["method"] != method {
		t.Fatalf("want %s got %v", method, msg["method"])
	}
	result := wire{}
	if method == "thread/start" {
		result["thread"] = wire{"id": "fixture"}
	}
	if msg["id"] != nil {
		s.recv <- wire{"id": msg["id"], "result": result}
	}
	return msg["params"].(wire)
}
func (s *fixtureStream) denied(t *testing.T, bearer string) {
	t.Helper()
	c, res, err := new(websocket.Dialer).Dial(s.spec.RealtimeURL, http.Header{"Authorization": {"Bearer " + bearer}})
	if c != nil {
		c.Close()
	}
	if err == nil || res == nil || res.StatusCode != 401 {
		t.Fatal("C4 accepted invalid or spent ticket")
	}
	res.Body.Close()
}
func (f fixtureCodex) attach(t *testing.T, v *voiceRig) (*fixtureStream, *websocket.Conn) {
	t.Helper()
	s := take(t, f)
	claims, err := v.gateway.VerifyLease(t.Context(), s.spec.ProxyLease, contract.ScopeGatewayProxy)
	check(t, err)
	if claims.Engine != contract.EngineCodex || claims.Model != "gpt-5.4" || claims.TurnID != s.spec.RootTurnID || len(claims.Scopes) != 1 {
		t.Fatal("incorrect root lease")
	}
	s.rpc(t, "initialize")
	s.rpc(t, "initialized")
	s.rpc(t, "thread/start")
	if p := s.rpc(t, "thread/realtime/start"); p["includeStartupContext"] != false || p["version"] != "v2" {
		t.Fatal("unbounded startup")
	}
	s.denied(t, "bad-lease")
	s.ws, _, err = new(websocket.Dialer).Dial(s.spec.RealtimeURL, http.Header{"Authorization": {"Bearer " + s.spec.ProxyLease}})
	check(t, err)
	t.Cleanup(func() { s.ws.Close() })
	s.denied(t, s.spec.ProxyLease)
	readVoice(t, s.ws, "session.created")
	s.child = take(t, v.tokens)
	child, err := v.gateway.VerifyLease(t.Context(), s.child, contract.ScopeGatewayRealtime)
	check(t, err)
	raw, _ := json.Marshal(s.spec)
	if bytes.Contains(raw, []byte(s.child)) || child.ParentTurnID != claims.TurnID || child.RootTurnID != claims.TurnID || len(child.Scopes) != 1 {
		t.Fatal("invalid child lease or leaked to C2")
	}
	check(t, s.ws.WriteJSON(wire{"type": "session.update", "session": wire{"instructions": "test", "tools": []wire{{"name": "background_agent"}, {"name": "remain_silent"}}, "audio": wire{"input": wire{"turn_detection": wire{"type": "server_vad"}}}}}))
	q := v.session(t)
	readVoice(t, s.ws, "session.updated")
	return s, q
}
func (s *fixtureStream) text(t *testing.T, q *websocket.Conn) {
	t.Helper()
	p := s.rpc(t, "thread/realtime/appendText")
	check(t, s.ws.WriteJSON(wire{"type": "conversation.item.create", "item": wire{"type": "message", "role": "user", "content": []wire{{"type": "input_text", "text": p["text"]}}}}))
	readVoice(t, q, "conversation.item.create")
}
func (s *fixtureStream) mcp(t *testing.T, token, name string, args wire, status int) wire {
	t.Helper()
	data, _ := json.Marshal(wire{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": wire{"name": name, "arguments": args}})
	req, err := http.NewRequestWithContext(t.Context(), "POST", s.spec.MCPURL, bytes.NewReader(data))
	check(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	check(t, err)
	defer res.Body.Close()
	if res.StatusCode != status {
		t.Fatalf("MCP status %d", res.StatusCode)
	}
	if status != 200 {
		return nil
	}
	var out wire
	check(t, json.NewDecoder(res.Body).Decode(&out))
	return out["result"].(wire)["structuredContent"].(wire)
}
func (s *fixtureStream) revoked(t *testing.T, v *voiceRig) {
	t.Helper()
	take(t, s.closed)
	s.denied(t, s.spec.ProxyLease)
	s.mcp(t, s.spec.MCPToken, "desktop_inspect", wire{}, 401)
	for token, scope := range map[string]contract.LeaseScope{s.spec.ProxyLease: contract.ScopeGatewayProxy, s.child: contract.ScopeGatewayRealtime} {
		deadline := time.Now().Add(3 * time.Second)
		for {
			if _, err := v.gateway.VerifyLease(t.Context(), token, scope); err != nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("lease still active")
			}
			time.Sleep(time.Millisecond)
		}
	}
}

func TestCodexQwenRealtime(t *testing.T) {
	runner := make(fixtureCodex, 8)
	v := newVoiceRig(t, runner, "")
	silence := make([]byte, 16000*2)
	v.start(t, silence)
	for i := 1; i < 60; i++ {
		v.pcm(t, silence)
	}
	offset := 60 * 16000
	v.pcm(t, bytes.Repeat([]byte{2, 3}, 800))
	v.gate(t, "candidate", 1, offset, 0)
	v.until(t, "audio_duck")
	v.gate(t, "rejected", 1, offset, 0)
	v.until(t, "audio_resume")
	offset += 800
	check(t, v.browser.WriteJSON(wire{"type": "voiceprint_enroll"}))
	readVoice(t, v.asr, "enroll_speaker")
	v.pcm(t, bytes.Repeat([]byte{4, 5}, 1600))
	v.gate(t, "candidate", 2, offset, 0)
	v.gate(t, "open", 2, offset, offset+1600)
	embedding := make([]float32, 512)
	embedding[0] = 1
	check(t, v.asr.WriteJSON(wire{"type": "speaker_enrolled", "ok": true, "embedding": embedding}))
	readVoice(t, v.asr, "set_speaker")
	offset += 1600
	pcm := append(bytes.Repeat([]byte{1, 7}, 1600), bytes.Repeat([]byte{2, 9}, 1600)...)
	v.pcm(t, pcm)
	v.gate(t, "candidate", 3, offset, 0)
	v.until(t, "audio_duck")
	if len(runner) != 0 || len(v.tokens) != 0 || len(v.qwen) != 0 {
		t.Fatal("unverified PCM woke a remote session")
	}
	v.gate(t, "open", 3, offset, offset+1600)
	v.gate(t, "closed", 3, offset, offset+3200)
	s, q := runner.attach(t, v)
	first := s.rpc(t, "thread/realtime/appendAudio")["audio"].(wire)
	tail := s.rpc(t, "thread/realtime/appendAudio")["audio"].(wire)
	check(t, s.ws.WriteJSON(wire{"type": "input_audio_buffer.append", "audio": first["data"]}))
	// Delay the tail until the image is on the provider wire. If commit
	// overtakes either one the next read is deterministically wrong.
	got := readVoice(t, q, "input_audio_buffer.append")
	imageFrame := readVoice(t, q, "input_image_buffer.append")
	verifyMask(t, imageFrame)
	check(t, s.ws.WriteJSON(wire{"type": "input_audio_buffer.append", "audio": tail["data"]}))
	last := readVoice(t, q, "input_audio_buffer.append")
	if got["audio"] != base64.StdEncoding.EncodeToString(pcm[:3200]) || last["audio"] != base64.StdEncoding.EncodeToString(pcm[3200:]) {
		t.Fatal("pre-roll or tail mismatch")
	}
	readVoice(t, q, "input_audio_buffer.commit")
	readVoice(t, q, "response.create")

	// The fixture, like Codex, starts exactly one turn for each received
	// handoff. A duplicate call or response.create fails the next wire read.
	toolCall(t, q, "r1", "background_agent")
	readVoice(t, s.ws, "response.created")
	call := readVoice(t, s.ws, "conversation.item.done")["item"].(wire)
	if call["name"] != "background_agent" {
		t.Fatal("missing handoff")
	}
	readVoice(t, s.ws, "response.done")
	s.recv <- wire{"method": "turn/started"}
	check(t, s.ws.WriteJSON(wire{"type": "conversation.item.create", "item": wire{"type": "function_call_output", "call_id": call["call_id"], "output": "finished"}}))
	check(t, s.ws.WriteJSON(wire{"type": "response.create"}))
	s.recv <- wire{"method": "turn/completed"}
	check(t, s.ws.WriteJSON(wire{"type": "response.create"})) // duplicate must not speak twice
	readVoice(t, q, "conversation.item.create")
	readVoice(t, q, "response.create")
	speak(t, q)
	readVoice(t, s.ws, "response.created")
	user := readVoice(t, s.ws, "conversation.item.input_audio_transcription.completed")
	s.recv <- wire{"method": "thread/realtime/transcript/done", "params": wire{"role": "user", "text": user["transcript"]}}
	reply := readVoice(t, s.ws, "response.output_audio_transcript.delta")
	s.recv <- wire{"method": "thread/realtime/transcript/delta", "params": wire{"role": "assistant", "delta": reply["delta"]}}
	delta := readVoice(t, s.ws, "response.output_audio.delta")
	readVoice(t, s.ws, "response.done")
	s.recv <- wire{"method": "thread/realtime/outputAudio/delta", "params": wire{"audio": wire{"sampleRate": 24000, "data": delta["delta"]}}}
	v.spoken(t)

	v.typeText(t, "quiet")
	s.text(t, q)
	readVoice(t, q, "response.create")
	toolCall(t, q, "quiet", "remain_silent")
	readVoice(t, s.ws, "response.created")
	silent := readVoice(t, s.ws, "conversation.item.done")["item"].(wire)
	if silent["name"] != "remain_silent" {
		t.Fatal("silent tool became a handoff")
	}
	readVoice(t, s.ws, "response.done")
	check(t, s.ws.WriteJSON(wire{"type": "conversation.item.create", "item": wire{"type": "function_call_output", "call_id": silent["call_id"], "output": ""}}))
	readVoice(t, q, "conversation.item.create")
	check(t, s.ws.WriteJSON(wire{"type": "response.create"})) // silent acknowledgement cannot start a response

	s.mcp(t, s.spec.ProxyLease, "desktop_inspect", wire{}, 401)
	snap := s.mcp(t, s.spec.MCPToken, "desktop_inspect", wire{}, 200)
	check(t, v.browser.WriteJSON(wire{"type": "interrupt", "reason": "human_input"}))
	deadline := time.Now().Add(2 * time.Second)
	for v.desktop.resets.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("desktop control was not reset")
		}
		time.Sleep(time.Millisecond)
	}
	result := s.mcp(t, s.spec.MCPToken, "desktop_act", wire{"snapshot_id": snap["snapshot_id"], "action": wire{"kind": "click", "x": 800, "y": 800}}, 200)
	if result["stale"] != true || v.desktop.clicks.Load() != 0 {
		t.Fatal("MCP accepted stale coordinates")
	}

	v.typeText(t, "start talking")
	s.text(t, q)
	readVoice(t, q, "response.create")
	check(t, q.WriteJSON(wire{"type": "response.created", "response": wire{"id": "old"}}))
	check(t, q.WriteJSON(wire{"type": "response.audio.delta", "response_id": "old", "delta": "YmI="}))
	readVoice(t, s.ws, "response.created")
	old := readVoice(t, s.ws, "response.output_audio.delta")
	offset += 3200
	v.pcm(t, pcm)
	v.gate(t, "candidate", 4, offset, 0)
	v.until(t, "audio_duck")
	v.gate(t, "open", 4, offset, offset+3200)
	v.until(t, "audio_clear")
	readVoice(t, q, "response.cancel")
	s.recv <- wire{"method": "thread/realtime/outputAudio/delta", "params": wire{"audio": wire{"sampleRate": 24000, "data": old["delta"]}}}
	v.gate(t, "closed", 4, offset, offset+3200)
	audio := s.rpc(t, "thread/realtime/appendAudio")["audio"].(wire)
	check(t, s.ws.WriteJSON(wire{"type": "input_audio_buffer.append", "audio": audio["data"]}))
	readVoice(t, q, "input_audio_buffer.append")
	commit := readVoice(t, q, "")
	if commit["type"] == "input_image_buffer.append" {
		commit = readVoice(t, q, "")
	}
	if commit["type"] != "input_audio_buffer.commit" {
		t.Fatal("missing commit")
	}
	readVoice(t, q, "response.create")
	check(t, v.browser.WriteJSON(wire{"type": "reset"}))
	v.until(t, "audio_clear")
	s.revoked(t, v)

	v.typeText(t, "new session")
	next, q2 := runner.attach(t, v)
	cfg, err := v.db.Realtime()
	check(t, err)
	// The new session has room for one full hold in isolation. The
	// previous session's settled charges must still count against it.
	cfg.DailyBudgetMicros = pricing.RealtimePricing(cfg.Model, "dashscope.aliyuncs.com").HoldMicros()
	check(t, v.db.PutRealtime(cfg))
	next.text(t, q2)
	if ev := v.until(t, "error"); ev["code"] != "budget_exceeded" {
		t.Fatal("budget not enforced")
	}
	q2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := q2.ReadMessage(); err == nil {
		t.Fatal("over-budget response reached Qwen")
	}
	next.revoked(t, v)
	cfg.DailyBudgetMicros = -1
	check(t, v.db.PutRealtime(cfg))
	v.typeText(t, "disconnect")
	final, _ := runner.attach(t, v)
	v.browser.Close()
	take(t, v.done)
	final.revoked(t, v)
}

func verifyMask(t *testing.T, m wire) {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(m["image"].(string))
	check(t, err)
	img, err := jpeg.Decode(bytes.NewReader(data))
	check(t, err)
	red, _, _, _ := img.At(20, 20).RGBA()
	white, _, _, _ := img.At(80, 80).RGBA()
	if red > 4096 || white < 60000 {
		t.Fatal("sensitive area not masked")
	}
}

func TestCodexIdleWhileBacking(t *testing.T) {
	runner := make(fixtureCodex, 2)
	v := newVoiceRig(t, runner, "")
	cfg, err := v.db.Realtime()
	check(t, err)
	cfg.IdleTimeoutSeconds = 1
	check(t, v.db.PutRealtime(cfg))
	v.typeText(t, "do work")
	s, q := runner.attach(t, v)
	s.text(t, q)
	readVoice(t, q, "response.create")
	toolCall(t, q, "slow", "background_agent")
	readVoice(t, s.ws, "response.created")
	readVoice(t, s.ws, "conversation.item.done")
	readVoice(t, s.ws, "response.done")
	s.recv <- wire{"method": "turn/started"}
	deadline := time.Now().Add(4 * time.Second)
	for {
		if _, err := v.gateway.VerifyLease(t.Context(), s.child, contract.ScopeGatewayRealtime); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("idle child still authorized")
		}
		time.Sleep(20 * time.Millisecond)
	}
	_, err = v.gateway.VerifyLease(t.Context(), s.spec.ProxyLease, contract.ScopeGatewayProxy)
	check(t, err)
	select {
	case <-s.closed:
		t.Fatal("idle killed active backing turn")
	default:
	}
	s.recv <- wire{"method": "turn/completed"}
	s.revoked(t, v)
}

func TestCodexBlockedCaptureAndLostTail(t *testing.T) {
	runner := make(fixtureCodex, 1)
	v := newVoiceRig(t, runner, "")
	v.desktop.blocked.Store(true)
	v.start(t, bytes.Repeat([]byte{1, 2}, 3200))
	v.gate(t, "candidate", 1, 0, 0)
	v.gate(t, "open", 1, 0, 1600)
	v.gate(t, "closed", 1, 0, 3200)
	s, q := runner.attach(t, v)
	first := s.rpc(t, "thread/realtime/appendAudio")["audio"].(wire)
	s.rpc(t, "thread/realtime/appendAudio")
	check(t, s.ws.WriteJSON(wire{"type": "input_audio_buffer.append", "audio": first["data"]}))
	readVoice(t, q, "input_audio_buffer.append")
	// Do not return the second frame. The bounded barrier must abandon this
	// connection without uploading private pixels or committing clipped PCM.
	s.revoked(t, v)
	q.SetReadDeadline(time.Now().Add(time.Second))
	if _, _, err := q.ReadMessage(); err == nil {
		t.Fatal("blocked frame or clipped segment reached provider")
	}
}
