package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

type fakeDesktop struct {
	width, height     int
	queries, maxWidth int
	commands          [][]string
	text              string
	failClipboard     bool
	onCommand         func(context.Context, []string) error
}

func (f *fakeDesktop) geometry(context.Context) (int, int, error) {
	f.queries++
	return f.width, f.height, nil
}

func (f *fakeDesktop) capture(_ context.Context, maxWidth int) (contract.DesktopFrame, error) {
	f.maxWidth = maxWidth
	width := min(maxWidth, f.width)
	return contract.DesktopFrame{Width: width, Height: f.height * width / f.width, ImageJPEG: []byte("jpeg")}, nil
}

func (f *fakeDesktop) xdotool(ctx context.Context, args ...string) error {
	f.commands = append(f.commands, args)
	if f.onCommand != nil {
		return f.onCommand(ctx, args)
	}
	return nil
}

func (f *fakeDesktop) clipboard(_ context.Context, text string) error {
	if f.failClipboard {
		return errors.New("clipboard failed")
	}
	f.text = text
	return nil
}

func desktopRequest(t *testing.T, h http.Handler, path string, body any, status int, result any) {
	t.Helper()
	method := "GET"
	var buf bytes.Buffer
	if body != nil {
		method = "POST"
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	r := httptest.NewRequest(method, path, &buf)
	r.Header.Set("Authorization", auth)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s returned %d, want %d: %s", method, path, w.Code, status, w.Body)
	}
	if result != nil {
		if err := json.Unmarshal(w.Body.Bytes(), result); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDesktopAuth(t *testing.T) {
	h := newHandler(t.TempDir(), "test-secret")
	for path, method := range map[string]string{"/desktop/frame": "GET", "/desktop/act": "POST", "/desktop/control": "POST"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		if w.Code != 401 {
			t.Fatalf("%s returned %d", path, w.Code)
		}
	}
}

const releaseCommand = "mouseup 1 mouseup 2 mouseup 3 keyup Shift_L Shift_R Control_L Control_R Alt_L Alt_R Super_L"

func TestDesktopActions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		action  contract.DesktopAction
		command string
	}{
		{"click", contract.DesktopAction{Kind: contract.DesktopClick, X: 500, Y: 250}, "mousemove --sync 800 225 click 1"},
		{"double", contract.DesktopAction{Kind: contract.DesktopDoubleClick, X: 1000, Y: 1000}, "mousemove --sync 1599 899 click --repeat 2 --delay 80 1"},
		{"right", contract.DesktopAction{Kind: contract.DesktopRightClick, X: 1, Y: 5}, "mousemove --sync 2 5 click 3"},
		{"move", contract.DesktopAction{Kind: contract.DesktopMove}, "mousemove --sync 0 0"},
		{"drag", contract.DesktopAction{Kind: contract.DesktopDrag, X: 250, Y: 500, ToX: 1000, ToY: 1}, "mousemove --sync 400 450 mousedown 1 mousemove --sync 1599 1 mouseup 1"},
		{"scroll down", contract.DesktopAction{Kind: contract.DesktopScroll, Y: 500, DeltaY: 20}, "mousemove --sync 0 450 click --repeat 12 5"},
		{"scroll up", contract.DesktopAction{Kind: contract.DesktopScroll, DeltaY: -3}, "click --repeat 3 4"},
		{"scroll minimum", contract.DesktopAction{Kind: contract.DesktopScroll, DeltaY: 1}, "click --repeat 1 5"},
		{"keys", contract.DesktopAction{Kind: contract.DesktopPressKey, Keys: []string{"ctrl", "Shift_L", "t"}}, "key --clearmodifiers ctrl+Shift_L+t"},
		{"paste", contract.DesktopAction{Kind: contract.DesktopTypeText, Text: "你好\x00 🌍\n$(date)"}, "key --clearmodifiers ctrl+v"},
		{"release", contract.DesktopAction{Kind: contract.DesktopReleaseAll}, releaseCommand},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeDesktop{width: 1600, height: 900}
			h := newHandlerWithDesktop("", "test-secret", f)
			var frame contract.DesktopFrame
			desktopRequest(t, h, "/desktop/frame", nil, 200, &frame)
			tc.action.ScreenEpoch = frame.ScreenEpoch
			var got contract.DesktopActionResult
			desktopRequest(t, h, "/desktop/act", tc.action, 200, &got)
			if got != (contract.DesktopActionResult{Applied: true, Width: 1600, Height: 900, ScreenEpoch: 2}) {
				t.Fatal(got)
			}
			if len(f.commands) != 1 || !slices.Equal(f.commands[0], strings.Fields(tc.command)) {
				t.Fatal(f.commands)
			}
			if f.text != strings.ReplaceAll(tc.action.Text, "\x00", "") {
				t.Fatalf("clipboard %q", f.text)
			}
		})
	}
}

