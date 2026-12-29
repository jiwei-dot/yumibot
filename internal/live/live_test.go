package live

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

type desktopStub struct {
	captures  atomic.Int64
	resets    chan int64
	actions   chan contract.DesktopAction
	stale     string
	imageJPEG []byte
	hash      func(int64) string
	apply     func(context.Context, contract.DesktopAction) (contract.DesktopActionResult, error)
}

func (d *desktopStub) CaptureDesktop(_ context.Context, width int) (contract.DesktopFrame, error) {
	if width != 1280 {
		return contract.DesktopFrame{}, fmt.Errorf("width %d", width)
	}
	n := d.captures.Add(1)
	var hash string
	if d.hash != nil {
		hash = d.hash(n)
	}
	if d.imageJPEG != nil {
		return contract.DesktopFrame{FrameHash: hash, ScreenEpoch: n, ImageJPEG: d.imageJPEG, Width: 1920, Height: 1080}, nil
	}
	return contract.DesktopFrame{FrameHash: hash, ScreenEpoch: n, ImageJPEG: []byte{byte(n)}, Width: width}, nil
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
	if d.apply != nil {
		return d.apply(ctx, a)
	}
	if a.ScreenEpoch == 1 && d.stale != "" {
		return contract.DesktopActionResult{Stale: true, Reason: d.stale, ScreenEpoch: 2}, nil
	}
	return contract.DesktopActionResult{Applied: true, ScreenEpoch: a.ScreenEpoch + 1}, nil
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
		{"回车|按回车|press enter|enter", "Return", 0},
		{"退出|取消|按esc|esc|escape", "Escape", 0},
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
	if _, _, _, ok := ParseCommand("确认"); ok {
		t.Fatal("confirmation executed Return")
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
		if n == 2 || n == 5 {
			tool(w, `{"action":"done","done":true}`)
			return
		}
		if n <= 3 {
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
		for _, s := range []string{`"model":"gpt-6.1-terra"`, `"store":false`, `"stream":true`, `"reasoning":{"effort":"low"}`, "data:image/jpeg;base64,Aw==", "导出"} {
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
		if a.ControlEpoch != receive(t, f.resets) || a.ScreenEpoch != int64(i*2-1) || i == 1 && (a.X != 111 || a.Y != 222 || a.Kind != contract.DesktopClick) ||
			i == 2 && !slices.Equal(a.Keys, []string{"ctrl+l"}) {
			t.Fatal(a)
		}
		readUntil(t, c, "idle")
		req := receive(t, f.issued)
		if req.UserID != "alice" || req.UserRole != "user" || req.PolicyRevision != 9 || req.TTLSeconds != 120 ||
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
	if requests.Load() != 5 {
		t.Fatal(requests.Load())
	}
}

func TestVisionScreenshotPixels(t *testing.T) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 1280, 720)), nil); err != nil {
		t.Fatal(err)
	}
	const args = `{"actions":[{"action":"click","x":668,"y":305},{"action":"drag","x":1120,"y":325,"to_x":1280,"to_y":720},{"action":"highlight","box":[320,180,1154,540]}]}`
	for _, engine := range []contract.EngineKind{contract.EngineDSH, contract.EngineCodex} {
		t.Run(string(engine), func(t *testing.T) {
			var calls atomic.Int64
			addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
				if engine == contract.EngineCodex && r.URL.Path == providers[0].path {
					http.Error(w, "try fallback", http.StatusBadGateway)
					return
				}
				reply := args
				if calls.Add(1) == 1 {
					raw, _ := io.ReadAll(r.Body)
					body := string(raw)
					const x = `{"maximum":1280,"minimum":0,"type":"integer"}`
					const y = `{"maximum":720,"minimum":0,"type":"integer"}`
					for _, part := range []string{
						"The screenshot is 1280x720 pixels. Output exact pixel coordinates x in 0..1280 (left to right) and y in 0..720 (top to bottom).",
						`"x":` + x, `"y":` + y, `"to_x":` + x, `"to_y":` + y,
						`"prefixItems":[` + strings.Join([]string{x, y, x, y}, ",") + "]",
					} {
						if !strings.Contains(body, part) {
							t.Errorf("missing %s", part)
						}
					}
				} else {
					prompt, _ := modelInput(t, r)
					data, _, _ := strings.Cut(strings.TrimPrefix(prompt, "Session context: "), "\n")
					var m workingMemory
					if err := json.Unmarshal([]byte(data), &m); err != nil || len(m.Steps) != 3 ||
						m.Steps[0].Target != "(668,305) px" || m.Steps[1].Target != "(1120,325) -> (1280,720) px" ||
						m.Steps[2].Target != "[320 180 1154 540] px" {
						t.Errorf("bad pixel targets: %v %s", err, prompt)
					}
					reply = `{"action":"done"}`
				}
				if engine == contract.EngineCodex {
					fmt.Fprintf(w, "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"function_call\",\"name\":\"desktop_step\",\"arguments\":%q}}\n\n", reply)
					return
				}
				tool(w, reply)
			})
			f := newFixture(t, Config{ProxyURL: addr}, "")
			f.imageJPEG = buf.Bytes() // Capture metadata reports the larger desktop.
			c := f.dial(t)
			readUntil(t, c, "idle")
			send(t, c, "utterance", "选择并标注")
			click, drag := receive(t, f.actions), receive(t, f.actions)
			if click.X != 522 || click.Y != 424 || drag.X != 875 || drag.Y != 451 || drag.ToX != 1000 || drag.ToY != 1000 {
				t.Fatal(click, drag)
			}
			if ev := readUntil(t, c, "click"); !ev.HasCoords || ev.X != click.X || ev.Y != click.Y {
				t.Fatal(ev)
			}
			if ev := readUntil(t, c, "drag"); !ev.HasCoords || ev.X != drag.X || ev.Y != drag.Y || ev.ToX != drag.ToX || ev.ToY != drag.ToY {
				t.Fatal(ev)
			}
			if ev := readUntil(t, c, "highlight"); !ev.HasCoords || !slices.Equal(ev.Box, []int{250, 250, 902, 750}) {
				t.Fatal(ev)
			}
			readUntil(t, c, "idle")
			if calls.Load() != 2 {
				t.Fatal(calls.Load())
			}
		})
	}
}

