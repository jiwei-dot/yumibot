package live

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/draw"
	"image/jpeg"
	"slices"
	"strings"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

var errCaptureBlocked = errors.New("desktop capture blocked for privacy")

// safeCapture is the image boundary for both sideband and MCP. Never return a
// partial frame on error, even when the error is in the accessibility pass.
func (s *session) safeCapture(ctx context.Context, width int) (contract.DesktopFrame, contract.DesktopA11yTree, error) {
	epoch := s.epoch.Load()
	frame, err := s.desktop.CaptureDesktop(ctx, width)
	if err != nil || len(frame.ImageJPEG) == 0 {
		return contract.DesktopFrame{}, contract.DesktopA11yTree{}, errVision
	}
	var tree contract.DesktopA11yTree
	if client, ok := s.desktop.(contract.A11yDesktopClient); ok {
		// An unavailable bridge is a supported pixel-only desktop. Even a
		// partial response must be checked for reported sensitive controls.
		tree, err = client.InspectA11y(ctx)
		if err != nil {
			tree.Available = false
		}
	}
	if ctx.Err() != nil || s.epoch.Load() != epoch {
		return contract.DesktopFrame{}, contract.DesktopA11yTree{}, context.Canceled
	}
	// A failed privacy check also revokes a prior observation, even if the
	// visual hash missed a small focus change and the screen epoch is equal.
	blocked := func() (contract.DesktopFrame, contract.DesktopA11yTree, error) {
		s.mu.Lock()
		if v := s.snapshots; v != nil && v.epoch == epoch {
			s.snapshots = nil
		}
		s.mu.Unlock()
		return contract.DesktopFrame{}, contract.DesktopA11yTree{}, errCaptureBlocked
	}
	if tree.ScreenEpoch != 0 && tree.ScreenEpoch != frame.ScreenEpoch {
		return blocked()
	}
	tree.Elements = slices.Clone(tree.Elements)
	var masks []image.Rectangle
	for i := range tree.Elements {
		e := &tree.Elements[i]
		if !e.Sensitive && !strings.Contains(strings.ToLower(e.Role), "password") {
			continue
		}
		e.Sensitive, e.Name, e.Value = true, "", ""
		rect, ok := sensitiveRect(frame, e.Bounds)
		if e.Focused || !ok {
			return blocked()
		}
		masks = append(masks, rect)
	}
	if len(masks) != 0 && !maskJPEG(&frame, masks) {
		return blocked()
	}
	if !tree.Available && len(masks) == 0 {
		tree = contract.DesktopA11yTree{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil || s.epoch.Load() != epoch {
		return contract.DesktopFrame{}, contract.DesktopA11yTree{}, context.Canceled
	}
	if v := s.snapshots; v != nil && v.screen != frame.ScreenEpoch {
		s.snapshots = nil
	}
	return frame, tree, nil
}

func sensitiveRect(f contract.DesktopFrame, bounds [4]int) (image.Rectangle, bool) {
	sw, sh := f.SourceWidth, f.SourceHeight
	x, y, w, h := bounds[0], bounds[1], bounds[2], bounds[3]
	// Reject ambiguous geometry, including overflowing and off-screen boxes.
	if sw <= 0 || sh <= 0 || sw > 65535 || sh > 65535 ||
		f.Width <= 0 || f.Height <= 0 || f.Width > sw || f.Height > sh ||
		x < 0 || y < 0 || w <= 0 || h <= 0 || x > sw-w || y > sh-h {
		return image.Rectangle{}, false
	}
	// Round outwards and cover interpolation at the edges in JPEG pixels.
	const pad = 4
	return image.Rect(x*f.Width/sw-pad, y*f.Height/sh-pad,
		((x+w)*f.Width+sw-1)/sw+pad, ((y+h)*f.Height+sh-1)/sh+pad), true
}

func maskJPEG(frame *contract.DesktopFrame, masks []image.Rectangle) bool {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(frame.ImageJPEG))
	if err != nil || cfg.Width != frame.Width || cfg.Height != frame.Height || cfg.Width*cfg.Height > 16<<20 {
		return false
	}
	src, err := jpeg.Decode(bytes.NewReader(frame.ImageJPEG))
	if err != nil {
		return false
	}
	dst := image.NewRGBA(src.Bounds())
	draw.Draw(dst, dst.Bounds(), src, image.Point{}, draw.Src)
	for _, rect := range masks {
		draw.Draw(dst, rect, image.Black, image.Point{}, draw.Src)
	}
	var buf bytes.Buffer
	if jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 90}) != nil {
		return false
	}
	frame.ImageJPEG = buf.Bytes()
	digest := sha256.Sum256(frame.ImageJPEG)
	frame.FrameHash = hex.EncodeToString(digest[:])
	return true
}
