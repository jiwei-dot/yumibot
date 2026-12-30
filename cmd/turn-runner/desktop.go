package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image/jpeg"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

type desktopOps interface {
	geometry(context.Context) (int, int, error)
	capture(context.Context, *captureWorker, int) (capturedFrame, error)
	xdotool(context.Context, ...string) error
	clipboard(context.Context, string) error
	visibleWindows(context.Context, string) ([]string, error)
	focusedWindow(context.Context) string
	activeWindowClass(context.Context) string
	launch(context.Context, string, ...string) error
}

// The source dimensions, unlike the JPEG dimensions, are used for input.
type capturedFrame struct {
	contract.DesktopFrame
	sourceWidth, sourceHeight int
}

const geometryTTL = 2 * time.Second

type desktop struct {
	ops        desktopOps
	a11yHelper string

	// Serialize snapshots and actions through completion, including the
	// geometry check. The screen size is independent of the JPEG size.
	initGate      sync.Once
	gate          chan struct{}
	worker        captureWorker
	frameHash     string
	width, height int
	geometryAt    time.Time
	screenEpoch   atomic.Int64 // Also read when an accessibility request times out waiting for the gate.

	// Reset must be able to interrupt an action while it holds the gate.
	controlMu     sync.Mutex
	controlEpoch  int64
	cancelAndWait func()

	// Reset holds controlMu while waiting for the action to finish.
	keysMu      sync.Mutex
	pressedKeys map[string]struct{}
}

func (d *desktop) lock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d.initGate.Do(func() { d.gate = make(chan struct{}, 1) })
	select {
	case d.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *desktop) unlock() { <-d.gate }

func (d *desktop) observe(width, height int, hash string) {
	// Count a resize and a simultaneous visual change once. Geometry-only
	// checks before actions must preserve the last observed hash.
	changed := hash != "" && d.frameHash != "" && hash != d.frameHash
	if d.width != width || d.height != height || changed {
		d.screenEpoch.Add(1)
	}
	d.width, d.height = width, height
	d.geometryAt = time.Now()
	if hash != "" {
		d.frameHash = hash
	}
}