func TestFrameSizeFallbackAndPixelBounds(t *testing.T) {
	frame := contract.DesktopFrame{ImageJPEG: []byte{1}, Width: 1280}
	if got := frameSize(frame); got != (screenshotSize{1000, 1000}) {
		t.Fatal(got)
	}
	frame.Height = 720
	size := frameSize(frame)
	if size != (screenshotSize{1280, 720}) {
		t.Fatal(size)
	}
	for _, raw := range []string{
		`{"action":"click","x":1281,"y":0}`,
		`{"action":"drag","x":1001,"y":0,"to_x":1280,"to_y":721}`,
		`{"action":"highlight","box":[0,0,1280,721]}`,
	} {
		if _, err := decodeStep([]byte(raw), size); err == nil {
			t.Errorf("accepted %s", raw)
		}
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
				if n == 3 {
					tool(w, `{"action":"done"}`)
					return
				}
				tool(w, fmt.Sprintf(`{"action":"click","x":%d,"y":100,"done":true}`, n*100))
			})
			f := newFixture(t, Config{ProxyURL: addr}, reason)
			c := f.dial(t)
			readUntil(t, c, "idle")
			send(t, c, "utterance", "点击按钮")
			first := receive(t, f.actions)
			if reason == "screen_epoch" {
				second := receive(t, f.actions)
				readUntil(t, c, "idle")
				if first.ControlEpoch != second.ControlEpoch || second.X != 200 || second.ScreenEpoch != 2 || calls.Load() != 3 {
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
	for i := 0; i <= 20; i++ {
		send(t, c, "utterance", "找到设置")
		ev := readUntil(t, c, "error")
		if (i == 20) != (ev.Code == contract.ErrCodeRateLimited) || strings.Contains(ev.Message, "private") {
			t.Fatal(i, ev)
		}
		readUntil(t, c, "idle")
	}
	if calls.Load() != 40 {
		t.Fatal(calls.Load())
	}
	send(t, c, "utterance", "refresh")
	if a := receive(t, f.actions); a.Kind != contract.DesktopPressKey {
		t.Fatal(a)
	}

	s := new(session)
	now := time.Now()
	for range 40 {
		if !s.allowCall(now) {
			t.Fatal("premature limit")
		}
	}
	if s.allowCall(now.Add(time.Minute-time.Millisecond)) || !s.allowCall(now.Add(time.Minute)) {
		t.Fatal("bad rate window")
	}
}

func TestStepExhaustion(t *testing.T) {
	var calls atomic.Int64
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		tool(w, fmt.Sprintf(`{"action":"scroll","delta_y":3,"label":"label-%d","say":"继续","done":false}`, n))
	})
	f := newFixture(t, Config{ProxyURL: addr}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	send(t, c, "utterance", "找到页面底部的设置")
	for i := 1; i <= maxSteps+1; i++ {
		ev := readUntil(t, c, "notice")
		if ev.Step != min(i, maxSteps) || ev.MaxSteps != maxSteps || ev.Done || i == maxSteps+1 && ev.Text != "暂时停在这里，需要继续请告诉我" {
			t.Fatal(i, ev)
		}
	}
	readUntil(t, c, "idle")
	if calls.Load() != 20 || len(f.actions) != 20 || len(f.issued) != 1 || len(f.revoked) != 1 {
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
		for _, kind := range []string{"start", "pcm", "commit", "reset"} {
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
			if json.Unmarshal(data, &ev) != nil || ev.Type != kind || ev.UtteranceID != "voice-1" || kind == "start" && ev.SampleRate != 16000 {
				t.Error(string(data))
			}
			switch kind {
			case "commit":
				conn.WriteJSON(contract.LiveServerEvent{Type: "transcript", UtteranceID: "stale", Text: "返回", Final: true})
				conn.WriteJSON(contract.LiveServerEvent{Type: "transcript", UtteranceID: "voice-1", Text: "往下"})
				conn.WriteJSON(contract.LiveServerEvent{Type: "transcript", UtteranceID: "voice-1", Text: "往下滚", Final: true})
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
	writeEvent(t, c, contract.LiveClientEvent{Type: "audio_start", UtteranceID: "voice-1"})
	if err := c.WriteMessage(websocket.BinaryMessage, []byte{1, 2, 3, 4}); err != nil {
		t.Fatal(err)
	}
	send(t, c, "audio_commit", "")
	if ev := readUntil(t, c, "transcript"); ev.Final || ev.UtteranceID != "voice-1" || ev.Text != "往下" {
		t.Fatal(ev)
	}
	if ev := readUntil(t, c, "transcript"); !ev.Final || ev.UtteranceID != "voice-1" || ev.Text != "往下滚" {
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
	readUntil(t, c, "notice")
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
		`{"action":"drag","x":1,"y":2,"to_x":4}`, `{"action":"move","x":-1,"y":4}`,
		`{"actions":[]}`, `{"actions":[{"action":"click","x":10,"y":20},{"action":"ask_user"}]}`,
		`{"actions":[{"action":"move","x":1,"y":2},{"action":"drag","x":1,"y":2,"to_x":1001,"to_y":0}]}`,
		`{"actions":[{"action":"scroll","delta_y":1},{"action":"scroll","delta_y":1},{"action":"scroll","delta_y":1},{"action":"scroll","delta_y":1},{"action":"scroll","delta_y":1}]}`,
		`{"action":"highlight","box":[0,0,100,1001]}`, `{"action":"release_all"}`,
	} {
		if _, err := decodeStep([]byte(raw), screenshotSize{1000, 1000}); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	stream := `data: {"type":"response.output_item.done","item":{"type":"function_call","name":"desktop_step","arguments":"{\"action\":\"click\",\"x\":1,\"y\":0,\"done\":true}"}}

data: {"type":"response.failed"}
`
	if _, err := readResponses(strings.NewReader(stream), screenshotSize{1000, 1000}); err == nil {
		t.Fatal("executed a failed response")
	}
}

func writeEvent(t *testing.T, c *websocket.Conn, ev contract.LiveClientEvent) {
	t.Helper()
	if err := c.WriteJSON(ev); err != nil {
		t.Fatal(err)
	}
}

func modelInput(t *testing.T, r *http.Request) (string, string) {
	t.Helper()
	var req struct {
		Messages, Input []struct {
			Content []struct {
				Text   string
				Source struct{ Data string }
			}
		}
	}
	err := json.NewDecoder(r.Body).Decode(&req)
	if req.Input != nil {
		req.Messages = req.Input
	}
	if err != nil || len(req.Messages) != 1 || len(req.Messages[0].Content) != 2 {
		t.Errorf("expected prompt and one frame: %v", err)
		return "", ""
	}
	c := req.Messages[0].Content
	return c[0].Text, c[1].Source.Data
}

func TestAutonomousPagesAndRollingMemory(t *testing.T) {
	var calls atomic.Int64
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		prompt, image := modelInput(t, r)
		if image != base64.StdEncoding.EncodeToString([]byte{byte(n)}) {
			t.Errorf("stale screenshot %s on page %d", image, n)
		}
		if n <= 6 {
			tool(w, fmt.Sprintf(`{"actions":[{"action":"click","x":0,"y":%d,"label":"输入框"},{"action":"type_text","text":"上海天气%d"},{"action":"press_key","keys":["Return"]}],"label":"搜索","done":false,"say":"不应播报"}`, n, n))
			return
		}
		data, _, _ := strings.Cut(strings.TrimPrefix(prompt, "Session context: "), "\n")
		var m workingMemory
		if err := json.Unmarshal([]byte(data), &m); err != nil || len(m.Steps) != 16 || m.ActiveGoal != "跨页查询上海天气" {
			t.Errorf("bad context %v %s", err, prompt)
		}
		for i, step := range m.Steps {
			if step.Step != i+3 || step.Action == "" || step.Target == "" || step.Outcome != "applied" || step.Label == "" || step.ScreenChanged == nil || !*step.ScreenChanged {
				t.Errorf("bad step %+v", step)
			}
		}
		tool(w, `{"actions":[{"action":"done"}],"done":true,"label":"已核实","say":""}`)
	})
	f := newFixture(t, Config{ProxyURL: addr}, "")
	f.hash = func(n int64) string { return fmt.Sprintf("page-%d", n) }
	c := f.dial(t)
	readUntil(t, c, "idle")
	send(t, c, "utterance", "跨页查询上海天气")
	var notices, huds int
	for {
		_ = c.SetReadDeadline(time.Now().Add(4 * time.Second))
		var ev contract.LiveServerEvent
		if err := c.ReadJSON(&ev); err != nil {
			t.Fatal(err)
		}
		switch ev.Type {
		case "error", "say":
			t.Fatal(ev)
		case "hud":
			if ev.Kind == "clear" {
				continue
			}
			if ev.HasCoords != (huds%3 == 0) || ev.HasCoords && (ev.X != 0 || ev.Y != huds/3+1) {
				t.Fatal(ev)
			}
			huds++
		case "notice":
			if ev.Step != notices/3+1 || ev.MaxSteps != maxSteps || ev.Done != (notices == 18) {
				t.Fatal(ev)
			}
			notices++
		}
		if ev.State == contract.LiveIdle {
			break
		}
	}
	if notices != 19 || huds != 18 || calls.Load() != 7 || f.captures.Load() != 7 || len(f.actions) != 18 {
		t.Fatal(notices, huds, calls.Load(), f.captures.Load(), len(f.actions))
	}
	epoch := receive(t, f.resets)
	for page := 1; page <= 6; page++ {
		for i, kind := range []contract.DesktopActionKind{contract.DesktopClick, contract.DesktopTypeText, contract.DesktopPressKey} {
			a := receive(t, f.actions)
			if a.Kind != kind || a.ControlEpoch != epoch || a.ScreenEpoch != int64(page+i) ||
				i == 1 && a.Text != fmt.Sprintf("上海天气%d", page) || i == 2 && !slices.Equal(a.Keys, []string{"Return"}) {
				t.Fatal(a)
			}
		}
	}
}

func TestUnchangedHintCountsBatchesAndResets(t *testing.T) {
	var calls atomic.Int64
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		prompt, _ := modelInput(t, r)
		n := calls.Add(1)
		if strings.Contains(prompt, "last 3 attempts had zero visual effect") != (n == 4) {
			t.Errorf("unexpected hint on request %d: %s", n, prompt)
		}
		switch n {
		case 1:
			tool(w, `{"actions":[{"action":"click","x":12,"y":34},{"action":"type_text","text":"abc"},{"action":"press_key","keys":["Return"]}]}`)
		case 2, 3, 4:
			tool(w, `{"action":"click","x":12,"y":34}`)
		default:
			tool(w, `{"action":"done"}`)
		}
	})
	f := newFixture(t, Config{ProxyURL: addr}, "")
	f.hash = func(n int64) string {
		if n <= 10 { // Initial frame and three settle samples per unchanged batch.
			return "unchanged"
		}
		return "changed"
	}
	c := f.dial(t)
	readUntil(t, c, "idle")
	send(t, c, "utterance", "搜索并查看结果")
	readUntil(t, c, "idle")
	if calls.Load() != 5 {
		t.Fatal(calls.Load())
	}
}

