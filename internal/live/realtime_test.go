package live

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
)

type accessibleDesktop struct {
	*desktopStub
	tree contract.DesktopA11yTree
}

func (d *accessibleDesktop) InspectA11y(context.Context) (contract.DesktopA11yTree, error) {
	return d.tree, nil
}

type voiceFixture struct {
	*fixture
	browser, up *websocket.Conn
	links       chan *websocket.Conn
	frames      chan contract.RealtimeClientFrame
	hash        atomic.Value
	jobs        chan BackgroundJobEvent
	vision      chan string
	release     chan struct{}
}

func (f *voiceFixture) Start(ctx context.Context, prompt string) (BackgroundJob, error) {
	return BackgroundJob{ID: "root-job", Status: "started"}, ctx.Err()
}

func (f *voiceFixture) Watch(ctx context.Context, id string) (<-chan BackgroundJobEvent, error) {
	return f.jobs, ctx.Err()
}

func newVoice(t *testing.T, available bool) *voiceFixture {
	t.Helper()
	f := &voiceFixture{fixture: &fixture{
		desktopStub: &desktopStub{actions: make(chan contract.DesktopAction, 32), resets: make(chan int64, 32)},
		gatewayStub: &gatewayStub{issued: make(chan contract.LeaseRequest, 32), revoked: make(chan string, 32)}, done: make(chan struct{}, 1)},
		links: make(chan *websocket.Conn, 4), frames: make(chan contract.RealtimeClientFrame, 64), jobs: make(chan BackgroundJobEvent, 1), vision: make(chan string, 4), release: make(chan struct{})}
	f.hash.Store("one")
	f.desktopStub.hash = func(int64) string { return f.hash.Load().(string) }
	desktop := &accessibleDesktop{f.desktopStub, contract.DesktopA11yTree{Available: available,
		Window: &contract.DesktopA11yWindow{App: "Thunar", Title: "Documents"},
		Elements: []contract.DesktopA11yElement{
			{ID: "a1", Role: "button", Name: "Reload", CX: 288, CY: 41, Value: "private-value"},
			{ID: "a2", Role: "entry", Name: "private-name", Sensitive: true, Value: "private-password"},
			{ID: "a3", Role: "password text", Name: "private-password"},
		}}}
	endpoint := proxy(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/realtime/session" {
			body, _ := io.ReadAll(req.Body)
			f.vision <- string(body)
			select {
			case <-req.Context().Done():
				return
			case <-f.release:
				tool(w, `{"actions":[{"action":"done","label":"完成"}],"done":true}`)
			}
			return
		}
		if req.Header.Get("Authorization") != "Bearer ticket-" {
			t.Error("invalid realtime authorization")
		}
		upgrader := websocket.Upgrader{}
		c, err := upgrader.Upgrade(w, req, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		var setup contract.RealtimeClientFrame
		if c.ReadJSON(&setup) != nil || setup.Type != "setup" || setup.Instructions == "" {
			t.Error("missing setup")
			return
		}
		var names []string
		for _, tool := range setup.Tools {
			if tool.Type != "function" || !json.Valid(tool.Parameters) {
				t.Error("invalid tool")
			}
			names = append(names, tool.Name)
		}
		if !slices.Equal(names, []string{"inspect_screen", "open_app", "desktop_act", "annotate_screen", "delegate_background_task"}) {
			t.Errorf("tools %v", names)
		}
		if c.WriteJSON(contract.RealtimeServerFrame{Type: "ready", IdleTimeoutSeconds: 2, ImageMinIntervalMS: 100}) != nil {
			return
		}
		f.links <- c
		for {
			var frame contract.RealtimeClientFrame
			if c.ReadJSON(&frame) != nil {
				return
			}
			f.frames <- frame
		}
	})
	hub := NewHub(Config{ProxyURL: endpoint})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		up := websocket.Upgrader{}
		c, err := up.Upgrade(w, req, nil)
		if err != nil {
			t.Error(err)
			return
		}
		hub.Serve(req.Context(), c, desktop, User{ID: "alice", Role: "admin", Gateway: f.gatewayStub, RealtimeEnabled: true, BackgroundJobs: f}, nil)
		f.done <- struct{}{}
	}))
	t.Cleanup(server.Close)
	f.url = "ws" + strings.TrimPrefix(server.URL, "http")
	f.browser = f.dial(t)
	f.ready(t)
	return f
}