func (d *desktop) frame(w http.ResponseWriter, r *http.Request) {
	maxWidth, err := strconv.Atoi(r.URL.Query().Get("max_width"))
	if err != nil {
		maxWidth = 1280
	}
	frame, err := d.snapshot(r.Context(), min(1920, max(320, maxWidth)))
	if err != nil {
		http.Error(w, "desktop capture failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(frame)
}

func (d *desktop) snapshot(ctx context.Context, maxWidth int) (contract.DesktopFrame, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := d.lock(ctx); err != nil {
		return contract.DesktopFrame{}, err
	}
	defer d.unlock()
	frame, err := d.ops.capture(ctx, &d.worker, maxWidth)
	if err != nil {
		return contract.DesktopFrame{}, err
	}
	d.observe(frame.sourceWidth, frame.sourceHeight, frame.FrameHash)
	frame.ScreenEpoch = d.screenEpoch.Load()
	return frame.DesktopFrame, nil
}

func (d *desktop) a11y(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 600*time.Millisecond)
	defer cancel()
	tree := contract.DesktopA11yTree{Reason: "desktop busy"}
	if d.lock(ctx) == nil {
		tree = readA11y(ctx, d.a11yHelper)
		tree.ScreenEpoch = d.screenEpoch.Load()
		d.unlock()
	} else {
		tree.ScreenEpoch = d.screenEpoch.Load()
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(tree)
}

func readA11y(ctx context.Context, helper string) contract.DesktopA11yTree {
	cmd := desktopCommand(ctx, helper)
	// Stop the inspector and its descendants together, including any process
	// still holding the output pipe after a timeout.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 10 * time.Millisecond
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return contract.DesktopA11yTree{Reason: "accessibility helper timed out"}
	}
	if err != nil {
		return contract.DesktopA11yTree{Reason: "accessibility helper unavailable"}
	}
	var tree contract.DesktopA11yTree
	if json.Unmarshal(out, &tree) != nil || (!tree.Available && tree.Reason == "") {
		return contract.DesktopA11yTree{Reason: "invalid accessibility response"}
	}
	for i := range tree.Elements {
		e := &tree.Elements[i]
		if e.Sensitive || strings.EqualFold(e.Role, "password text") {
			e.Value, e.Sensitive = "", true
		}
	}
	return tree
}

func decodeDesktop(w http.ResponseWriter, r *http.Request, v any) bool {
	// JSON escaping can expand each of the 8192 input bytes to six bytes.
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil || json.Unmarshal(data, v) != nil {
		http.Error(w, "invalid desktop request", http.StatusBadRequest)
		return false
	}
	return true
}

var errInvalidAction = errors.New("invalid desktop action")

func (d *desktop) act(w http.ResponseWriter, r *http.Request) {
	var a contract.DesktopAction
	if !decodeDesktop(w, r, &a) {
		return
	}
	result, err := d.perform(r.Context(), a)
	if err == errInvalidAction {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, "desktop action failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func (d *desktop) perform(ctx context.Context, a contract.DesktopAction) (result contract.DesktopActionResult, err error) {
	if err := d.lock(ctx); err != nil {
		return contract.DesktopActionResult{}, err
	}
	defer d.unlock()
	stale := func(reason string) contract.DesktopActionResult {
		return contract.DesktopActionResult{Stale: true, Reason: reason, ScreenEpoch: d.screenEpoch.Load()}
	}
	d.controlMu.Lock()
	if a.ControlEpoch < d.controlEpoch {
		d.controlMu.Unlock()
		return stale("stale control_epoch"), nil
	}
	d.controlEpoch = a.ControlEpoch
	timeout := 5 * time.Second
	if a.Kind == contract.DesktopOpenApp {
		// Leave room for the geometry check and paint after the focus deadline.
		timeout = appFocusTimeout + time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	done := make(chan struct{})
	d.cancelAndWait = func() {
		cancel()
		<-done
	}
	d.controlMu.Unlock()
	defer func() {
		cancel()
		close(done)
		d.controlMu.Lock()
		// A concurrent reset owns cleanup if it already waited for us.
		if d.cancelAndWait != nil && err != nil && err != errInvalidAction {
			d.releaseInput()
		}
		d.cancelAndWait = nil
		d.controlMu.Unlock()
	}()

	// Reject known stale input without even querying X11.
	mismatch := func() bool {
		epoch := d.screenEpoch.Load()
		return a.ScreenEpoch > 0 && epoch > 0 && a.ScreenEpoch != epoch
	}
	if mismatch() {
		return stale("stale screen_epoch"), nil
	}
	// Frames already report the root window size. Between frames, poll
	// for VNC resizes without extending the TTL on each action. A pure
	// wait needs no X11 input and should not establish a screen epoch.
	if a.Kind != contract.DesktopWait && time.Since(d.geometryAt) >= geometryTTL {
		width, height, err := d.ops.geometry(ctx)
		if err != nil {
			return contract.DesktopActionResult{}, err
		}
		d.observe(width, height, "")
		if mismatch() {
			return stale("stale screen_epoch"), nil
		}
	}
	if err := d.execute(ctx, a); err != nil {
		return contract.DesktopActionResult{}, err
	}
	if a.Kind != contract.DesktopWait {
		d.screenEpoch.Add(1)
	}
	if a.Kind == contract.DesktopOpenApp {
		d.geometryAt = time.Time{}
	}
	return contract.DesktopActionResult{Applied: true, ScreenEpoch: d.screenEpoch.Load(), Width: d.width, Height: d.height}, nil
}

func (d *desktop) control(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Epoch *int64 `json:"control_epoch"`
	}
	if !decodeDesktop(w, r, &req) {
		return
	}
	if req.Epoch == nil {
		http.Error(w, "missing control_epoch", http.StatusBadRequest)
		return
	}
	d.controlMu.Lock()
	if *req.Epoch >= d.controlEpoch {
		d.controlEpoch = *req.Epoch
		if d.cancelAndWait != nil {
			d.cancelAndWait()
			d.cancelAndWait = nil
		}
		d.releaseInput()
	}
	d.controlMu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// Finish cleanup before the next action starts, even after caller cancellation.
func (d *desktop) releaseInput() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = d.releaseAll(ctx)
}

func (d *desktop) releaseAll(ctx context.Context) error {
	d.keysMu.Lock()
	defer d.keysMu.Unlock()
	return d.releaseAllLocked(ctx)
}

func (d *desktop) releaseAllLocked(ctx context.Context) error {
	// The default inter-key delay adds 84 ms to every control interrupt.
	args := []string{"mouseup", "1", "mouseup", "2", "mouseup", "3",
		"keyup", "--delay", "0", "Shift_L", "Shift_R", "Control_L", "Control_R", "Alt_L", "Alt_R", "Super_L"}
	if len(d.pressedKeys) > 0 {
		// Keep the chord in one argument so tokens cannot become xdotool commands.
		args = append(args, strings.Join(slices.Sorted(maps.Keys(d.pressedKeys)), "+"))
	}
	if err := d.ops.xdotool(ctx, args...); err != nil {
		return err // A canceled release can still be retried during cleanup.
	}
	clear(d.pressedKeys)
	return nil
}

const maxPressedKeys = 256

func (d *desktop) pressKeys(ctx context.Context, chord string) error {
	if err := d.trackKeys(ctx, strings.Split(chord, "+")); err != nil {
		return err
	}
	return d.ops.xdotool(ctx, "key", "--clearmodifiers", chord)
}

func (d *desktop) trackKeys(ctx context.Context, keys []string) error {
	for _, key := range keys {
		if key == "" || strings.HasPrefix(key, "-") {
			return errInvalidAction
		}
	}
	d.keysMu.Lock()
	defer d.keysMu.Unlock()
	// A validated chord fits by itself (at most 8 strings of 40 bytes).
	// Flush prior keys instead of evicting a key that may still be down.
	if len(d.pressedKeys)+len(keys) > maxPressedKeys {
		if err := d.releaseAllLocked(ctx); err != nil {
			return err
		}
	}
	if d.pressedKeys == nil {
		d.pressedKeys = make(map[string]struct{})
	}
	for _, key := range keys {
		d.pressedKeys[key] = struct{}{}
	}
	return nil
}

var keyToken = regexp.MustCompile(`^[A-Za-z0-9_+:-]{1,40}$`)

func pixel(n, size int) string {
	return strconv.Itoa(min((n*size+500)/1000, size-1))
}

func (d *desktop) execute(ctx context.Context, a contract.DesktopAction) error {
	switch a.Kind {
	case contract.DesktopOpenApp:
		return d.openApp(ctx, a.App)
	case contract.DesktopWait:
		if a.WaitMS < 100 || a.WaitMS > 2000 {
			return errInvalidAction
		}
		return desktopWait(ctx, time.Duration(a.WaitMS)*time.Millisecond)
	case contract.DesktopTypeText:
		text := strings.ReplaceAll(a.Text, "\x00", "")
		if len(text) == 0 || len(text) > 8192 {
			return errInvalidAction
		}
		if err := d.ops.clipboard(ctx, text); err != nil {
			return err
		}
		// In a shell Ctrl+V quotes the next key, including Return.
		switch strings.ToLower(d.ops.activeWindowClass(ctx)) {
		case "xfce4-terminal", "gnome-terminal", "gnome-terminal-server", "xterm", "urxvt",
			"konsole", "kitty", "alacritty", "terminator", "tilix", "foot", "wezterm",
			"org.wezfurlong.wezterm", "lxterminal":
			return d.pressKeys(ctx, "ctrl+shift+v")
		}
		return d.pressKeys(ctx, "ctrl+v")
	case contract.DesktopPressKey:
		if len(a.Keys) == 0 || len(a.Keys) > 8 {
			return errInvalidAction
		}
		for _, key := range a.Keys {
			if !keyToken.MatchString(key) {
				return errInvalidAction
			}
		}
		return d.pressKeys(ctx, strings.Join(a.Keys, "+"))
	case contract.DesktopReleaseAll:
		return d.releaseAll(ctx)
	}

	if a.X < 0 || a.X > 1000 || a.Y < 0 || a.Y > 1000 {
		return errInvalidAction
	}
	args := []string{"mousemove", pixel(a.X, d.width), pixel(a.Y, d.height)}
	switch a.Kind {
	case contract.DesktopClick:
		args = append(args, "click", "1")
	case contract.DesktopDoubleClick:
		args = append(args, "click", "--repeat", "2", "--delay", "80", "1")
	case contract.DesktopRightClick:
		args = append(args, "click", "3")
	case contract.DesktopMove:
	case contract.DesktopDrag:
		if a.ToX < 0 || a.ToX > 1000 || a.ToY < 0 || a.ToY > 1000 {
			return errInvalidAction
		}
		args = append(args, "mousedown", "1", "mousemove", pixel(a.ToX, d.width), pixel(a.ToY, d.height), "mouseup", "1")
	case contract.DesktopScroll:
		if a.X == 0 && a.Y == 0 {
			args = nil
		}
		ticks, button := min(12, max(-12, a.DeltaY)), "5"
		if ticks < 0 {
			ticks, button = -ticks, "4"
		}
		args = append(args, "click", "--repeat", strconv.Itoa(max(1, ticks)), button)
	default:
		return errInvalidAction
	}
	return d.ops.xdotool(ctx, args...)
}

func desktopWait(ctx context.Context, duration time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(duration):
		return nil
	}
}

const appFocusTimeout = 5 * time.Second

func (d *desktop) openApp(ctx context.Context, app string) error {
	var class string
	var args []string
	switch app {
	case "browser":
		class = "google-chrome"
		args = []string{"--window-position=0,0", "--window-size=1600,860"}
	case "terminal":
		class = "xfce4-terminal"
	case "file_manager":
		class = "thunar"
	default:
		return errInvalidAction
	}

	poll, cancel := context.WithTimeout(ctx, appFocusTimeout)
	defer cancel()
	launched := false
	for poll.Err() == nil {
		// A window can vanish during X11 enumeration. Only a successful
		// search with no matches is grounds to launch a new process.
		windows, err := d.ops.visibleWindows(poll, class)
		if err == nil && len(windows) == 0 && !launched {
			if err := d.ops.launch(poll, class, args...); err != nil {
				return err
			}
			launched = true
		} else if err == nil && len(windows) > 0 {
			if !launched && slices.Contains(windows, d.ops.focusedWindow(poll)) {
				return poll.Err()
			}
			// Chrome helpers can share the class but reject focus. Try all
			// matches, last first, before waiting for another search.
			for _, wid := range slices.Backward(windows) {
				if err := poll.Err(); err != nil {
					return err
				}
				err := d.ops.xdotool(poll, "windowactivate", wid, "windowraise", wid, "windowfocus", wid)
				if err != nil || d.ops.focusedWindow(poll) != wid {
					continue
				}
				if !launched {
					return poll.Err()
				}
				// A startup window may disappear or lose focus while painting.
				if err := desktopWait(ctx, 250*time.Millisecond); err != nil {
					return err
				}
				if d.ops.focusedWindow(ctx) == wid {
					return ctx.Err()
				}
			}
		}
		if err := desktopWait(poll, 150*time.Millisecond); err != nil {
			return err
		}
	}
	return poll.Err()
}

type x11Ops struct{}

func desktopCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = childEnv()
	return cmd
}

