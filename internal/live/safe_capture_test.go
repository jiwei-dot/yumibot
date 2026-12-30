package live

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/draw"
	"image/jpeg"
	"math"
	"testing"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

func captureFixture(t *testing.T) (*session, *accessibleDesktop) {
	t.Helper()
	src := image.NewRGBA(image.Rect(0, 0, 240, 120))
	draw.Draw(src, src.Bounds(), image.White, image.Point{}, draw.Src)
	var data bytes.Buffer
	if err := jpeg.Encode(&data, src, nil); err != nil {
		t.Fatal(err)
	}
	d := &accessibleDesktop{desktopStub: &desktopStub{
		actions: make(chan contract.DesktopAction, 32),
		frame: func(int64) contract.DesktopFrame {
			return contract.DesktopFrame{Width: 240, Height: 120, SourceWidth: 1200, SourceHeight: 600,
				ImageJPEG: data.Bytes(), FrameHash: "original", ScreenEpoch: 9}
		},
	}, tree: contract.DesktopA11yTree{Available: true, ScreenEpoch: 9,
		Window: &contract.DesktopA11yWindow{App: "Browser", Title: "Example"},
		Elements: []contract.DesktopA11yElement{
			{Role: "entry", Name: "Search", Value: "private-value", CX: 300, CY: 150, Bounds: [4]int{240, 120, 120, 60}},
			{Role: "Password Text", Name: "private-name", Value: "private-secret", Bounds: [4]int{601, 301, 198, 98}},
			{Role: "entry", Sensitive: true, Name: "private-label", Value: "private-password", Bounds: [4]int{900, 100, 200, 100}},
		},
	}}
	s := &session{desktop: d, out: make(chan contract.LiveServerEvent, 64), cancel: func() { t.Error("unexpected event overflow") }}
	s.epoch.Store(42)
	return s, d
}

func checkMaskedJPEG(t *testing.T, data []byte) {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds() != image.Rect(0, 0, 240, 120) {
		t.Fatal(img.Bounds())
	}
	for _, pt := range []image.Point{{120, 60}, {140, 70}, {159, 79}, {200, 30}, {118, 65}} {
		r, g, b, a := img.At(pt.X, pt.Y).RGBA()
		if max(r, g, b) > 6*257 || a != 65535 {
			t.Fatalf("sensitive pixel %v not black: %d,%d,%d,%d", pt, r, g, b, a)
		}
	}
	for _, pt := range []image.Point{{60, 30}, {5, 5}, {210, 100}} {
		r, g, b, _ := img.At(pt.X, pt.Y).RGBA()
		if min(r, g, b) < 250*257 {
			t.Fatalf("non-sensitive pixel %v changed", pt)
		}
	}
}

func TestSafeCaptureMasksSourceBounds(t *testing.T) {
	s, d := captureFixture(t)
	f, tree, err := s.safeCapture(t.Context(), 240)
	if err != nil {
		t.Fatal(err)
	}
	checkMaskedJPEG(t, f.ImageJPEG)
	if f.FrameHash == "" || f.FrameHash == "original" || f.ScreenEpoch != 9 || !tree.Elements[1].Sensitive || tree.Elements[0].Name != "Search" {
		t.Fatal("unexpected capture metadata")
	}
	for i, e := range tree.Elements[1:] {
		if e.Value != "" || e.Name != "" || e.Bounds != d.tree.Elements[i+1].Bounds {
			t.Fatalf("bad masked element %d", i)
		}
	}
	if d.tree.Elements[1].Name == "" || bytes.Equal(f.ImageJPEG, d.frame(0).ImageJPEG) {
		t.Fatal("capture mutated runner data or did not replace JPEG")
	}
}

func TestSafeCaptureBlocked(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*contract.DesktopFrame, *contract.DesktopA11yTree)
	}{
		{"focused password", func(_ *contract.DesktopFrame, a *contract.DesktopA11yTree) { a.Elements[1].Focused = true }},
		{"focused sensitive", func(_ *contract.DesktopFrame, a *contract.DesktopA11yTree) {
			a.Elements[2].Focused = true
			a.Available = false
		}},
		{"unknown bounds", func(_ *contract.DesktopFrame, a *contract.DesktopA11yTree) { a.Elements[1].Bounds = [4]int{} }},
		{"negative", func(_ *contract.DesktopFrame, a *contract.DesktopA11yTree) { a.Elements[1].Bounds[0] = -1 }},
		{"offscreen", func(_ *contract.DesktopFrame, a *contract.DesktopA11yTree) { a.Elements[1].Bounds[1] = 600 }},
		{"overflow", func(_ *contract.DesktopFrame, a *contract.DesktopA11yTree) { a.Elements[1].Bounds[2] = math.MaxInt }},
		{"screen changed", func(_ *contract.DesktopFrame, a *contract.DesktopA11yTree) { a.ScreenEpoch++ }},
		{"no source", func(f *contract.DesktopFrame, _ *contract.DesktopA11yTree) { f.SourceWidth = 0 }},
		{"wrong dimensions", func(f *contract.DesktopFrame, _ *contract.DesktopA11yTree) { f.Height++ }},
		{"broken jpeg", func(f *contract.DesktopFrame, _ *contract.DesktopA11yTree) { f.ImageJPEG = []byte("secret") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, d := captureFixture(t)
			frame := d.frame(0)
			tc.edit(&frame, &d.tree)
			d.frame = func(int64) contract.DesktopFrame { return frame }
			got, tree, err := s.safeCapture(t.Context(), 240)
			if !errors.Is(err, errCaptureBlocked) || got.ImageJPEG != nil || got.FrameHash != "" || len(tree.Elements) != 0 || tree.Window != nil {
				t.Fatalf("expected empty blocked result, got %v", err)
			}
		})
	}
}

func TestSafeCapturePixelFallback(t *testing.T) {
	s, d := captureFixture(t)
	d.tree = contract.DesktopA11yTree{Reason: "no bus"}
	for _, client := range []contract.DesktopClient{d, d.desktopStub} {
		s.desktop = client
		f, tree, err := s.safeCapture(context.Background(), 240)
		if err != nil || tree.Available || f.FrameHash != "original" || !bytes.Equal(f.ImageJPEG, d.frame(0).ImageJPEG) {
			t.Fatal("pixel fallback failed", err)
		}
	}
}