func TestDesktopEpochs(t *testing.T) {
	f := &fakeDesktop{width: 1600, height: 900}
	h := newHandlerWithDesktop("", "test-secret", f)
	for query, maxWidth := range map[string]int{"": 1280, "?max_width=1": 320, "?max_width=960": 960, "?max_width=2500": 1920} {
		var frame contract.DesktopFrame
		desktopRequest(t, h, "/desktop/frame"+query, nil, 200, &frame)
		if frame.ScreenEpoch != 1 || f.maxWidth != maxWidth || frame.Width != min(maxWidth, 1600) || frame.Height != frame.Width*9/16 || string(frame.ImageJPEG) != "jpeg" {
			t.Fatal(query, frame)
		}
	}
	a := contract.DesktopAction{Kind: contract.DesktopClick, X: 500, Y: 500, ControlEpoch: 4, ScreenEpoch: 1}
	check := func(want contract.DesktopActionResult) {
		t.Helper()
		var got contract.DesktopActionResult
		desktopRequest(t, h, "/desktop/act", a, 200, &got)
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	}
	f.width = 1200 // VNC resized after capture
	check(contract.DesktopActionResult{Stale: true, Reason: "stale screen_epoch", ScreenEpoch: 2})
	queries := f.queries
	a.ScreenEpoch, a.ControlEpoch = 2, 3
	check(contract.DesktopActionResult{Stale: true, Reason: "stale control_epoch", ScreenEpoch: 2})
	if queries != f.queries || len(f.commands) != 0 {
		t.Fatal("stale input reached X11")
	}
	a.ControlEpoch = 4
	check(contract.DesktopActionResult{Applied: true, Width: 1200, Height: 900, ScreenEpoch: 3})
	queries = f.queries
	check(contract.DesktopActionResult{Stale: true, Reason: "stale screen_epoch", ScreenEpoch: 3})
	if queries != f.queries || len(f.commands) != 1 || !slices.Equal(f.commands[0], strings.Fields("mousemove --sync 600 450 click 1")) {
		t.Fatal(f.commands)
	}
	var frame contract.DesktopFrame
	desktopRequest(t, h, "/desktop/frame", nil, 200, &frame)
	if frame.ScreenEpoch != 3 {
		t.Fatal(frame)
	}
	f.height = 800
	desktopRequest(t, h, "/desktop/frame", nil, 200, &frame)
	if frame.ScreenEpoch != 4 {
		t.Fatal(frame)
	}
}

