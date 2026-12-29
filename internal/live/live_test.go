package live

import (
	"context"
	"encoding/json"
	"fmt"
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
)

type desktopStub struct {
	captures atomic.Int64
	resets   chan int64
	actions  chan contract.DesktopAction
	stale    string
}

func (d *desktopStub) CaptureDesktop(_ context.Context, width int) (contract.DesktopFrame, error) {
	if width != 1280 {
		return contract.DesktopFrame{}, fmt.Errorf("width %d", width)
	}
	n := d.captures.Add(1)
	return contract.DesktopFrame{ScreenEpoch: n, ImageJPEG: []byte{byte(n)}, Width: width}, nil
}
func (d *desktopStub) ResetDesktopControl(_ context.Context, epoch int64) error {
	d.resets <- epoch
	return nil
}
func (d *desktopStub) PerformDesktopAction(ctx context.Context, a contract.DesktopAction) (contract.DesktopActionResult, error) {
	if ctx.Err() != nil {
		return contract.DesktopActionResult{}, ctx.Err()
	}
	d.actions <- a
	if a.ScreenEpoch == 1 && d.stale != "" {
		return contract.DesktopActionResult{Stale: true, Reason: d.stale, ScreenEpoch: 2}, nil
	}
	return contract.DesktopActionResult{Applied: true}, nil
}

type gatewayStub struct {
	contract.GatewayControlClient
	issued  chan contract.LeaseRequest
	revoked chan string
}

func (g *gatewayStub) IssueLease(_ context.Context, req contract.LeaseRequest) (contract.Lease, error) {
	g.issued <- req
	return contract.Lease{Token: "ticket-" + string(req.Engine)}, nil
}
func (g *gatewayStub) RevokeTree(ctx context.Context, id string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	g.revoked <- id
	return nil
}

type fixture struct {
	*desktopStub
	*gatewayStub
	url  string
	done chan struct{}
}

func newFixture(t *testing.T, cfg Config, stale string) *fixture {
	t.Helper()
	f := &fixture{
		desktopStub: &desktopStub{actions: make(chan contract.DesktopAction, 64), resets: make(chan int64, 64), stale: stale},
		gatewayStub: &gatewayStub{issued: make(chan contract.LeaseRequest, 64), revoked: make(chan string, 64)},
		done:        make(chan struct{}, 8),
	}
	hub := NewHub(cfg)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up := websocket.Upgrader{}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		hub.Serve(r.Context(), c, f.desktopStub, User{ID: "alice", Role: "user", Gateway: f.gatewayStub,
			PrepareLease: func(context.Context, string) (contract.UserQuota, error) { return contract.UserQuota{Revision: 9}, nil },
		}, nil)
		f.done <- struct{}{}
	}))
	t.Cleanup(server.Close)
	f.url = "ws" + strings.TrimPrefix(server.URL, "http")
	return f
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for session")
	}
	panic("unreachable")
}

func (f *fixture) dial(t *testing.T) *websocket.Conn {
	t.Helper()
	c, _, err := websocket.DefaultDialer.Dial(f.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(); receive(t, f.done) })
	return c
}

func readUntil(t *testing.T, c *websocket.Conn, kind string) contract.LiveServerEvent {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		var ev contract.LiveServerEvent
		if err := c.ReadJSON(&ev); err != nil {
			t.Fatal(err)
		}
		if ev.Type == kind || string(ev.State) == kind || ev.Kind == kind {
			return ev
		}
		if ev.Type == "error" {
			t.Fatalf("unexpected error %+v", ev)
		}
	}
}

func send(t *testing.T, c *websocket.Conn, kind, text string) {
	t.Helper()
	ev := contract.LiveClientEvent{Type: kind, Text: text}
	if kind == "interrupt" {
		ev.Reason, ev.Text = text, ""
	}
	if err := c.WriteJSON(ev); err != nil {
		t.Fatal(err)
	}
}

func proxy(t *testing.T, handler http.HandlerFunc) string {
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	return s.URL
}

func tool(w http.ResponseWriter, args string) {
	fmt.Fprintf(w, `{"content":[{"type":"tool_use","name":"desktop_step","input":%s}]}`, args)
}

