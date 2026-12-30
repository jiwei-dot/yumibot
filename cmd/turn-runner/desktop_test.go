package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

type fakeDesktop struct {
	width, height     int
	queries, maxWidth int
	commands          [][]string
	text, hash        string
	failClipboard     bool
	onCommand         func(context.Context, []string) error
	onSearch          func(string) ([]string, error)
	onFocus           func() string
	onClass           func() string
	launches          [][]string
	launchErr         error
}

func (f *fakeDesktop) geometry(context.Context) (int, int, error) {
	f.queries++
	return f.width, f.height, nil
}

func (f *fakeDesktop) capture(_ context.Context, _ *captureWorker, maxWidth int) (contract.DesktopFrame, error) {
	f.maxWidth = maxWidth
	width := min(maxWidth, f.width)
	if f.hash == "" {
		f.hash = "0000000000000001"
	}
	return contract.DesktopFrame{
		SourceWidth: f.width, SourceHeight: f.height,
		Width: width, Height: f.height * width / f.width, FrameHash: f.hash, ImageJPEG: []byte("jpeg"),
	}, nil
}

func (f *fakeDesktop) xdotool(ctx context.Context, args ...string) error {
	f.commands = append(f.commands, args)
	if f.onCommand != nil {
		return f.onCommand(ctx, args)
	}
	return nil
}

func (f *fakeDesktop) visibleWindows(_ context.Context, class string) ([]string, error) {
	return f.onSearch(class)
}

func (f *fakeDesktop) focusedWindow(context.Context) string {
	return f.onFocus()
}

func (f *fakeDesktop) activeWindowClass(context.Context) string {
	if f.onClass == nil {
		return ""
	}
	return f.onClass()
}

func (f *fakeDesktop) launch(_ context.Context, name string, args ...string) error {
	f.launches = append(f.launches, append([]string{name}, args...))
	return f.launchErr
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
	for path, method := range map[string]string{"/desktop/a11y": "GET", "/desktop/frame": "GET", "/desktop/act": "POST", "/desktop/control": "POST"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		if w.Code != 401 {
			t.Fatalf("%s returned %d", path, w.Code)
		}
	}
}

func a11yTestHandler(t *testing.T, script string) http.Handler {
	t.Helper()
	path := filepath.Join(t.TempDir(), "yumi-a11y")
	if script != "" {
		if err := os.WriteFile(path, []byte("#!/bin/sh\nset -e\n"+script), 0755); err != nil {
			t.Fatal(err)
		}
	}
	return newRunnerHandler("", "test-secret", &desktop{
		ops: &fakeDesktop{width: 1600, height: 900}, a11yHelper: path,
	})
}

func TestDesktopA11ySnapshot(t *testing.T) {
	t.Setenv("RUNNER_TOKEN", "private")
	t.Setenv("VNC_PASSWORD", "private")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/desktop")
	t.Setenv("XDG_RUNTIME_DIR", "/runtime")
	t.Setenv("ACCESSIBILITY_ENABLED", "1")
	t.Setenv("GTK_MODULES", "gail:atk-bridge")
	t.Setenv("QT_ACCESSIBILITY", "1")
	t.Setenv("NO_AT_BRIDGE", "0")
	h := a11yTestHandler(t, `
test -z "$RUNNER_TOKEN$VNC_PASSWORD"
test "$DBUS_SESSION_BUS_ADDRESS" = unix:path=/desktop
test "$XDG_RUNTIME_DIR" = /runtime
test "$ACCESSIBILITY_ENABLED:$GTK_MODULES:$QT_ACCESSIBILITY:$NO_AT_BRIDGE" = 1:gail:atk-bridge:1:0
cat <<'JSON'
{"available":true,"elapsed_ms":28,"screen_epoch":999,"truncated":true,
 "window":{"app":"xfce4-terminal","title":"Terminal","bounds":[0,26,800,500]},
 "elements":[
   {"id":"e1","role":"push button","name":"File","focused":true,"bounds":[12,54,40,24],"cx":32,"cy":66},
   {"id":"e2","role":"entry","name":"User","value":"Alice"},
   {"id":"e3","role":"password text","name":"must-be-redacted","value":"must-be-redacted","bounds":[5,20,110,20]},
   {"id":"e4","role":"text","sensitive":true,"focused":true,"name":"must-be-redacted","value":"must-be-redacted","bounds":[60,20,100,40]}]}
JSON`)
	var frame contract.DesktopFrame
	desktopRequest(t, h, "/desktop/frame", nil, 200, &frame)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/desktop/a11y", nil)
	r.Header.Set("Authorization", auth)
	h.ServeHTTP(w, r)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status %d, headers %v", w.Code, w.Header())
	}
	if strings.Contains(w.Body.String(), "must-be-redacted") {
		t.Fatal("sensitive value leaked")
	}
	var got contract.DesktopA11yTree
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Available || !got.Truncated || got.ElapsedMS != 28 || got.ScreenEpoch != frame.ScreenEpoch ||
		got.Window == nil || *got.Window != (contract.DesktopA11yWindow{App: "xfce4-terminal", Title: "Terminal", Bounds: [4]int{0, 26, 800, 500}}) {
		t.Fatalf("unexpected tree %+v", got)
	}
	button := contract.DesktopA11yElement{ID: "e1", Role: "push button", Name: "File", Focused: true, Bounds: [4]int{12, 54, 40, 24}, CX: 32, CY: 66}
	if len(got.Elements) != 4 || got.Elements[0] != button || got.Elements[1].Value != "Alice" ||
		got.Elements[2] != (contract.DesktopA11yElement{ID: "e3", Role: "password text", Sensitive: true, Bounds: [4]int{5, 20, 110, 20}}) ||
		got.Elements[3] != (contract.DesktopA11yElement{ID: "e4", Role: "text", Sensitive: true, Focused: true, Bounds: [4]int{60, 20, 100, 40}}) {
		t.Fatalf("unexpected elements %+v", got.Elements)
	}
	var action contract.DesktopActionResult
	desktopRequest(t, h, "/desktop/act", contract.DesktopAction{Kind: contract.DesktopClick, ScreenEpoch: frame.ScreenEpoch}, 200, &action)
	if !action.Applied || action.ScreenEpoch != frame.ScreenEpoch+1 {
		t.Fatalf("snapshot changed the epoch: %+v", action)
	}
	desktopRequest(t, h, "/desktop/a11y", nil, 200, &got)
	if got.ScreenEpoch != action.ScreenEpoch {
		t.Fatalf("stale snapshot epoch %d", got.ScreenEpoch)
	}
}