var dimensions = regexp.MustCompile(`(?m)^\s*dimensions:\s+([0-9]+)x([0-9]+)\s+pixels`)

func (x11Ops) geometry(ctx context.Context) (int, int, error) {
	out, err := desktopCommand(ctx, "xdpyinfo").Output()
	if err != nil {
		return 0, 0, err
	}
	m := dimensions.FindSubmatch(out)
	if m != nil {
		w, errW := strconv.Atoi(string(m[1]))
		h, errH := strconv.Atoi(string(m[2]))
		if errW == nil && errH == nil && w > 0 && h > 0 {
			return w, h, nil
		}
	}
	return 0, 0, errors.New("invalid X11 dimensions")
}

// Both paths hash the original pixels, before resizing or JPEG compression.
// Pillow's XCB backend reads the root window directly, without a subprocess.
const captureScript = `
import hashlib, io, os, struct, sys
from PIL import Image

def emit(image, width):
    if image.mode != "RGB":
        image = image.convert("RGB")
    grid = image.convert("L").resize((32, 18), Image.Resampling.BOX)
    digest = hashlib.blake2b(bytes(v >> 3 for v in grid.tobytes()), digest_size=8).digest()
    source = image.size
    if image.width > width:
        height = max(1, round(image.height * width / image.width))
        image = image.resize((width, height), Image.Resampling.BILINEAR)
    buf = io.BytesIO()
    image.save(buf, "JPEG", quality=72)
    data = buf.getbuffer()
    out = sys.stdout.buffer
    out.write(struct.pack(">III8s", *source, len(data), digest))
    out.write(data)
    out.flush()

if len(sys.argv) > 1:
    with Image.open(sys.argv[1]) as image:
        emit(image, int(sys.argv[2]))
else:
    from PIL import ImageGrab
    for line in sys.stdin:
        emit(ImageGrab.grab(xdisplay=os.environ["DISPLAY"]), int(line))
`