func TestSteeringAndMissedClick(t *testing.T) {
	var calls atomic.Int64
	thinking := make(chan struct{}, 1)
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		prompt, image := modelInput(t, r)
		switch calls.Add(1) {
		case 1:
			tool(w, `{"action":"click","x":123,"y":234,"label":"百度搜索","done":true}`)
		case 2:
			if !strings.Contains(prompt, `"screenChanged":false`) || image != "BA==" {
				t.Errorf("miss not observed: %s %s", prompt, image)
			}
			thinking <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
				t.Error("stale plan still running")
			}
		case 3:
			for _, part := range []string{`"activeGoal":"打开百度搜上海天气"`, `"steeringHistory":["换成杭州"]`, "百度搜索", "(123,234)", "Latest user instruction: 换成杭州"} {
				if !strings.Contains(prompt, part) {
					t.Errorf("missing %s in %s", part, prompt)
				}
			}
			if image != "BQ==" {
				t.Error(image)
			}
			tool(w, `{"action":"type_text","text":"杭州天气","label":"改为杭州"}`)
		case 4:
			tool(w, `{"action":"done","label":"已完成"}`)
		case 5:
			if !strings.Contains(prompt, "打开百度搜上海天气") || !strings.Contains(prompt, "杭州天气") || !strings.Contains(prompt, "明天呢") {
				t.Error(prompt)
			}
			tool(w, `{"action":"done"}`)
		default:
			t.Error("unexpected request")
		}
	})
	f := newFixture(t, Config{ProxyURL: addr}, "")
	f.hash = func(n int64) string {
		if n <= 5 {
			return "unchanged"
		}
		return "results"
	}
	c := f.dial(t)
	readUntil(t, c, "idle")
	send(t, c, "utterance", "打开百度搜上海天气")
	first := receive(t, f.actions)
	receive(t, thinking)
	send(t, c, "utterance", "换成杭州")
	second := receive(t, f.actions)
	if second.Text != "杭州天气" || second.ControlEpoch != first.ControlEpoch+1 {
		t.Fatal(second)
	}
	readUntil(t, c, "idle")
	send(t, c, "utterance", "明天呢")
	readUntil(t, c, "idle")
	if calls.Load() != 5 {
		t.Fatal(calls.Load())
	}
}