func TestDesktopA11yFallback(t *testing.T) {
	for _, tc := range []struct{ name, script, reason string }{
		{"missing", "", "unavailable"},
		{"crash", "echo private-error >&2; exit 1", "unavailable"},
		{"invalid", "echo invalid", "invalid"},
		{"empty", "echo '{}'", "invalid"},
		{"no bus", `echo '{"available":false,"reason":"no session bus"}'`, "no session bus"},
		{"timeout", "sleep 5; echo '{}'", "timed out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := a11yTestHandler(t, tc.script)
			var frame contract.DesktopFrame
			desktopRequest(t, h, "/desktop/frame", nil, 200, &frame)
			start := time.Now()
			var got contract.DesktopA11yTree
			desktopRequest(t, h, "/desktop/a11y", nil, 200, &got)
			if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
				t.Fatalf("helper took %s", elapsed)
			}
			if got.Available || got.ScreenEpoch != frame.ScreenEpoch || !strings.Contains(got.Reason, tc.reason) ||
				strings.Contains(got.Reason, "private-error") || len(got.Elements) != 0 {
				t.Fatalf("unexpected fallback %+v", got)
			}
			desktopRequest(t, h, "/desktop/frame", nil, 200, &frame)
		})
	}
}

func TestDesktopA11yBusy(t *testing.T) {
	d := &desktop{}
	d.observe(1600, 900, "")
	if err := d.lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer d.unlock()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w := httptest.NewRecorder()
	d.a11y(w, httptest.NewRequestWithContext(ctx, "GET", "/desktop/a11y", nil))
	var got contract.DesktopA11yTree
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Available || got.ScreenEpoch != 1 || got.Reason != "desktop busy" {
		t.Fatalf("unexpected response %d %s", w.Code, w.Body)
	}
}

const releaseCommand = "mouseup 1 mouseup 2 mouseup 3 keyup --delay 0 Shift_L Shift_R Control_L Control_R Alt_L Alt_R Super_L"