func readCapture(r io.Reader) (capturedFrame, error) {
	var header struct {
		Width, Height, Length uint32
		Hash                  [8]byte
	}
	if err := binary.Read(r, binary.BigEndian, &header); err != nil {
		return capturedFrame{}, err
	}
	if header.Width == 0 || header.Height == 0 || header.Length > 12<<20 {
		return capturedFrame{}, errors.New("invalid desktop capture header")
	}
	data := make([]byte, header.Length)
	if _, err := io.ReadFull(r, data); err != nil {
		return capturedFrame{}, err
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return capturedFrame{}, err
	}
	return capturedFrame{
		sourceWidth: int(header.Width), sourceHeight: int(header.Height),
		DesktopFrame: contract.DesktopFrame{
			Width: cfg.Width, Height: cfg.Height, ImageJPEG: data,
			FrameHash: hex.EncodeToString(header.Hash[:]),
		},
	}, nil
}

// One worker per desktop, used only under the snapshot/action gate.
type captureWorker struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out io.ReadCloser
}

func (w *captureWorker) start() error {
	cmd := desktopCommand(context.Background(), "python3", "-I", "-c", captureScript)
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	w.cmd, w.in, w.out = cmd, in, out
	return nil
}

func (w *captureWorker) stop() {
	if w.cmd != nil {
		_ = w.cmd.Process.Kill()
		_ = w.cmd.Wait()
		*w = captureWorker{}
	}
}