func TestCommands(t *testing.T) {
	for _, tc := range []struct {
		phrases, key string
		delta        int
	}{
		{"停|停一下|停止|别动|暂停|stop|wait|hold on", "", 0},
		{"往下滚|往下滑|向下滚|向下滑|翻页|下一页|scroll down|page down", "", 5},
		{"往上滚|往上滑|向上滚|向上滑|上一页|scroll up|page up", "", -5},
		{"返回|后退|返回上一页|go back|back", "alt+Left", 0},
		{"前进|go forward", "alt+Right", 0},
		{"刷新|重新加载|refresh|reload", "F5", 0},
		{"回车|确认|按回车|press enter|enter", "Return", 0},
		{"退出|取消|按esc|escape", "Escape", 0},
		{"关闭标签|关闭当前标签|close tab", "ctrl+w", 0},
		{"新建标签|开个新标签|new tab", "ctrl+t", 0},
	} {
		for phrase := range strings.SplitSeq(tc.phrases, "|") {
			a, say, hud, ok := ParseCommand(" “" + strings.ToUpper(phrase) + "！” ")
			if !ok || say == "" || hud == "" || a.DeltaY != tc.delta ||
				tc.delta != 0 && a.Kind != contract.DesktopScroll ||
				tc.key != "" && (a.Kind != contract.DesktopPressKey || !slices.Equal(a.Keys, []string{tc.key})) ||
				tc.key == "" && tc.delta == 0 && a.Kind != "" {
				t.Errorf("%s: %+v %s %s", phrase, a, say, hud)
			}
		}
	}
	if _, _, _, ok := ParseCommand("don't close tab"); ok {
		t.Fatal("matched a fragment")
	}
}

func TestASRDownLocalAndSingleSession(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	f := newFixture(t, Config{ASRURL: down.URL, ProxyURL: down.URL}, "")
	c := f.dial(t)
	start := readUntil(t, c, "idle")
	if start.ASRAvailable == nil || *start.ASRAvailable {
		t.Fatal(start)
	}
	second := f.dial(t)
	if ev := readUntil(t, second, "error"); ev.Code != "live_busy" {
		t.Fatal(ev)
	}
	then := time.Now()
	send(t, c, "utterance", "  SCROLL DOWN! ")
	a := receive(t, f.actions)
	if time.Since(then) >= 400*time.Millisecond || a.DeltaY != 5 || a.ControlEpoch != start.ControlEpoch+1 || receive(t, f.resets) != a.ControlEpoch {
		t.Fatal(a)
	}
	readUntil(t, c, "idle")
	send(t, c, "utterance", "停一下。")
	paused := readUntil(t, c, "paused")
	if paused.ControlEpoch != a.ControlEpoch+1 || receive(t, f.resets) != paused.ControlEpoch || f.captures.Load() != 0 || len(f.issued) != 0 || len(f.actions) != 0 {
		t.Fatal("local command invoked vision or stop executed an action")
	}
}

func TestVisionPrimaryAndFallback(t *testing.T) {
	var requests atomic.Int64
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		if r.Method != "POST" || !strings.Contains(body, `"name":"desktop_step"`) {
			t.Error(body)
		}
		if n <= 2 {
			if r.URL.Path != "/deepseek/anthropic/v1/messages" || r.Header.Get("Authorization") != "Bearer ticket-dsh" ||
				!strings.Contains(body, `"thinking":{"type":"disabled"}`) || !strings.Contains(body, `"model":"deepseek-flash"`) ||
				!strings.Contains(body, `"media_type":"image/jpeg"`) {
				t.Error(body)
			}
			if n == 1 {
				tool(w, `{"action":"click","x":111,"y":222,"done":true,"label":"导出","say":"已点击"}`)
			} else {
				http.Error(w, "private", 502)
			}
			return
		}
		if r.URL.Path != "/openai/v1/responses" || r.Header.Get("Authorization") != "Bearer ticket-codex" {
			t.Error(r.URL)
		}
		for _, s := range []string{`"model":"gpt-6.1-terra"`, `"store":false`, `"stream":true`, `"reasoning":{"effort":"low"}`, "data:image/jpeg;base64,Ag==", "导出"} {
			if !strings.Contains(body, s) {
				t.Errorf("missing %q", s)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"function_call\",\"name\":\"desktop_step\",\"arguments\":%q}}\n\n", `{"action":"press_key","keys":["ctrl+l"],"label":"地址栏","say":"已选中","done":true}`)
	})
	f := newFixture(t, Config{ProxyURL: addr}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	for i := 1; i <= 2; i++ {
		send(t, c, "utterance", "选择目标")
		readUntil(t, c, "clear")
		a := receive(t, f.actions)
		if a.ControlEpoch != receive(t, f.resets) || a.ScreenEpoch != int64(i) || i == 1 && (a.X != 111 || a.Y != 222 || a.Kind != contract.DesktopClick) ||
			i == 2 && !slices.Equal(a.Keys, []string{"ctrl+l"}) {
			t.Fatal(a)
		}
		readUntil(t, c, "idle")
		req := receive(t, f.issued)
		if req.UserID != "alice" || req.UserRole != "user" || req.PolicyRevision != 9 || req.TTLSeconds != 60 ||
			req.Engine != contract.EngineDSH || req.Model != "deepseek-flash" || req.TurnID != req.RootTurnID ||
			!slices.Equal(req.Scopes, []contract.LeaseScope{contract.ScopeGatewayProxy}) || receive(t, f.revoked) != req.TurnID {
			t.Fatal(req)
		}
		if i == 2 {
			fallback := receive(t, f.issued)
			if fallback.ParentTurnID != req.TurnID || fallback.RootTurnID != req.TurnID || fallback.Engine != contract.EngineCodex ||
				fallback.Model != "gpt-6.1-terra" || fallback.Effort != "low" {
				t.Fatal(fallback)
			}
		}
	}
	if requests.Load() != 3 {
		t.Fatal(requests.Load())
	}
}