func TestDesktopActions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		action  contract.DesktopAction
		command string
	}{
		{"click", contract.DesktopAction{Kind: contract.DesktopClick, X: 500, Y: 250}, "mousemove 800 225 click 1"},
		{"double", contract.DesktopAction{Kind: contract.DesktopDoubleClick, X: 1000, Y: 1000}, "mousemove 1599 899 click --repeat 2 --delay 80 1"},
		{"right", contract.DesktopAction{Kind: contract.DesktopRightClick, X: 1, Y: 5}, "mousemove 2 5 click 3"},
		{"move", contract.DesktopAction{Kind: contract.DesktopMove}, "mousemove 0 0"},
		{"move center", contract.DesktopAction{Kind: contract.DesktopMove, X: 500, Y: 500}, "mousemove 800 450"},
		{"drag edges", contract.DesktopAction{Kind: contract.DesktopDrag, X: 1000, ToY: 1000}, "mousemove 1599 0 mousedown 1 mousemove 0 899 mouseup 1"},
		{"drag", contract.DesktopAction{Kind: contract.DesktopDrag, X: 250, Y: 500, ToX: 1000, ToY: 1}, "mousemove 400 450 mousedown 1 mousemove 1599 1 mouseup 1"},
		{"scroll down", contract.DesktopAction{Kind: contract.DesktopScroll, Y: 500, DeltaY: 20}, "mousemove 0 450 click --repeat 12 5"},
		{"scroll up", contract.DesktopAction{Kind: contract.DesktopScroll, DeltaY: -3}, "click --repeat 3 4"},
		{"scroll minimum", contract.DesktopAction{Kind: contract.DesktopScroll, DeltaY: 1}, "click --repeat 1 5"},
		{"keys", contract.DesktopAction{Kind: contract.DesktopPressKey, Keys: []string{"ctrl", "Shift_L", "t"}}, "key --clearmodifiers ctrl+Shift_L+t"},
		{"eight keys", contract.DesktopAction{Kind: contract.DesktopPressKey, Keys: []string{"a", "b", "c", "d", "e", "f", "g", "h"}}, "key --clearmodifiers a+b+c+d+e+f+g+h"},
		{"8192 bytes", contract.DesktopAction{Kind: contract.DesktopTypeText, Text: strings.Repeat("𠀀", 2048)}, "key --clearmodifiers ctrl+v"},
		{"escaped text", contract.DesktopAction{Kind: contract.DesktopTypeText, Text: strings.Repeat("&", 8192)}, "key --clearmodifiers ctrl+v"},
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

func TestDesktopTypeTextPasteShortcut(t *testing.T) {
	const text = "yumi-ok-中文"
	for _, tc := range []struct{ class, chord string }{
		{"xfce4-terminal", "ctrl+shift+v"},
		{"Xfce4-terminal", "ctrl+shift+v"},
		{"XTerm", "ctrl+shift+v"},
		{"Google-chrome", "ctrl+v"},
		{"", "ctrl+v"},
	} {
		t.Run(tc.class, func(t *testing.T) {
			f := &fakeDesktop{}
			f.onClass = func() string {
				if f.text != text || len(f.commands) != 0 {
					t.Fatalf("expected clipboard write before class lookup and paste, got %q, %v", f.text, f.commands)
				}
				return tc.class
			}
			d := desktop{ops: f}
			if err := d.execute(t.Context(), contract.DesktopAction{Kind: contract.DesktopTypeText, Text: text}); err != nil {
				t.Fatal(err)
			}
			if f.text != text || len(f.commands) != 1 || !slices.Equal(f.commands[0], []string{"key", "--clearmodifiers", tc.chord}) {
				t.Fatalf("clipboard %q, commands %v, want %s", f.text, f.commands, tc.chord)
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
		if frame.SourceWidth != 1600 || frame.SourceHeight != 900 || frame.ScreenEpoch != 1 || frame.FrameHash != "0000000000000001" || f.maxWidth != maxWidth || frame.Width != min(maxWidth, 1600) || frame.Height != frame.Width*9/16 || string(frame.ImageJPEG) != "jpeg" {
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
	f.width = 1200 // The next frame sees a VNC resize within the TTL.
	var frame contract.DesktopFrame
	desktopRequest(t, h, "/desktop/frame", nil, 200, &frame)
	check(contract.DesktopActionResult{Stale: true, Reason: "stale screen_epoch", ScreenEpoch: 2})
	a.ScreenEpoch, a.ControlEpoch = 2, 3
	check(contract.DesktopActionResult{Stale: true, Reason: "stale control_epoch", ScreenEpoch: 2})
	if f.queries != 0 || len(f.commands) != 0 {
		t.Fatal("stale input reached X11")
	}
	a.ControlEpoch = 4
	check(contract.DesktopActionResult{Applied: true, Width: 1200, Height: 900, ScreenEpoch: 3})
	check(contract.DesktopActionResult{Stale: true, Reason: "stale screen_epoch", ScreenEpoch: 3})
	if f.queries != 0 || len(f.commands) != 1 || !slices.Equal(f.commands[0], strings.Fields("mousemove 600 450 click 1")) {
		t.Fatal(f.queries, f.commands)
	}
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

func TestDesktopGeometryCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeDesktop{width: 1600, height: 900}
		h := newHandlerWithDesktop("", "test-secret", f)
		act := func(a contract.DesktopAction, queries int, want contract.DesktopActionResult) {
			t.Helper()
			var got contract.DesktopActionResult
			desktopRequest(t, h, "/desktop/act", a, 200, &got)
			if got != want || f.queries != queries {
				t.Fatalf("got %+v and %d geometry queries, want %+v and %d", got, f.queries, want, queries)
			}
		}

		// A cold start needs one query for the whole batch.
		click := contract.DesktopAction{Kind: contract.DesktopClick, X: 500, Y: 500}
		act(click, 1, contract.DesktopActionResult{Applied: true, ScreenEpoch: 2, Width: 1600, Height: 900})
		time.Sleep(geometryTTL / 2)
		act(contract.DesktopAction{Kind: contract.DesktopTypeText, Text: "hello", ScreenEpoch: 2}, 1,
			contract.DesktopActionResult{Applied: true, ScreenEpoch: 3, Width: 1600, Height: 900})
		act(contract.DesktopAction{Kind: contract.DesktopPressKey, Keys: []string{"Return"}, ScreenEpoch: 3}, 1,
			contract.DesktopActionResult{Applied: true, ScreenEpoch: 4, Width: 1600, Height: 900})

		// An unchanged frame renews the TTL using source dimensions.
		var frame contract.DesktopFrame
		desktopRequest(t, h, "/desktop/frame?max_width=320", nil, 200, &frame)
		time.Sleep(geometryTTL / 2)
		click.ScreenEpoch = 4
		act(click, 1, contract.DesktopActionResult{Applied: true, ScreenEpoch: 5, Width: 1600, Height: 900})

		// Hits do not renew the TTL. Known stale input still skips X11
		// after expiry, and the next valid epoch must detect the resize.
		time.Sleep(geometryTTL / 2)
		f.width = 1200
		act(click, 1, contract.DesktopActionResult{Stale: true, Reason: "stale screen_epoch", ScreenEpoch: 5})
		click.ScreenEpoch = 5
		act(click, 2, contract.DesktopActionResult{Stale: true, Reason: "stale screen_epoch", ScreenEpoch: 6})
		if len(f.commands) != 4 {
			t.Fatal("stale input reached X11", f.commands)
		}
		click.ScreenEpoch = 6
		act(click, 2, contract.DesktopActionResult{Applied: true, ScreenEpoch: 7, Width: 1200, Height: 900})
	})
}

func TestDesktopRejectInvalidInput(t *testing.T) {
	f := &fakeDesktop{width: 1600, height: 900}
	h := newHandlerWithDesktop("", "test-secret", f)
	for _, a := range []contract.DesktopAction{
		{Kind: "unknown"},
		{Kind: contract.DesktopOpenApp},
		{Kind: contract.DesktopOpenApp, App: "Browser"},
		{Kind: contract.DesktopOpenApp, App: "google-chrome"},
		{Kind: contract.DesktopOpenApp, App: "terminal -e sh"},
		{Kind: contract.DesktopOpenApp, App: "file_manager; id"},
		{Kind: contract.DesktopWait, WaitMS: -1},
		{Kind: contract.DesktopWait, WaitMS: 99},
		{Kind: contract.DesktopWait, WaitMS: 2001},
		{Kind: contract.DesktopClick, X: -1},
		{Kind: contract.DesktopDoubleClick, Y: 1001},
		{Kind: contract.DesktopRightClick, X: 1001},
		{Kind: contract.DesktopMove, Y: -1},
		{Kind: contract.DesktopDrag, ToX: -1},
		{Kind: contract.DesktopDrag, ToY: 1001},
		{Kind: contract.DesktopScroll, X: -1},
		{Kind: contract.DesktopTypeText, Text: strings.Repeat("𠀀", 2048) + "a"},
		{Kind: contract.DesktopTypeText, Text: "\x00"},
		{Kind: contract.DesktopPressKey},
		{Kind: contract.DesktopPressKey, Keys: []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}},
		{Kind: contract.DesktopPressKey, Keys: []string{"ctrl", "a;ls"}},
		{Kind: contract.DesktopPressKey, Keys: []string{"--repeat"}},
		{Kind: contract.DesktopPressKey, Keys: []string{"ctrl+--repeat"}},
		{Kind: contract.DesktopPressKey, Keys: []string{strings.Repeat("a", 41)}},
	} {
		desktopRequest(t, h, "/desktop/act", a, 400, nil)
	}
	desktopRequest(t, h, "/desktop/control", map[string]any{}, 400, nil)
	if len(f.commands) != 0 {
		t.Fatal("invalid actions reached X11", f.commands)
	}
	f.failClipboard = true
	desktopRequest(t, h, "/desktop/act", contract.DesktopAction{Kind: contract.DesktopTypeText, Text: "中文"}, 500, nil)
	var frame contract.DesktopFrame
	desktopRequest(t, h, "/desktop/frame", nil, 200, &frame)
	if frame.ScreenEpoch != 1 || len(f.commands) != 1 || !slices.Equal(f.commands[0], strings.Fields(releaseCommand)) || len(f.launches) != 0 || f.text != "" {
		t.Fatal(frame, f)
	}
}

func TestDesktopOpenAppMultipleWindows(t *testing.T) {
	// Only 42 accepts focus. The helper can appear on either side of it.
	for _, tc := range []struct {
		name       string
		windows    []string
		focus      string
		wantActive []string
	}{
		{"already focused", []string{"41", "42", "43"}, "42", nil},
		{"helper first", []string{"41", "42"}, "99", []string{"42"}},
		{"helper last", []string{"42", "41"}, "99", []string{"41", "42"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &fakeDesktop{}
				f.onSearch = func(string) ([]string, error) { return tc.windows, nil }
				focus := tc.focus
				f.onFocus = func() string { return focus }
				f.onCommand = func(_ context.Context, args []string) error {
					if args[1] == "42" {
						focus = "42"
					}
					return nil
				}
				d := &desktop{ops: f}
				start := time.Now()
				if err := d.openApp(t.Context(), "browser"); err != nil {
					t.Fatal(err)
				}
				if focus != "42" || len(f.launches) != 0 || time.Since(start) >= 20*time.Millisecond {
					t.Fatal(focus, f.launches, time.Since(start))
				}
				if len(f.commands) != len(tc.wantActive) {
					t.Fatal(f.commands)
				}
				for i, wid := range tc.wantActive {
					if !slices.Equal(f.commands[i], []string{"windowactivate", wid, "windowraise", wid, "windowfocus", wid}) {
						t.Fatal(f.commands[i])
					}
				}
			})
		})
	}
}

func TestDesktopOpenAppReusesWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeDesktop{width: 1600, height: 900}
		f.onSearch = func(class string) ([]string, error) {
			if class != "google-chrome" {
				t.Fatal(class)
			}
			return []string{"42"}, nil
		}
		// A successful windowactivate is not proof of keyboard focus.
		checks := 0
		f.onFocus = func() string {
			checks++
			if len(f.commands) == 2 {
				return "42"
			}
			return ""
		}
		h := newHandlerWithDesktop("", "test-secret", f)
		var frame contract.DesktopFrame
		desktopRequest(t, h, "/desktop/frame", nil, 200, &frame)
		a := contract.DesktopAction{Kind: contract.DesktopOpenApp, App: "browser", ScreenEpoch: frame.ScreenEpoch}
		start := time.Now()
		var got contract.DesktopActionResult
		desktopRequest(t, h, "/desktop/act", a, 200, &got)
		if !got.Applied || got.ScreenEpoch != frame.ScreenEpoch+1 || time.Since(start) != 150*time.Millisecond {
			t.Fatal(got, time.Since(start))
		}
		if len(f.launches) != 0 || len(f.commands) != 2 || checks != 4 {
			t.Fatal(f.launches, f.commands, checks)
		}
		for _, cmd := range f.commands {
			if !slices.Equal(cmd, strings.Fields("windowactivate 42 windowraise 42 windowfocus 42")) {
				t.Fatal(cmd)
			}
		}
		// An immediate resize must be detected even within the old TTL.
		f.width = 1200
		a.ScreenEpoch = got.ScreenEpoch
		desktopRequest(t, h, "/desktop/act", a, 200, &got)
		if !got.Stale || f.queries != 1 || len(f.commands) != 2 {
			t.Fatal(got, f.queries, f.commands)
		}
	})
}