func (w *captureWorker) capture(ctx context.Context, maxWidth int) (capturedFrame, error) {
	if w.cmd == nil {
		if err := w.start(); err != nil {
			return capturedFrame{}, err
		}
	}
	// Killing the worker unblocks either pipe. Never reuse a stream after
	// cancellation or a partial reply, even if the next request has the same width.
	process := w.cmd.Process
	stop := context.AfterFunc(ctx, func() { _ = process.Kill() })
	_, err := io.WriteString(w.in, strconv.Itoa(maxWidth)+"\n")
	var frame capturedFrame
	if err == nil {
		frame, err = readCapture(w.out)
	}
	if !stop() {
		err = ctx.Err()
	}
	if err != nil {
		w.stop()
	}
	return frame, err
}

func primaryCaptureTimeout(ctx context.Context) time.Duration {
	const workerLimit = 1200 * time.Millisecond
	// Allow time to kill and reap the worker before scrot's 1.2s reserve.
	const fallbackReserve = 1200*time.Millisecond + 50*time.Millisecond
	if deadline, ok := ctx.Deadline(); ok {
		// Waiting for the desktop gate already spent part of the snapshot budget.
		return min(workerLimit, time.Until(deadline)-fallbackReserve)
	}
	return workerLimit
}

func (x11Ops) capture(ctx context.Context, worker *captureWorker, maxWidth int) (capturedFrame, error) {
	if timeout := primaryCaptureTimeout(ctx); timeout > 0 {
		primary, cancel := context.WithTimeout(ctx, timeout)
		frame, err := worker.capture(primary, maxWidth)
		cancel()
		if err == nil {
			return frame, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return capturedFrame{}, err
	}
	// XCB unavailable, worker crashed or timed out. Retry the worker on
	// the next snapshot, using the remaining deadline for scrot this time.
	f, err := os.CreateTemp("", "desktop-*.png")
	if err != nil {
		return capturedFrame{}, err
	}
	defer os.Remove(f.Name())
	if err := f.Close(); err != nil {
		return capturedFrame{}, err
	}
	if err := desktopCommand(ctx, "scrot", "-o", f.Name()).Run(); err != nil {
		return capturedFrame{}, err
	}
	data, err := desktopCommand(ctx, "python3", "-I", "-c", captureScript, f.Name(), strconv.Itoa(maxWidth)).Output()
	if err != nil {
		return capturedFrame{}, err
	}
	return readCapture(bytes.NewReader(data))
}

func (x11Ops) xdotool(ctx context.Context, args ...string) error {
	return desktopCommand(ctx, "xdotool", args...).Run()
}

func (x11Ops) visibleWindows(ctx context.Context, class string) ([]string, error) {
	out, err := desktopCommand(ctx, "xdotool", "search", "--onlyvisible", "--class", "^"+class+"$").Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 && len(exit.Stderr) == 0 {
			return nil, nil // No matches.
		}
		return nil, err
	}
	var windows []string
	for line := range strings.Lines(string(out)) {
		wid := strings.TrimSpace(line)
		if n, err := strconv.ParseUint(wid, 10, 32); err == nil && n != 0 {
			windows = append(windows, strconv.FormatUint(n, 10))
		}
	}
	if len(windows) == 0 {
		return nil, errors.New("invalid X11 window ID")
	}
	return windows, nil
}