func TestAskMutedConfirmAndReject(t *testing.T) {
	var calls atomic.Int64
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		prompt, _ := modelInput(t, r)
		switch calls.Add(1) {
		case 1, 4:
			if strings.Contains(prompt, "approvedQuestion") || strings.Contains(prompt, "User explicitly approved") {
				t.Error("stale authorization", prompt)
			}
			tool(w, `{"actions":[{"action":"ask_user","text":"确认发送吗？"}],"label":"确认","say":"等待确认","done":true}`)
		case 2:
			if !strings.Contains(prompt, "发送草稿") || !strings.Contains(prompt, `"approvedQuestion":"确认发送吗？"`) || !strings.Contains(prompt, "User explicitly approved: 确认发送吗？") {
				t.Error(prompt)
			}
			tool(w, `{"action":"click","x":5,"y":6,"label":"发送"}`)
		case 3:
			tool(w, `{"action":"done","label":"已发送","say":"已发送"}`)
		default:
			t.Error("replayed approval")
		}
	})
	f := newFixture(t, Config{ProxyURL: addr}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	yes, no := true, false
	writeEvent(t, c, contract.LiveClientEvent{Type: "set_mode", VoiceOut: &no})
	for _, approved := range []*bool{&yes, &no} {
		send(t, c, "utterance", "发送草稿")
		readUntil(t, c, "waiting")
		q := readUntil(t, c, "ask")
		if q.ActionID == "" || q.Text != "确认发送吗？" || len(f.actions) != 0 {
			t.Fatal(q)
		}
		receive(t, f.revoked)
		writeEvent(t, c, contract.LiveClientEvent{Type: "confirm", ActionID: "stale", Approved: &yes})
		writeEvent(t, c, contract.LiveClientEvent{Type: "confirm", ActionID: q.ActionID, Approved: approved})
		writeEvent(t, c, contract.LiveClientEvent{Type: "confirm", ActionID: q.ActionID, Approved: &yes})
		if *approved {
			if a := receive(t, f.actions); a.Kind != contract.DesktopClick {
				t.Fatal(a)
			}
			if ev := readUntil(t, c, "notice"); ev.Text != "发送" || ev.Done {
				t.Fatal(ev)
			}
			if ev := readUntil(t, c, "notice"); ev.Text != "已发送" || !ev.Done {
				t.Fatal(ev)
			}
			readUntil(t, c, "idle")
			receive(t, f.revoked)
		} else {
			readUntil(t, c, "paused")
		}
	}
	if calls.Load() != 4 || len(f.actions) != 0 {
		t.Fatal("invalid confirmation applied")
	}
}