func TestDesktopOpenAppColdStart(t *testing.T) {
	for _, tc := range []struct{ app, command string }{
		{"browser", "google-chrome --window-position=0,0 --window-size=1600,860"},
		{"terminal", "xfce4-terminal"},
		{"file_manager", "thunar"},
	} {
		t.Run(tc.app, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &fakeDesktop{width: 1600, height: 900}
				want := strings.Fields(tc.command)
				searches, checks := 0, 0
				f.onSearch = func(class string) ([]string, error) {
					searches++
					if class != want[0] {
						t.Fatal(class)
					}
					switch searches {
					case 1:
						return nil, errors.New("BadWindow")
					case 2:
						if len(f.launches) != 0 {
							t.Fatal("launched on failed search")
						}
						return nil, nil
					case 3:
						return nil, nil
					case 4:
						return []string{"41"}, nil
					default:
						return []string{"42"}, nil
					}
				}
				f.onFocus = func() string {
					checks++
					// The first window loses focus during the paint settle.
					if checks == 1 {
						return "41"
					}
					return "42"
				}
				d := &desktop{ops: f}
				start := time.Now()
				got, err := d.perform(t.Context(), contract.DesktopAction{Kind: contract.DesktopOpenApp, App: tc.app})
				if err != nil || !got.Applied || got.ScreenEpoch != 2 || time.Since(start) != 1100*time.Millisecond {
					t.Fatal(got, err, time.Since(start))
				}
				if len(f.launches) != 1 || !slices.Equal(f.launches[0], want) || searches != 5 || checks != 4 || len(f.commands) != 2 {
					t.Fatal(f.launches, searches, checks, f.commands)
				}
			})
		})
	}
}

func TestDesktopOpenAppFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeDesktop{width: 1600, height: 900, launchErr: errors.New("launch failed")}
		f.onSearch = func(string) ([]string, error) { return nil, nil }
		d := &desktop{ops: f}
		a := contract.DesktopAction{Kind: contract.DesktopOpenApp, App: "terminal"}
		if got, err := d.perform(t.Context(), a); err != f.launchErr || got.Applied {
			t.Fatal(got, err)
		}
		f.launchErr = nil
		f.onSearch = func(string) ([]string, error) { return []string{"42"}, nil }
		f.onFocus = func() string { return "" }
		start := time.Now()
		got, err := d.perform(t.Context(), a)
		if !errors.Is(err, context.DeadlineExceeded) || got.Applied || time.Since(start) != 5*time.Second || len(f.launches) != 1 {
			t.Fatal(got, err, time.Since(start), f.launches)
		}
	})
}

func TestDesktopWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeDesktop{width: 1600, height: 900}
		h := newHandlerWithDesktop("", "test-secret", f)
		var cold contract.DesktopActionResult
		desktopRequest(t, h, "/desktop/act", contract.DesktopAction{Kind: contract.DesktopWait, WaitMS: 100}, 200, &cold)
		if !cold.Applied || cold.ScreenEpoch != 0 || f.queries != 0 {
			t.Fatal(cold, f.queries)
		}
		var frame contract.DesktopFrame
		desktopRequest(t, h, "/desktop/frame", nil, 200, &frame)
		for _, ms := range []int{100, 750, 2000} {
			start := time.Now()
			a := contract.DesktopAction{Kind: contract.DesktopWait, WaitMS: ms, ScreenEpoch: frame.ScreenEpoch}
			var got contract.DesktopActionResult
			desktopRequest(t, h, "/desktop/act", a, 200, &got)
			if !got.Applied || got.ScreenEpoch != frame.ScreenEpoch || time.Since(start) != time.Duration(ms)*time.Millisecond {
				t.Fatal(got, time.Since(start))
			}
		}
		f.hash = "2222222222222222"
		var after contract.DesktopFrame
		desktopRequest(t, h, "/desktop/frame", nil, 200, &after)
		if after.ScreenEpoch != frame.ScreenEpoch+1 || len(f.commands) != 0 || len(f.launches) != 0 {
			t.Fatal(after, f)
		}
	})
}