func activeWindowID(ctx context.Context) string {
	active, err := desktopCommand(ctx, "xdotool", "getactivewindow").Output()
	if err != nil {
		return ""
	}
	return string(bytes.TrimSpace(active))
}

func (x11Ops) focusedWindow(ctx context.Context) string {
	active := activeWindowID(ctx)
	if active == "" {
		return ""
	}
	focus, err := desktopCommand(ctx, "xdotool", "getwindowfocus").Output()
	if err != nil || active != strings.TrimSpace(string(focus)) {
		return ""
	}
	return active
}

// The sandbox's xdotool lacks getwindowclassname. WM_CLASS contains the
// instance name first and the application class second.
var windowClass = regexp.MustCompile(`^WM_CLASS\(STRING\) = ".*", "([^"]+)"$`)

func (x11Ops) activeWindowClass(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	id := activeWindowID(ctx)
	if id == "" {
		return ""
	}
	out, err := desktopCommand(ctx, "xprop", "-id", id, "WM_CLASS").Output()
	if err != nil {
		return ""
	}
	match := windowClass.FindSubmatch(bytes.TrimSpace(out))
	if match == nil {
		return ""
	}
	return string(match[1])
}

func (x11Ops) launch(ctx context.Context, name string, args ...string) error {
	// Once started, the application belongs to the desktop session and
	// must survive both action cancellation and turn process-group cleanup.
	cmd := exec.Command(name, args...)
	cmd.Env = childEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

func (x11Ops) clipboard(ctx context.Context, text string) error {
	cmd := desktopCommand(ctx, "xclip", "-selection", "clipboard", "-i")
	cmd.Stdin = strings.NewReader(text)
	// Leave stdout and stderr nil so the forked selection owner inherits
	// /dev/null instead of keeping os/exec's output pipes open.
	return cmd.Run()
}
