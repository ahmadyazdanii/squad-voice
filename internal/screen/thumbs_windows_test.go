//go:build windows

package screen

import (
	"os"
	"testing"
	"time"
)

func requireDiagAny(t *testing.T) {
	t.Helper()
	if os.Getenv("SQUADVOICE_DIAG") != "1" {
		t.Skip("set SQUADVOICE_DIAG=1 to capture the real desktop")
	}
}

func TestComposeIcon(t *testing.T) {
	// One opaque red pixel, one half-transparent blue, one empty (BGRA).
	b := []byte{0, 0, 255, 255 /* red */, 128, 0, 0, 255 /* 50% blue on black */, 0, 0, 0, 255}
	w := []byte{0, 0, 255, 255, 255, 127, 127, 255 /* 50% blue on white */, 255, 255, 255, 255}
	img := composeIcon(append(b, 0, 0, 0, 0), append(w, 255, 255, 255, 255), 2)
	if p := img.RGBAAt(0, 0); p.R != 255 || p.A != 255 || p.G != 0 {
		t.Errorf("opaque red: %v", p)
	}
	if p := img.RGBAAt(1, 0); p.B < 250 || p.A < 120 || p.A > 135 {
		t.Errorf("half blue: %v", p)
	}
	if p := img.RGBAAt(0, 1); p.A != 0 {
		t.Errorf("empty pixel: %v", p)
	}
}

// Thumbnails of the real desktop: the primary monitor and a few windows.
// Nothing is written to disk.
func TestDiagThumbnails(t *testing.T) {
	requireDiagAny(t)
	srcs, err := Sources()
	if err != nil {
		t.Fatal(err)
	}
	var wins int
	for _, s := range srcs {
		if s.Kind == KindMonitor && !s.Primary {
			continue
		}
		if s.Kind == KindWindow {
			if wins++; wins > 5 {
				continue
			}
		}
		start := time.Now()
		img, err := Thumbnail(s, 320, 180)
		took := time.Since(start)
		switch {
		case err == nil:
			b := img.Bounds()
			if b.Dx() > 320 || b.Dy() > 180 || b.Dx() < 1 || b.Dy() < 1 {
				t.Errorf("%s: thumbnail %v out of bounds", s.Name, b)
			}
			t.Logf("%-8v %-40.40q %dx%d in %v", s.Kind, s.Name, b.Dx(), b.Dy(), took)
		case s.Kind == KindMonitor:
			t.Errorf("monitor %s: %v", s.Name, err)
		default:
			t.Logf("%-8v %-40.40q no picture (%v), icon next", s.Kind, s.Name, err)
		}
		if s.Kind == KindWindow {
			ic, err := Icon(s, 48)
			if err != nil {
				t.Logf("   icon: %v", err)
			} else if ic.Bounds().Dx() != 48 || ic.Bounds().Dy() != 48 {
				t.Errorf("icon size %v", ic.Bounds())
			} else {
				t.Logf("   icon ok")
			}
		}
	}
}