func (f *voiceFixture) ready(t *testing.T) {
	t.Helper()
	f.up = receive(t, f.links)
	lease := receive(t, f.issued)
	if !slices.Equal(lease.Scopes, []contract.LeaseScope{contract.ScopeGatewayRealtime}) || lease.RootTurnID != lease.TurnID || lease.UserID != "alice" {
		t.Fatalf("wrong lease %+v", lease)
	}
	ev := readUntil(t, f.browser, "state")
	if ev.State != contract.LiveIdle || ev.RealtimeActive == nil || !*ev.RealtimeActive || ev.ListenState == "" {
		t.Fatalf("invalid ready %+v", ev)
	}
}

func (f *voiceFixture) frame(t *testing.T, kind string) contract.RealtimeClientFrame {
	t.Helper()
	got := receive(t, f.frames)
	if got.Type != kind {
		t.Fatalf("wanted %s, got %s", kind, got.Type)
	}
	return got
}

func (f *voiceFixture) push(t *testing.T, v contract.RealtimeServerFrame) {
	t.Helper()
	if err := f.up.WriteJSON(v); err != nil {
		t.Fatal(err)
	}
}

func (f *voiceFixture) call(t *testing.T, name, args string) {
	t.Helper()
	f.push(t, contract.RealtimeServerFrame{Type: "tool_call", Name: name, Arguments: args, CallID: "id-" + name})
}

func (f *voiceFixture) pcm(t *testing.T) {
	t.Helper()
	data := []byte{1, 2, 3, 4}
	if err := f.browser.WriteMessage(websocket.BinaryMessage, data); err != nil {
		t.Fatal(err)
	}
	if f.frame(t, "audio").PCM16B64 != base64.StdEncoding.EncodeToString(data) {
		t.Fatal("PCM not preserved")
	}
}

func TestRealtimeAudioAndCancellation(t *testing.T) {
	f := newVoice(t, true)
	send(t, f.browser, "audio_start", "")
	f.pcm(t)
	send(t, f.browser, "audio_commit", "")
	f.frame(t, "commit")
	speak := func(gen uint64) {
		f.push(t, contract.RealtimeServerFrame{Type: "audio_delta", PCM16B64: "AQI=", SampleRate: 24000, Generation: gen})
		readUntil(t, f.browser, "speaking")
		if got := readUntil(t, f.browser, "audio"); got.AudioPCM16B64 != "AQI=" || got.Generation != gen || got.SampleRate != 24000 {
			t.Fatalf("audio %+v", got)
		}
	}
	speak(1)
	for i, reason := range []string{"speech_started", "barge_in", "stop", "esc"} {
		gen := uint64(i + 1)
		if reason == "speech_started" {
			f.push(t, contract.RealtimeServerFrame{Type: reason})
		} else {
			send(t, f.browser, "interrupt", reason)
		}
		f.frame(t, "cancel")
		if got := readUntil(t, f.browser, "audio_clear"); got.Generation != gen+1 {
			t.Fatalf("clear %+v", got)
		}
		f.push(t, contract.RealtimeServerFrame{Type: "audio_delta", PCM16B64: "AgM=", Generation: gen})
		f.push(t, contract.RealtimeServerFrame{Type: "response_done", Generation: gen})
		speak(gen + 1)
	}
	f.push(t, contract.RealtimeServerFrame{Type: "response_done", Generation: 5})
	if got := readUntil(t, f.browser, "audio"); !got.Done || got.Generation != 5 {
		t.Fatalf("done %+v", got)
	}
	readUntil(t, f.browser, "idle")
}

func TestRealtimeImages(t *testing.T) {
	f := newVoice(t, true)
	time.Sleep(120 * time.Millisecond)
	if f.captures.Load() != 0 {
		t.Fatal("idle capture")
	}
	inspect := func() {
		f.call(t, "inspect_screen", "{}")
		out := f.frame(t, "tool_result").Output
		if strings.Contains(out, "private") || !strings.Contains(out, "Thunar") || !strings.Contains(out, "Reload") {
			t.Fatal("unsafe or missing inspection")
		}
	}
	inspect() // no audio yet
	f.pcm(t)
	f.push(t, contract.RealtimeServerFrame{Type: "speech_started"})
	if f.frame(t, "image").JPEGB64 == "" {
		t.Fatal("empty JPEG")
	}
	f.hash.Store("two")
	f.push(t, contract.RealtimeServerFrame{Type: "speech_started"})
	inspect() // changed but in cooldown
	f.hash.Store("one")
	time.Sleep(120 * time.Millisecond)
	inspect() // identical to previous send
	f.hash.Store("three")
	f.push(t, contract.RealtimeServerFrame{Type: "speech_started"})
	f.frame(t, "image")
	send(t, f.browser, "audio_commit", "")
	f.frame(t, "commit")
	time.Sleep(120 * time.Millisecond)
	f.hash.Store("four")
	inspect() // commit resets audio-before-image
}