func TestDesktopWindowQueries(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("DISPLAY", ":99")
	const xdotool = `#!/bin/sh
[ "$DISPLAY" = :99 ] || exit 2
case "$*" in
    'search --onlyvisible --class ^google-chrome$') printf 'bad\n42\n0\n4294967296\n43\n';;
    'search --onlyvisible --class ^invalid$') echo 0;;
    'search --onlyvisible --class ^xfce4-terminal$') exit 1;;
    'search --onlyvisible --class ^thunar$') echo BadWindow >&2; exit 1;;
    getactivewindow) echo 42;;
    getwindowfocus) echo 43;;
    *) exit 2;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "xdotool"), []byte(xdotool), 0700); err != nil {
		t.Fatal(err)
	}
	ops := x11Ops{}
	if windows, err := ops.visibleWindows(t.Context(), "google-chrome"); err != nil || !slices.Equal(windows, []string{"42", "43"}) {
		t.Fatal(windows, err)
	}
	if windows, err := ops.visibleWindows(t.Context(), "xfce4-terminal"); err != nil || len(windows) != 0 {
		t.Fatal(windows, err)
	}
	if _, err := ops.visibleWindows(t.Context(), "thunar"); err == nil {
		t.Fatal("treated an X11 failure as no matches")
	}
	if _, err := ops.visibleWindows(t.Context(), "invalid"); err == nil {
		t.Fatal("treated invalid window IDs as no matches")
	}
	if ops.focusedWindow(t.Context()) != "" {
		t.Fatal("active window and keyboard focus disagree")
	}
	if got := ops.activeWindowClass(t.Context()); got != "" {
		t.Fatalf("missing xprop returned %q", got)
	}
	const xprop = `#!/bin/sh
[ "$*" = "-id 42 WM_CLASS" ] || exit 2
echo 'WM_CLASS(STRING) = "instance", "Xfce4-terminal"'
`
	if err := os.WriteFile(filepath.Join(dir, "xprop"), []byte(xprop), 0700); err != nil {
		t.Fatal(err)
	}
	if got := ops.activeWindowClass(t.Context()); got != "Xfce4-terminal" {
		t.Fatalf("window class %q", got)
	}
}

func TestDesktopInterruptWaitAndOpenApp(t *testing.T) {
	for _, stage := range []string{"wait", "poll", "paint"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &fakeDesktop{width: 1600, height: 900}
				f.onSearch = func(string) ([]string, error) {
					if stage == "paint" && len(f.launches) == 1 {
						return []string{"42"}, nil
					}
					return nil, nil
				}
				f.onFocus = func() string { return "42" }
				d := &desktop{ops: f}
				a := contract.DesktopAction{Kind: contract.DesktopOpenApp, App: "terminal"}
				if stage == "wait" {
					a = contract.DesktopAction{Kind: contract.DesktopWait, WaitMS: 2000}
				}
				done := make(chan error, 1)
				go func() {
					_, err := d.perform(t.Context(), a)
					done <- err
				}()
				synctest.Wait()
				if stage == "paint" {
					time.Sleep(175 * time.Millisecond)
					synctest.Wait()
					if len(f.commands) != 1 {
						t.Fatal("not settling after activation", f.commands)
					}
				}
				start := time.Now()
				desktopRequest(t, http.HandlerFunc(d.control), "/desktop/control", map[string]int{"control_epoch": 1}, 204, nil)
				if err := <-done; !errors.Is(err, context.Canceled) || time.Since(start) >= 50*time.Millisecond {
					t.Fatal(err, time.Since(start))
				}
				if !slices.Equal(f.commands[len(f.commands)-1], strings.Fields(releaseCommand)) {
					t.Fatal(f.commands)
				}
			})
		})
	}
}

func TestDesktopResetReleasesInterruptedShortcut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeDesktop{width: 1600, height: 900}
		d := &desktop{ops: f}
		for _, a := range []contract.DesktopAction{
			{Kind: contract.DesktopTypeText, Text: "example"},
			{Kind: contract.DesktopPressKey, Keys: []string{"Return"}},
		} {
			if _, err := d.perform(t.Context(), a); err != nil {
				t.Fatal(err)
			}
		}
		f.onCommand = func(ctx context.Context, args []string) error {
			if args[0] == "key" {
				<-ctx.Done()
			}
			return ctx.Err()
		}
		done := make(chan error, 1)
		go func() {
			_, err := d.perform(t.Context(), contract.DesktopAction{Kind: contract.DesktopPressKey, Keys: []string{"ctrl+l"}})
			done <- err
		}()
		synctest.Wait()
		reset := func() {
			desktopRequest(t, http.HandlerFunc(d.control), "/desktop/control", map[string]int{"control_epoch": 1}, 204, nil)
		}
		reset()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if len(f.commands) != 4 || !slices.Equal(f.commands[3], strings.Fields(releaseCommand+" Return+ctrl+l+v")) {
			t.Fatal("missing interrupted or previously pressed keys", f.commands)
		}
		reset()
		if len(f.commands) != 5 || !slices.Equal(f.commands[4], strings.Fields(releaseCommand)) {
			t.Fatal("reset retained previously released keys", f.commands)
		}
	})
}

func TestDesktopPressedKeysBound(t *testing.T) {
	f := &fakeDesktop{}
	d := &desktop{ops: f}
	for i := range maxPressedKeys {
		if err := d.pressKeys(t.Context(), "U"+strconv.Itoa(1000+i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.pressKeys(t.Context(), "ctrl+l"); err != nil {
		t.Fatal(err)
	}
	if len(f.commands) != maxPressedKeys+2 || len(d.pressedKeys) != 2 {
		t.Fatal("expected to release old keys before tracking the next chord")
	}
	release := f.commands[maxPressedKeys]
	if release[0] != "mouseup" || len(strings.Split(release[len(release)-1], "+")) != maxPressedKeys {
		t.Fatal("lost keys at the tracking limit", release)
	}
}

func TestDesktopKeyFailureReleasesWithoutReset(t *testing.T) {
	for _, reason := range []string{"error", "timeout", "cancel"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				f := &fakeDesktop{width: 1600, height: 900}
				f.onCommand = func(cmdCtx context.Context, args []string) error {
					if args[0] == "key" {
						switch reason {
						case "error":
							return errors.New("xdotool failed")
						case "cancel":
							cancel()
						}
						<-cmdCtx.Done()
					} else if cmdCtx.Err() != nil {
						t.Fatal("cleanup reused canceled context")
					}
					return cmdCtx.Err()
				}
				d := &desktop{ops: f}
				_, err := d.perform(ctx, contract.DesktopAction{Kind: contract.DesktopPressKey, Keys: []string{"ctrl", "l"}})
				if err == nil || len(f.commands) != 2 || !slices.Equal(f.commands[1], strings.Fields(releaseCommand+" ctrl+l")) {
					t.Fatal(err, f.commands)
				}
			})
		})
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

func TestDesktopExternalChange(t *testing.T) {
	f := &fakeDesktop{width: 1600, height: 900, hash: "1111111111111111"}
	h := newHandlerWithDesktop("", "test-secret", f)
	var before, after contract.DesktopFrame
	desktopRequest(t, h, "/desktop/frame", nil, 200, &before)
	f.hash = "2222222222222222" // The page changed without a runner action.
	for range 2 {
		desktopRequest(t, h, "/desktop/frame", nil, 200, &after)
		if after.FrameHash != f.hash || after.ScreenEpoch != before.ScreenEpoch+1 {
			t.Fatalf("before %+v after %+v", before, after)
		}
	}
	a := contract.DesktopAction{Kind: contract.DesktopDrag, ScreenEpoch: before.ScreenEpoch}
	var got contract.DesktopActionResult
	desktopRequest(t, h, "/desktop/act", a, 200, &got)
	if got != (contract.DesktopActionResult{Stale: true, Reason: "stale screen_epoch", ScreenEpoch: after.ScreenEpoch}) || len(f.commands) != 0 {
		t.Fatal(got, f.commands)
	}
}

func TestPrimaryCaptureBudgetAfterGateWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if got := primaryCaptureTimeout(ctx); got != 1200*time.Millisecond {
			t.Fatal(got)
		}
		time.Sleep(time.Second)
		if got := primaryCaptureTimeout(ctx); got <= 0 || got > 800*time.Millisecond {
			t.Fatal(got)
		}
		time.Sleep(800 * time.Millisecond)
		if got := primaryCaptureTimeout(ctx); got > 0 {
			t.Fatal("worker would consume fallback reserve", got)
		}
	})
}

func TestDesktopWorkerRecovery(t *testing.T) {
	// Simulate the pipe protocol and scrot without requiring X11 or Pillow.
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir)
	write := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	var img, reply bytes.Buffer
	if err := jpeg.Encode(&img, image.NewGray(image.Rect(0, 0, 320, 180)), nil); err != nil {
		t.Fatal(err)
	}
	if err := binary.Write(&reply, binary.BigEndian, []uint32{1600, 900, uint32(img.Len())}); err != nil {
		t.Fatal(err)
	}
	reply.WriteString("12345678")
	reply.Write(img.Bytes())
	write("reply", reply.Bytes())
	write("scrot", []byte(`#!/bin/sh
[ "$1" = -o ] && cp "$HOME/reply" "$2"
`))
	write("python3", []byte(`#!/bin/sh
if [ "$#" = 5 ]; then
    case "$5" in 320|322) cat "$4";; *) exit 1;; esac
    exit
