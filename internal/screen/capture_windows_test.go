//go:build windows

package screen

import (
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// Real capture needs an interactive desktop, so it only runs on request.
func requireDiag(t *testing.T) {
	t.Helper()
	if os.Getenv("SQUADVOICE_DIAG") != "1" {
		t.Skip("set SQUADVOICE_DIAG=1 to capture the real desktop")
	}
	if !IsSupported() {
		t.Skip("Windows.Graphics.Capture is not supported here")
	}
}

func primaryMonitor(t *testing.T) Source {
	t.Helper()
	srcs, err := Sources()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range srcs {
		if s.Kind == KindMonitor && s.Primary {
			return s
		}
	}
	t.Skip("no primary monitor")
	return Source{}
}

func TestCaptureMonitor(t *testing.T) {
	requireDiag(t)
	src := primaryMonitor(t)
	var n atomic.Int32
	var w, h atomic.Int32
	c, err := Start(src, Options{MaxW: 1280, MaxH: 720, FPS: 30}, Handler{OnFrame: func(f *Frame) {
		n.Add(1)
		w.Store(int32(f.Width))
		h.Store(int32(f.Height))
		if f.Texture == nil || f.Device() == nil {
			t.Error("frame without texture")
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	c.Stop()
	c.Stop() // idempotent
	if n.Load() == 0 {
		t.Fatal("no frames delivered")
	}
	cw, ch := FitSize(src.Width, src.Height, 1280, 720)
	if int(w.Load()) != cw || int(h.Load()) != ch {
		t.Errorf("frame size %dx%d, want %dx%d", w.Load(), h.Load(), cw, ch)
	}
	t.Logf("%d frames, stats %+v, device %s", n.Load(), c.Stats(), c.Device().AdapterName())
}

func TestCaptureStartStopCycles(t *testing.T) {
	requireDiag(t)
	src := primaryMonitor(t)
	cycle := func() {
		var n atomic.Int32
		c, err := Start(src, Options{MaxW: 640, MaxH: 360, FPS: 30}, Handler{OnFrame: func(*Frame) { n.Add(1) }})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(60 * time.Millisecond)
		c.Stop()
	}
	// Handle and USER counts rise in a few one-off steps while the WinRT and
	// thread pool machinery warms up (about the first 40 cycles) and are flat
	// afterwards, so measure the 20 cycles after the warm-up.
	for i := 0; i < 40; i++ {
		cycle()
	}
	h0, g0, u0 := resourceCounts()
	for i := 0; i < 20; i++ {
		cycle()
	}
	h1, g1, u1 := resourceCounts()
	t.Logf("handles %d -> %d, GDI %d -> %d, USER %d -> %d over 20 cycles after warm-up", h0, h1, g0, g1, u0, u1)
	if h1 > h0+10 || g1 > g0+2 || u1 > u0+3 {
		t.Errorf("resources keep growing over start/stop cycles")
	}
}

func TestCaptureWindow(t *testing.T) {
	requireDiag(t)
	srcs, err := Sources()
	if err != nil {
		t.Fatal(err)
	}
	var win *Source
	for i := range srcs {
		if srcs[i].Kind == KindWindow && srcs[i].Width >= 100 && srcs[i].Height >= 100 {
			win = &srcs[i]
			break
		}
	}
	if win == nil {
		t.Skip("no suitable window open")
	}
	var n atomic.Int32
	var w, h atomic.Int32
	c, err := Start(*win, Options{MaxW: 1280, MaxH: 720, FPS: 30, Cursor: false}, Handler{OnFrame: func(f *Frame) {
		n.Add(1)
		w.Store(int32(f.Width))
		h.Store(int32(f.Height))
	}})
	if err != nil {
		t.Skipf("window %q cannot be captured: %v", win.Exe, err)
	}
	time.Sleep(time.Second)
	c.Stop()
	if n.Load() == 0 {
		t.Fatal("no frames from window capture")
	}
	t.Logf("captured a window of %s: %d frames of %dx%d", win.Exe, n.Load(), w.Load(), h.Load())
}