func TestRealtimeDesktopTracksAndAccessibility(t *testing.T) {
	for _, available := range []bool{true, false} {
		t.Run(map[bool]string{true: "accessible", false: "pixels"}[available], func(t *testing.T) {
			f := newVoice(t, available)
			start := time.Now()
			f.call(t, "desktop_act", `{"goal":"find a report"}`)
			reply := f.frame(t, "tool_result")
			if time.Since(start) >= 500*time.Millisecond || !strings.Contains(reply.Output, "started") {
				t.Fatal("blocking action")
			}
			prompt := receive(t, f.vision)
			if strings.Contains(prompt, "private") || strings.Contains(prompt, "Thunar") != available || strings.Contains(prompt, "Reload") != available || strings.Contains(prompt, "AT-SPI2") != available {
				t.Fatal("bad AT-SPI2 prompt")
			}
			f.pcm(t)
			if available {
				send(t, f.browser, "interrupt", "human_input")
				readUntil(t, f.browser, "paused")
				receive(t, f.revoked)
				f.pcm(t)
				send(t, f.browser, "utterance", "still here")
				if f.frame(t, "text").Text != "still here" {
					t.Fatal("voice interrupted")
				}
			} else {
				close(f.release)
				f.frame(t, "image")
				if !strings.Contains(f.frame(t, "text").Text, "done") {
					t.Fatal("missing desktop result")
				}
			}
		})
	}
}

func TestRealtimeBackgroundAndAnnotations(t *testing.T) {
	f := newVoice(t, true)
	f.call(t, "delegate_background_task", `{"prompt":"analyze the report"}`)
	result := f.frame(t, "tool_result")
	if !strings.Contains(result.Output, "root-job") || !strings.Contains(result.Output, "started") {
		t.Fatal("missing job")
	}
	send(t, f.browser, "interrupt", "barge_in")
	f.frame(t, "cancel")
	readUntil(t, f.browser, "audio_clear")
	send(t, f.browser, "interrupt", "stop")
	f.frame(t, "cancel")
	readUntil(t, f.browser, "paused")
	f.jobs <- BackgroundJobEvent{JobID: "root-job", Status: "done", Summary: "已完成报告\nBearer private"}
	notice := readUntil(t, f.browser, "notice")
	if !notice.Done || !strings.Contains(notice.Text, "后台任务完成了：已完成报告") || strings.Contains(notice.Text, "private") || f.frame(t, "text").Text != notice.Text {
		t.Fatalf("job update %+v", notice)
	}
	f.call(t, "annotate_screen", `{"items":[{"kind":"box","box":[100,200,300,400]}],"reply":"hello"}`)
	f.frame(t, "tool_result")
	if got := readUntil(t, f.browser, "canvas"); len(got.Items) != 1 || got.Items[0].Box[2] != 300 {
		t.Fatal("bad canvas")
	}
	if got := readUntil(t, f.browser, "reply"); got.Text != "hello" {
		t.Fatal("bad reply")
	}
}

func TestRealtimeOpenApp(t *testing.T) {
	f := newVoice(t, true)
	for _, bad := range []string{"javascript:alert(1)", "file:///tmp", "https://user:pass@example.org", "http:bad"} {
		if launchActions("browser", bad, "") != nil {
			t.Fatal("unsafe address accepted")
		}
	}
	f.call(t, "open_app", `{"app":"browser","url":"https://example.org"}`)
	if !strings.Contains(f.frame(t, "tool_result").Output, "started") {
		t.Fatal("open_app rejected")
	}
	for _, kind := range []contract.DesktopActionKind{contract.DesktopOpenApp, contract.DesktopPressKey, contract.DesktopTypeText, contract.DesktopPressKey} {
		a := receive(t, f.actions)
		if a.Kind != kind || kind == contract.DesktopTypeText && a.Text != "https://example.org" {
			t.Fatalf("unexpected navigation %+v", a)
		}
	}
	f.frame(t, "text")
}