fi
while read width; do
    case "$width" in
        320) cat "$HOME/reply";;
        321) exec sleep 30;;
        322) touch "$HOME/stalled"; exec sleep 30;;
        *) exit 1;;
    esac
done
`))
	d := &desktop{ops: x11Ops{}}
	defer d.worker.stop()
	capture := func() {
		t.Helper()
		f, err := d.snapshot(t.Context(), 320)
		if err != nil || f.FrameHash != "3132333435363738" || f.ScreenEpoch != 1 || f.Width != 320 || f.Height != 180 || d.width != 1600 || d.height != 900 {
			t.Fatalf("got %dx%d %q epoch %d, err %v", f.Width, f.Height, f.FrameHash, f.ScreenEpoch, err)
		}
	}
	capture()
	first := d.worker.cmd
	capture()
	if first == nil || d.worker.cmd != first {
		t.Fatal("worker was not reused")
	}
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	capture()
	if d.worker.cmd != nil || first.ProcessState == nil {
		t.Fatal("crashed worker not reaped after fallback")
	}
	capture()
	if d.worker.cmd == nil {
		t.Fatal("worker did not restart")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := d.worker.capture(ctx, 321); !errors.Is(err, context.DeadlineExceeded) || d.worker.cmd != nil {
		t.Fatal("hung worker not canceled", err)
	}
	capture()
	t.Run("worker timeout leaves time for scrot", func(t *testing.T) {
		hung := d.worker.cmd
		frame, err := d.snapshot(t.Context(), 322)
		if err != nil || frame.FrameHash != "3132333435363738" || d.worker.cmd != nil || hung.ProcessState == nil {
			t.Fatalf("expected scrot frame after worker timeout, got hash %q, err %v", frame.FrameHash, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "stalled")); err != nil {
			t.Fatal("primary worker did not attempt capture", err)
		}
	})
}

func TestDesktopPerceptualHash(t *testing.T) {
	if err := exec.Command("python3", "-c", "from PIL import Image, ImageGrab; Image.Resampling.BOX").Run(); err != nil {
		t.Skip("Python with Pillow unavailable")
	}
	// No requests on stdin, so the script never accesses a real display.
	cmd := exec.CommandContext(t.Context(), "python3", "-c", captureScript+`