func TestVoiceOptInAndLocalSilence(t *testing.T) {
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		tool(w, `{"action":"done","say":"找到了","label":"完成"}`)
	})
	f := newFixture(t, Config{ProxyURL: addr}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	yes := true
	writeEvent(t, c, contract.LiveClientEvent{Type: "set_mode", VoiceOut: &yes})
	send(t, c, "utterance", "回车")
	readUntil(t, c, "clear")
	if ev := readUntil(t, c, "hud"); ev.HasCoords {
		t.Fatal(ev)
	}
	var notice bool
	for {
		var ev contract.LiveServerEvent
		if err := c.ReadJSON(&ev); err != nil {
			t.Fatal(err)
		}
		if ev.Type == "say" || ev.Type == "error" {
			t.Fatal(ev)
		}
		if ev.Type == "notice" && ev.Text == "按回车" {
			notice = true
		}
		if ev.State == contract.LiveIdle {
			break
		}
	}
	if !notice {
		t.Fatal("missing local notice")
	}
	send(t, c, "utterance", "确认")
	if ev := readUntil(t, c, "say"); ev.Text != "找到了" || len(f.actions) != 1 {
		t.Fatal(ev)
	}
}

func TestInterruptMidBatchAndNoFalseHUD(t *testing.T) {
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		tool(w, `{"actions":[{"action":"drag","x":0,"y":0,"to_x":50,"to_y":1000},{"action":"click","x":5,"y":6},{"action":"press_key","keys":["Return"]}]}`)
	})
	f := newFixture(t, Config{ProxyURL: addr}, "")
	cancelled := make(chan struct{}, 1)
	f.apply = func(ctx context.Context, a contract.DesktopAction) (contract.DesktopActionResult, error) {
		if a.Kind == contract.DesktopDrag {
			return contract.DesktopActionResult{Applied: true, ScreenEpoch: 99}, nil
		}
		<-ctx.Done()
		cancelled <- struct{}{}
		return contract.DesktopActionResult{}, ctx.Err()
	}
	c := f.dial(t)
	readUntil(t, c, "idle")
	for _, reason := range []string{"human_input", "disconnect", "snip", "reset"} {
		send(t, c, "utterance", "移动文件")
		epoch := receive(t, f.resets)
		if ev := readUntil(t, c, "drag"); !ev.HasCoords || ev.ToX != 50 || ev.ToY != 1000 {
			t.Fatal(ev)
		}
		if a := receive(t, f.actions); a.ToX != 50 || a.ToY != 1000 {
			t.Fatal(a)
		}
		if a := receive(t, f.actions); a.ScreenEpoch != 99 {
			t.Fatal(a)
		}
		start := time.Now()
		send(t, c, "interrupt", reason)
		receive(t, cancelled)
		if elapsed := time.Since(start); elapsed >= 50*time.Millisecond {
			t.Fatalf("slow interruption %v", elapsed)
		}
		if ev := readUntil(t, c, "hud"); ev.Kind != "clear" {
			t.Fatal("false click", ev)
		}
		readUntil(t, c, "paused")
		if receive(t, f.resets) != epoch+1 || receive(t, f.revoked) != receive(t, f.issued).TurnID || len(f.actions) != 0 {
			t.Fatal("incomplete cancellation")
		}
	}
}