func TestRealtimeIdleReconnect(t *testing.T) {
	f := newVoice(t, true)
	f.push(t, contract.RealtimeServerFrame{Type: "error", Code: "idle_timeout", Message: "Bearer private"})
	receive(t, f.revoked)
	send(t, f.browser, "utterance", "hello")
	f.ready(t)
	if f.frame(t, "text").Text != "hello" {
		t.Fatal("lost wake-up")
	}
	f.up.Close()
	receive(t, f.revoked)
	if err := f.browser.WriteMessage(websocket.BinaryMessage, []byte{1, 2}); err != nil {
		t.Fatal(err)
	}
	f.ready(t)
	f.frame(t, "audio")
}

func TestRunnerInspectA11y(t *testing.T) {
	var fail atomic.Bool
	endpoint := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/desktop/a11y" || r.Header.Get("Authorization") != "Bearer runner" {
			t.Error("wrong runner request")
		}
		if fail.Load() {
			http.Error(w, "private", 500)
			return
		}
		io.WriteString(w, `{"available":true}`)
	})
	client := control.NewRunnerClient(endpoint, "runner")
	for _, bad := range []bool{false, true} {
		fail.Store(bad)
		tree, err := client.InspectA11y(t.Context())
		if err != nil || tree.Available == bad {
			t.Fatal("incorrect availability")
		}
	}
}

func TestRealtimeStartupFallback(t *testing.T) {
	endpoint := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Bearer private", http.StatusForbidden)
	})
	hub := NewHub(Config{ProxyURL: endpoint})
	f := &fixture{desktopStub: &desktopStub{actions: make(chan contract.DesktopAction, 8), resets: make(chan int64, 8)}, gatewayStub: &gatewayStub{issued: make(chan contract.LeaseRequest, 8), revoked: make(chan string, 8)}, done: make(chan struct{}, 1)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up := websocket.Upgrader{}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		hub.Serve(r.Context(), c, f.desktopStub, User{ID: "alice", Gateway: f.gatewayStub, RealtimeEnabled: true}, nil)
		f.done <- struct{}{}
	}))
	t.Cleanup(server.Close)
	f.url = "ws" + strings.TrimPrefix(server.URL, "http")
	client := f.dial(t)
	if ev := readUntil(t, client, "state"); ev.RealtimeActive != nil || ev.ListenState != "unavailable" {
		t.Fatal("did not fall back to local listener")
	}
	lease := receive(t, f.issued)
	if receive(t, f.revoked) != lease.TurnID {
		t.Fatal("failed handshake leaked lease")
	}
	send(t, client, "utterance", "open terminal")
	if action := receive(t, f.actions); action.App != "terminal" {
		t.Fatal("lost legacy desktop handling")
	}
}

func TestRealtimeIdleTimerAndTranscripts(t *testing.T) {
	f := newVoice(t, true)
	receive(t, f.revoked)
	if f.captures.Load() != 0 {
		t.Fatal("periodic capture while idle")
	}
	if err := f.browser.WriteJSON(contract.LiveClientEvent{Type: "audio_start", Mode: "single", UtteranceID: "u"}); err != nil {
		t.Fatal(err)
	}
	f.ready(t)
	f.pcm(t)
	send(t, f.browser, "audio_commit", "")
	f.frame(t, "commit")
	f.push(t, contract.RealtimeServerFrame{Type: "user_transcript", Text: "hello", Final: true})
	if ev := readUntil(t, f.browser, "transcript"); ev.UtteranceID != "u" || !ev.Final || ev.Text != "hello" {
		t.Fatal("lost final transcript")
	}
	f.push(t, contract.RealtimeServerFrame{Type: "text_delta", Generation: 1, Text: "Bea"})
	f.push(t, contract.RealtimeServerFrame{Type: "text_delta", Generation: 1, Text: "rer private"})
	f.push(t, contract.RealtimeServerFrame{Type: "response_done", Generation: 1})
	if ev := readUntil(t, f.browser, "notice"); ev.Text != "[redacted]" {
		t.Fatal("unsanitized text delta")
	}
}
