package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

type desktopOps interface {
	geometry(context.Context) (int, int, error)
	capture(context.Context, int) (contract.DesktopFrame, error)
	xdotool(context.Context, ...string) error
	clipboard(context.Context, string) error
}

type desktop struct {
	ops desktopOps

	// Serialize snapshots and actions through completion, including the
	// geometry check. The screen size is independent of the JPEG size.
	mu            sync.Mutex
	width, height int
	screenEpoch   int64

	// Reset must be able to interrupt an action while it holds mu.
	controlMu     sync.Mutex
	controlEpoch  int64
	cancelAndWait func()
}

func (d *desktop) refresh(ctx context.Context) error {
	width, height, err := d.ops.geometry(ctx)
	if err != nil {
		return err
	}
	if d.width != width || d.height != height {
		d.width, d.height = width, height
		d.screenEpoch++
	}
	return nil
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
	d.mu.Lock()
	defer d.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := d.refresh(ctx); err != nil {
		return contract.DesktopFrame{}, err
	}
	frame, err := d.ops.capture(ctx, maxWidth)
	frame.ScreenEpoch = d.screenEpoch
	return frame, err
}

func decodeDesktop(w http.ResponseWriter, r *http.Request, v any) bool {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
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

func (d *desktop) perform(ctx context.Context, a contract.DesktopAction) (contract.DesktopActionResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	stale := func(reason string) contract.DesktopActionResult {
		return contract.DesktopActionResult{Stale: true, Reason: reason, ScreenEpoch: d.screenEpoch}
	}
	d.controlMu.Lock()
	if a.ControlEpoch < d.controlEpoch {
		d.controlMu.Unlock()
		return stale("stale control_epoch"), nil
	}
	d.controlEpoch = a.ControlEpoch
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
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
		d.cancelAndWait = nil
		d.controlMu.Unlock()
	}()

	// Reject known stale input without even querying X11. Refresh before
	// using otherwise valid coordinates in case VNC resized the screen.
	mismatch := func() bool {
		return a.ScreenEpoch > 0 && d.screenEpoch > 0 && a.ScreenEpoch != d.screenEpoch
	}
	if mismatch() {
		return stale("stale screen_epoch"), nil
	}
	if err := d.refresh(ctx); err != nil {
		return contract.DesktopActionResult{}, err
	}
	if mismatch() {
		return stale("stale screen_epoch"), nil
	}
	if err := d.execute(ctx, a); err != nil {
		return contract.DesktopActionResult{}, err
	}
	d.screenEpoch++
	return contract.DesktopActionResult{Applied: true, ScreenEpoch: d.screenEpoch, Width: d.width, Height: d.height}, nil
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
		}
		// Finish releasing input before another action can start, even
		// when the caller disconnects during the reset.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = d.releaseAll(ctx)
		cancel()
	}
	d.controlMu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (d *desktop) releaseAll(ctx context.Context) error {
	return d.ops.xdotool(ctx, "mouseup", "1", "mouseup", "2", "mouseup", "3",
		"keyup", "Shift_L", "Shift_R", "Control_L", "Control_R", "Alt_L", "Alt_R", "Super_L")
}

var keyToken = regexp.MustCompile(`^[A-Za-z0-9_+:-]{1,40}$`)

func pixel(n, size int) string {
	return strconv.Itoa(min((n*size+500)/1000, size-1))
}

func (d *desktop) execute(ctx context.Context, a contract.DesktopAction) error {
	switch a.Kind {
	case contract.DesktopTypeText:
		text := strings.ReplaceAll(a.Text, "\x00", "")
		if len(text) == 0 || len(text) > 2000 {
			return errInvalidAction
		}
		if err := d.ops.clipboard(ctx, text); err != nil {
			return err
		}
		return d.ops.xdotool(ctx, "key", "--clearmodifiers", "ctrl+v")
	case contract.DesktopPressKey:
		if len(a.Keys) == 0 || len(a.Keys) > 5 {
			return errInvalidAction
		}
		for _, key := range a.Keys {
			if !keyToken.MatchString(key) || strings.HasPrefix(key, "-") {
				return errInvalidAction
			}
		}
		return d.ops.xdotool(ctx, "key", "--clearmodifiers", strings.Join(a.Keys, "+"))
	case contract.DesktopReleaseAll:
		return d.releaseAll(ctx)
	}

	if a.X < 0 || a.X > 1000 || a.Y < 0 || a.Y > 1000 {
		return errInvalidAction
	}
	args := []string{"mousemove", "--sync", pixel(a.X, d.width), pixel(a.Y, d.height)}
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
		args = append(args, "mousedown", "1", "mousemove", "--sync", pixel(a.ToX, d.width), pixel(a.ToY, d.height), "mouseup", "1")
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

const resizeJPEG = `
import sys
from PIL import Image

with Image.open(sys.argv[1]) as image:
    width = int(sys.argv[2])
    if image.width > width:
        height = max(1, round(image.height * width / image.width))
        image = image.resize((width, height), Image.Resampling.BILINEAR)
    image.convert("RGB").save(sys.stdout.buffer, "JPEG", quality=72)
`

func (x11Ops) capture(ctx context.Context, maxWidth int) (contract.DesktopFrame, error) {
	var frame contract.DesktopFrame
	f, err := os.CreateTemp("", "desktop-*.png")
	if err != nil {
		return frame, err
	}
	defer os.Remove(f.Name())
	if err := f.Close(); err != nil {
		return frame, err
	}
	if err := desktopCommand(ctx, "scrot", "-o", f.Name()).Run(); err != nil {
		return frame, err
	}
	data, err := desktopCommand(ctx, "python3", "-I", "-c", resizeJPEG, f.Name(), strconv.Itoa(maxWidth)).Output()
	if err != nil {
		return frame, err
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return frame, err
	}
	return contract.DesktopFrame{Width: cfg.Width, Height: cfg.Height, ImageJPEG: data}, nil
}

func (x11Ops) xdotool(ctx context.Context, args ...string) error {
	return desktopCommand(ctx, "xdotool", args...).Run()
}

func (x11Ops) clipboard(ctx context.Context, text string) error {
	cmd := desktopCommand(ctx, "xclip", "-selection", "clipboard", "-i")
	cmd.Stdin = strings.NewReader(text)
	// Leave stdout and stderr nil so the forked selection owner inherits
	// /dev/null instead of keeping os/exec's output pipes open.
	return cmd.Run()
}