func TestASREmptyFinalAndReconnect(t *testing.T) {
	var connections atomic.Int64
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		up := websocket.Upgrader{}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		n := connections.Add(1)
		var start, commit contract.LiveClientEvent
		if c.ReadJSON(&start) != nil || start.Type != "start" || start.UtteranceID == "" || start.SampleRate != 24000 ||
			c.ReadJSON(&commit) != nil || commit.Type != "commit" || commit.UtteranceID != start.UtteranceID {
			t.Error(start, commit)
			return
		}
		final := contract.LiveServerEvent{Type: "transcript", Final: true, UtteranceID: start.UtteranceID}
		switch n {
		case 1:
			final.Empty = true
			final.Text = "返回"
		case 2:
			final.Text = "  "
		case 3:
			final.Text = "刷新"
		}
		if err := c.WriteJSON(final); err != nil {
			t.Error(err)
		}
	})
	f := newFixture(t, Config{ASRURL: addr}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	for i := 1; i <= 3; i++ {
		writeEvent(t, c, contract.LiveClientEvent{Type: "audio_start", SampleRate: 24000})
		writeEvent(t, c, contract.LiveClientEvent{Type: "audio_commit", UtteranceID: "wrong"})
		send(t, c, "audio_commit", "")
		if i > 1 {
			for {
				ev := readUntil(t, c, "state")
				if ev.ASRAvailable != nil && *ev.ASRAvailable {
					break
				}
			}
		}
		ev := readUntil(t, c, "transcript")
		if !ev.Final || ev.Empty != (i < 3) || ev.UtteranceID == "" {
			t.Fatal(ev)
		}
		if i < 3 {
			state := readUntil(t, c, "state")
			if state.State != contract.LiveIdle || len(f.issued) != 0 || len(f.actions) != 0 {
				t.Fatal(state)
			}
			for state.ASRAvailable == nil || *state.ASRAvailable {
				state = readUntil(t, c, "state")
			}
		} else if a := receive(t, f.actions); !slices.Equal(a.Keys, []string{"F5"}) {
			t.Fatal(a)
		}
	}
	if connections.Load() != 3 {
		t.Fatal(connections.Load())
	}
}