func TestDesktopRejectInvalidInput(t *testing.T) {
	f := &fakeDesktop{width: 1600, height: 900}
	h := newHandlerWithDesktop("", "test-secret", f)
	for _, a := range []contract.DesktopAction{
		{Kind: "unknown"},
		{Kind: contract.DesktopClick, X: -1},
		{Kind: contract.DesktopDoubleClick, Y: 1001},
		{Kind: contract.DesktopRightClick, X: 1001},
		{Kind: contract.DesktopMove, Y: -1},
		{Kind: contract.DesktopDrag, ToX: -1},
		{Kind: contract.DesktopDrag, ToY: 1001},
		{Kind: contract.DesktopScroll, X: -1},
		{Kind: contract.DesktopTypeText, Text: strings.Repeat("文", 667)},
		{Kind: contract.DesktopTypeText, Text: "\x00"},
		{Kind: contract.DesktopPressKey},
		{Kind: contract.DesktopPressKey, Keys: []string{"a", "b", "c", "d", "e", "f"}},
		{Kind: contract.DesktopPressKey, Keys: []string{"ctrl", "a;ls"}},
		{Kind: contract.DesktopPressKey, Keys: []string{"--repeat"}},
		{Kind: contract.DesktopPressKey, Keys: []string{strings.Repeat("a", 41)}},
	} {
		desktopRequest(t, h, "/desktop/act", a, 400, nil)
	}
	desktopRequest(t, h, "/desktop/control", map[string]any{}, 400, nil)
	f.failClipboard = true
	desktopRequest(t, h, "/desktop/act", contract.DesktopAction{Kind: contract.DesktopTypeText, Text: "中文"}, 500, nil)
	var frame contract.DesktopFrame
	desktopRequest(t, h, "/desktop/frame", nil, 200, &frame)
	if frame.ScreenEpoch != 1 || len(f.commands) != 0 || f.text != "" {
		t.Fatal(frame, f)
	}
}

func TestDesktopResetInterruptsAction(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	f := &fakeDesktop{width: 1600, height: 900}
	f.onCommand = func(ctx context.Context, args []string) error {
		if args[0] == "mousemove" {
			close(started)
			<-ctx.Done()
			close(stopped)
			return ctx.Err()
		}
		select {
		case <-stopped:
		default:
			t.Error("released input before action stopped")
		}
		if !slices.Equal(args, strings.Fields(releaseCommand)) {
			t.Error(args)
		}
		if end, ok := ctx.Deadline(); !ok || time.Until(end) > time.Second {
			t.Error("release needs a short deadline")
		}
		return errors.New("best effort release failed")
	}
	h := newHandlerWithDesktop("", "test-secret", f)
	finished := make(chan int, 1)
	go func() {
		r := httptest.NewRequest("POST", "/desktop/act", strings.NewReader(`{"kind":"drag","control_epoch":5}`))
		r.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		finished <- w.Code
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("action did not start")
	}
	reset := func(epoch int) {
		desktopRequest(t, h, "/desktop/control", map[string]int{"control_epoch": epoch}, 204, nil)
	}
	reset(4)
	select {
	case <-stopped:
		t.Fatal("old reset canceled current action")
	default:
	}
	start := time.Now()
	reset(6)
	if time.Since(start) > 2*time.Second {
		t.Fatal("reset waited for action timeout")
	}
	if code := <-finished; code != 500 {
		t.Fatal("canceled action status", code)
	}
	reset(6)
	reset(5)
	if len(f.commands) != 3 {
		t.Fatal(f.commands)
	}
	var result contract.DesktopActionResult
	desktopRequest(t, h, "/desktop/act", contract.DesktopAction{Kind: contract.DesktopClick, ControlEpoch: 5}, 200, &result)
	if result != (contract.DesktopActionResult{Stale: true, Reason: "stale control_epoch", ScreenEpoch: 1}) {
		t.Fatal(result)
	}
}

func TestDesktopConcurrentActionsUseFrameOnce(t *testing.T) {
	f := &fakeDesktop{width: 1600, height: 900}
	d := &desktop{ops: f}
	frame, err := d.snapshot(t.Context(), 1280)
	if err != nil {
		t.Fatal(err)
	}
	a := contract.DesktopAction{Kind: contract.DesktopClick, ScreenEpoch: frame.ScreenEpoch}
	const count = 12
	start := make(chan struct{})
	results := make(chan contract.DesktopActionResult, count)
	for range count {
		go func() {
			<-start
			result, err := d.perform(t.Context(), a)
			if err != nil {
				t.Error(err)
			}
			results <- result
		}()
	}
	close(start)
	applied := 0
	for range count {
		got := <-results
		if got.ScreenEpoch != 2 {
			t.Error(got)
		}
		if got.Applied {
			applied++
		} else if !got.Stale || got.Reason != "stale screen_epoch" {
			t.Error(got)
		}
	}
	if applied != 1 || len(f.commands) != 1 {
		t.Fatalf("applied %d, ran %v", applied, f.commands)
	}
}