func TestInterruptAndDisconnectCancelPendingVision(t *testing.T) {
	started := make(chan struct{}, 2)
	cancelled := make(chan struct{}, 2)
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		started <- struct{}{}
		select {
		case <-r.Context().Done():
			cancelled <- struct{}{}
		case <-time.After(4 * time.Second):
			t.Error("request left running")
		}
		tool(w, `{"action":"click","x":55,"y":88,"done":true}`)
	})
	f := newFixture(t, Config{ProxyURL: addr}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	for i := 0; i < 2; i++ {
		send(t, c, "utterance", "点左边的按钮")
		receive(t, started)
		epoch := receive(t, f.resets)
		if i == 0 {
			send(t, c, "interrupt", "barge_in")
			ev := readUntil(t, c, "paused")
			if ev.ControlEpoch != epoch+1 {
				t.Fatal(ev)
			}
		} else {
			c.Close()
		}
		if receive(t, f.resets) != epoch+1 {
			t.Fatal("missing reset")
		}
		receive(t, cancelled)
		if receive(t, f.revoked) != receive(t, f.issued).TurnID || len(f.actions) != 0 {
			t.Fatal("interrupted action or leaked lease")
		}
	}
}

func TestStaleEpochs(t *testing.T) {
	for _, reason := range []string{"screen_epoch", "control_epoch"} {
		t.Run(reason, func(t *testing.T) {
			var calls atomic.Int64
			addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				tool(w, fmt.Sprintf(`{"action":"click","x":%d,"y":100,"done":true}`, n*100))
			})
			f := newFixture(t, Config{ProxyURL: addr}, reason)
			c := f.dial(t)
			readUntil(t, c, "idle")
			send(t, c, "utterance", "点击按钮")
			first := receive(t, f.actions)
			if reason == "screen_epoch" {
				second := receive(t, f.actions)
				if first.ControlEpoch != second.ControlEpoch || second.X != 200 || second.ScreenEpoch != 2 || calls.Load() != 2 {
					t.Fatal(first, second)
				}
			} else {
				receive(t, f.revoked)
				if f.captures.Load() != 1 || calls.Load() != 1 || len(f.actions) != 0 {
					t.Fatal("retried lost control")
				}
			}
		})
	}
}

func TestRateGuardIncludesFallback(t *testing.T) {
	var calls atomic.Int64
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "private provider response", 502)
	})
	f := newFixture(t, Config{ProxyURL: addr}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	for i := 0; i < 7; i++ {
		send(t, c, "utterance", "找到设置")
		ev := readUntil(t, c, "error")
		if (i == 6) != (ev.Code == contract.ErrCodeRateLimited) || strings.Contains(ev.Message, "private") {
			t.Fatal(i, ev)
		}
		readUntil(t, c, "idle")
	}
	if calls.Load() != 12 {
		t.Fatal(calls.Load())
	}
	send(t, c, "utterance", "refresh")
	if a := receive(t, f.actions); a.Kind != contract.DesktopPressKey {
		t.Fatal(a)
	}

	s := new(session)
	now := time.Now()
	for range 12 {
		if !s.allowCall(now) {
			t.Fatal("premature limit")
		}
	}
	if s.allowCall(now.Add(time.Minute-time.Millisecond)) || !s.allowCall(now.Add(time.Minute)) {
		t.Fatal("bad rate window")
	}
}

