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
}

func (f *fakeDesktop) geometry(context.Context) (int, int, error) {
	f.queries++
	return f.width, f.height, nil
}

func (f *fakeDesktop) capture(_ context.Context, _ *captureWorker, maxWidth int) (capturedFrame, error) {
	f.maxWidth = maxWidth
	width := min(maxWidth, f.width)
	if f.hash == "" {
		f.hash = "0000000000000001"
	}
	return capturedFrame{
		sourceWidth: f.width, sourceHeight: f.height,
		DesktopFrame: contract.DesktopFrame{
			Width: width, Height: f.height * width / f.width, FrameHash: f.hash, ImageJPEG: []byte("jpeg"),
		},
	}, nil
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

func TestDesktopEpochs(t *testing.T) {
	f := &fakeDesktop{width: 1600, height: 900}
	h := newHandlerWithDesktop("", "test-secret", f)
	for query, maxWidth := range map[string]int{"": 1280, "?max_width=1": 320, "?max_width=960": 960, "?max_width=2500": 1920} {
		var frame contract.DesktopFrame
		desktopRequest(t, h, "/desktop/frame"+query, nil, 200, &frame)
		if frame.ScreenEpoch != 1 || frame.FrameHash != "0000000000000001" || f.maxWidth != maxWidth || frame.Width != min(maxWidth, 1600) || frame.Height != frame.Width*9/16 || string(frame.ImageJPEG) != "jpeg" {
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
    [ "$5" = 320 ] && cat "$4"
    exit
fi
while read width; do
    case "$width" in
        320) cat "$HOME/reply";;
        321) exec sleep 30;;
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
	if _, err := d.snapshot(ctx, 321); !errors.Is(err, context.DeadlineExceeded) || d.worker.cmd != nil {
		t.Fatal("hung worker not canceled", err)
	}
	capture()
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

func (b *blockedCapture) capture(ctx context.Context, _ *captureWorker, _ int) (capturedFrame, error) {
	close(b.started)
	<-ctx.Done()
	return capturedFrame{}, ctx.Err()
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