screen = Image.new("RGB", (1600, 900), "white")
emit(screen, 1280)
screen.paste("black", (10, 10, 11, 26))
emit(screen, 320)
screen.paste("black", (100, 100, 300, 200))
emit(screen, 320)
`)
	data, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	r := bytes.NewReader(data)
	hash := func() string {
		t.Helper()
		f, err := readCapture(r)
		if err != nil || len(f.FrameHash) != 16 {
			t.Fatalf("hash %q, error %v", f.FrameHash, err)
		}
		return f.FrameHash
	}
	before, caret, popup := hash(), hash(), hash()
	if before != caret || before == popup {
		t.Fatalf("before %q, caret %q, popup %q", before, caret, popup)
	}
}

type blockedCapture struct {
	fakeDesktop
	started chan struct{}
}

func (b *blockedCapture) capture(ctx context.Context, _ *captureWorker, _ int) (contract.DesktopFrame, error) {
	close(b.started)
	<-ctx.Done()
	return contract.DesktopFrame{}, ctx.Err()
}

func TestDesktopResetDuringCapture(t *testing.T) {
	b := &blockedCapture{started: make(chan struct{})}
	d := &desktop{ops: b}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := d.snapshot(ctx, 1280)
		done <- err
	}()
	<-b.started
	desktopRequest(t, http.HandlerFunc(d.control), "/desktop/control", map[string]int{"control_epoch": 2}, 204, nil)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal("reset waited for capture timeout", err)
	}
	if len(b.commands) != 1 || !slices.Equal(b.commands[0], strings.Fields(releaseCommand)) {
		t.Fatal(b.commands)
	}
}