func TestPythonASRProtocol(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	// Run the production HTTP/WebSocket listener and Session against the
	// service's deterministic recognizer, without models or ONNX.
	const script = `
import asyncio, sys, types
from pathlib import Path
try:
    import numpy
except ModuleNotFoundError:
    # Minimal sample operations for Go CI images without NumPy.
    class Samples(list):
        def astype(self, dtype): return self
        def __truediv__(self, scale): return Samples(x / scale for x in self)
        @property
        def size(self): return len(self)
    sys.modules['numpy'] = types.SimpleNamespace(
        float32=float, zeros=lambda n, dtype: Samples([0] * n),
        frombuffer=lambda data, dtype: Samples(memoryview(data).cast('h')))
import server
from test_server import FakeRecognizer
async def main():
    service = server.ASRServer(server.Config(Path('.'), port=0), lambda _: FakeRecognizer())
    host, port = await service.start()
    print(f'{host}:{port}', flush=True)
    await asyncio.Event().wait()
asyncio.run(main())
`
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	cmd := exec.CommandContext(ctx, python, "-B", "-c", script)
	cmd.Dir = "../../services/asr"
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, Config{ASRURL: strings.TrimSpace(line)}, "")
	c := f.dial(t)
	if ev := readUntil(t, c, "idle"); ev.ASRAvailable == nil || !*ev.ASRAvailable {
		t.Fatal(ev)
	}
	for _, id := range []string{"silence", "spoken"} {
		writeEvent(t, c, contract.LiveClientEvent{Type: "audio_start", UtteranceID: id})
		if id == "spoken" {
			if err := c.WriteMessage(websocket.BinaryMessage, []byte{0, 64}); err != nil {
				t.Fatal(err)
			}
			if ev := readUntil(t, c, "transcript"); ev.UtteranceID != id || ev.Final || ev.Text != "hello" {
				t.Fatal(ev)
			}
		}
		writeEvent(t, c, contract.LiveClientEvent{Type: "audio_commit", UtteranceID: id})
		ev := readUntil(t, c, "transcript")
		if !ev.Final || ev.UtteranceID != id || ev.Empty != (id == "silence") || id == "spoken" && ev.Text != "hello!" {
			t.Fatal(ev)
		}
		if id == "silence" {
			readUntil(t, c, "idle")
			send(t, c, "interrupt", "reset")
			readUntil(t, c, "paused")
		}
	}
}