func TestStepAndHistoryLimits(t *testing.T) {
	var calls atomic.Int64
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if n == 5 {
			if strings.Contains(string(body), "label-1") || !strings.Contains(string(body), "label-2") || !strings.Contains(string(body), "label-4") ||
				strings.Count(string(body), `"media_type":"image/jpeg"`) != 1 {
				t.Error("expected three recent steps and one frame")
			}
		}
		tool(w, fmt.Sprintf(`{"action":"scroll","delta_y":3,"label":"label-%d","say":"继续","done":false}`, n))
	})
	f := newFixture(t, Config{ProxyURL: addr}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	send(t, c, "utterance", "找到页面底部的设置")
	readUntil(t, c, "idle")
	if calls.Load() != 5 || len(f.actions) != 5 || len(f.issued) != 1 || len(f.revoked) != 1 {
		t.Fatal("step or lease bound")
	}
}

func TestASRBridge(t *testing.T) {
	reset := make(chan struct{}, 1)
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws/asr" {
			t.Error(r.URL)
		}
		up := websocket.Upgrader{}
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		for _, kind := range []string{"audio_start", "pcm", "audio_commit", "reset"} {
			typ, data, err := conn.ReadMessage()
			if err != nil {
				t.Error(err)
				return
			}
			if kind == "pcm" {
				if typ != websocket.BinaryMessage || !slices.Equal(data, []byte{1, 2, 3, 4}) {
					t.Error(data)
				}
				continue
			}
			var ev contract.LiveClientEvent
			if json.Unmarshal(data, &ev) != nil || ev.Type != kind || kind == "audio_start" && ev.SampleRate != 16000 {
				t.Error(string(data))
			}
			switch kind {
			case "audio_commit":
				conn.WriteJSON(contract.LiveServerEvent{Type: "transcript", Text: "往下"})
				conn.WriteJSON(contract.LiveServerEvent{Type: "transcript", Text: "往下滚", Final: true})
			case "reset":
				reset <- struct{}{}
			}
		}
	})
	f := newFixture(t, Config{ASRURL: addr}, "")
	c := f.dial(t)
	if ev := readUntil(t, c, "idle"); ev.ASRAvailable == nil || !*ev.ASRAvailable {
		t.Fatal(ev)
	}
	send(t, c, "audio_start", "")
	if err := c.WriteMessage(websocket.BinaryMessage, []byte{1, 2, 3, 4}); err != nil {
		t.Fatal(err)
	}
	send(t, c, "audio_commit", "")
	if ev := readUntil(t, c, "transcript"); ev.Final || ev.Text != "往下" {
		t.Fatal(ev)
	}
	if ev := readUntil(t, c, "transcript"); !ev.Final || ev.Text != "往下滚" {
		t.Fatal(ev)
	}
	if a := receive(t, f.actions); a.DeltaY != 5 {
		t.Fatal(a)
	}
	send(t, c, "interrupt", "stop")
	receive(t, reset)
	for {
		ev := readUntil(t, c, "state")
		if ev.ASRAvailable != nil && !*ev.ASRAvailable {
			break
		}
	}
	send(t, c, "utterance", "scroll up")
	if a := receive(t, f.actions); a.DeltaY != -5 {
		t.Fatal(a)
	}
}

func TestNewUtteranceInterruptsSettle(t *testing.T) {
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		tool(w, `{"action":"click","x":70,"y":80,"label":"按钮","say":"已点击","done":false}`)
	})
	f := newFixture(t, Config{ProxyURL: addr}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	send(t, c, "utterance", "找到并打开文件")
	readUntil(t, c, "say")
	first := receive(t, f.actions)
	send(t, c, "utterance", "go back")
	second := receive(t, f.actions)
	if second.ControlEpoch != first.ControlEpoch+1 || !slices.Equal(second.Keys, []string{"alt+Left"}) {
		t.Fatal(first, second)
	}
	receive(t, f.revoked)
	if f.captures.Load() != 1 || len(f.actions) != 0 {
		t.Fatal("continued an interrupted plan")
	}
}

func TestInvalidStepAndFailedStream(t *testing.T) {
	for _, raw := range []string{
		`{"action":"click","y":20}`, `{"action":"double_click","x":1001,"y":0}`,
		`{"action":"press_key","keys":[]}`, `{"action":"scroll","delta_y":11}`,
		`{"action":"highlight","box":[0,0,100,1001]}`, `{"action":"release_all"}`,
	} {
		if _, err := decodeStep([]byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	stream := `data: {"type":"response.output_item.done","item":{"type":"function_call","name":"desktop_step","arguments":"{\"action\":\"click\",\"x\":1,\"y\":0,\"done\":true}"}}

data: {"type":"response.failed"}
`
	if _, err := readResponses(strings.NewReader(stream)); err == nil {
		t.Fatal("executed a failed response")
	}
}