func TestHUDCoordinatesAndRejectedClick(t *testing.T) {
	for _, tc := range []struct {
		raw, kind string
		coords    bool
	}{
		{`{"action":"move","x":0,"y":0}`, "cursor", true},
		{`{"action":"double_click","x":1,"y":2}`, "double_click", true},
		{`{"action":"right_click","x":3,"y":4}`, "right_click", true},
		{`{"action":"highlight","box":[0,0,40,80]}`, "highlight", true},
		{`{"action":"highlight","x":0,"y":0}`, "highlight", true},
		{`{"action":"press_key","keys":["Return"],"x":0,"y":0}`, "cursor", false},
		{`{"action":"type_text","text":"abc","x":40,"y":20}`, "cursor", false},
		{`{"action":"scroll","delta_y":2,"x":10,"y":20}`, "scroll", false},
	} {
		v, err := decodeStep([]byte(tc.raw), screenshotSize{1000, 1000})
		if err != nil {
			t.Fatal(err)
		}
		_, hud := v.Actions[0].desktopAction(9, screenshotSize{1000, 1000})
		if hud.Kind != tc.kind || hud.HasCoords != tc.coords {
			t.Fatal(tc, hud)
		}
	}
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		tool(w, `{"action":"click","x":0,"y":0,"label":"确认","say":"已点击","done":true}`)
	})
	f := newFixture(t, Config{ProxyURL: addr}, "")
	f.apply = func(context.Context, contract.DesktopAction) (contract.DesktopActionResult, error) {
		return contract.DesktopActionResult{Applied: false}, nil
	}
	c := f.dial(t)
	readUntil(t, c, "idle")
	yes := true
	writeEvent(t, c, contract.LiveClientEvent{Type: "set_mode", VoiceOut: &yes})
	send(t, c, "utterance", "点击按钮")
	for {
		var ev contract.LiveServerEvent
		if err := c.ReadJSON(&ev); err != nil {
			t.Fatal(err)
		}
		if ev.Type == "error" {
			break
		}
		if ev.Type == "say" || ev.Type == "notice" || ev.Type == "hud" && ev.Kind != "clear" {
			t.Fatal("false success", ev)
		}
	}
}

func TestASRHandshakeDoesNotBlockInterrupt(t *testing.T) {
	dialing := make(chan struct{}, 1)
	release := make(chan struct{})
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		dialing <- struct{}{}
		<-release
	})
	defer close(release)
	f := newFixture(t, Config{ASRURL: addr}, "")
	c := f.dial(t)
	receive(t, dialing)
	send(t, c, "interrupt", "human_input")
	if err := c.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var ev contract.LiveServerEvent
	for ev.State != contract.LivePaused {
		ev = contract.LiveServerEvent{}
		if err := c.ReadJSON(&ev); err != nil {
			t.Fatal(err)
		}
	}
}
