package screen

import (
	"image"
	"image/color"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestThumbSize(t *testing.T) {
	for _, c := range []struct{ sw, sh, mw, mh, w, h int }{
		{1920, 1080, 320, 180, 320, 180},
		{2560, 1440, 320, 180, 320, 180},
		{3440, 1440, 320, 180, 320, 133},
		{800, 1200, 320, 180, 120, 180}, // portrait: limited by height
		{200, 100, 320, 180, 200, 100},  // never enlarged
		{10000, 1, 320, 180, 320, 1},    // never empty
		{1, 10000, 320, 180, 1, 180},
		{0, 100, 320, 180, 0, 0},
		{100, 100, 0, 180, 0, 0},
	} {
		w, h := ThumbSize(c.sw, c.sh, c.mw, c.mh)
		if w != c.w || h != c.h {
			t.Errorf("ThumbSize(%d,%d,%d,%d) = %dx%d, want %dx%d", c.sw, c.sh, c.mw, c.mh, w, h, c.w, c.h)
		}
	}
}

func fillRGBA(img *image.RGBA, c color.RGBA) {
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
}

func TestScale(t *testing.T) {
	// Two halves, black and white: a box filter keeps the halves and averages
	// the pixel that straddles the edge.
	src := image.NewRGBA(image.Rect(0, 0, 8, 4))
	for y := 0; y < 4; y++ {
		for x := 4; x < 8; x++ {
			src.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
		}
	}
	d := Scale(src, 4, 2)
	if d.Bounds().Dx() != 4 || d.Bounds().Dy() != 2 {
		t.Fatalf("size %v", d.Bounds())
	}
	if d.RGBAAt(0, 0).R != 0 || d.RGBAAt(3, 1).R != 255 || d.RGBAAt(1, 0).R != 0 || d.RGBAAt(2, 0).R != 255 {
		t.Errorf("halves: %v %v", d.RGBAAt(1, 0), d.RGBAAt(2, 0))
	}
	// An odd reduction averages: 3 pixels (0, 90, 180) into one.
	s2 := image.NewRGBA(image.Rect(0, 0, 3, 1))
	for i, v := range []uint8{0, 90, 180} {
		s2.SetRGBA(i, 0, color.RGBA{v, v, v, 255})
	}
	if got := Scale(s2, 1, 1).RGBAAt(0, 0); got.R != 90 || got.A != 255 {
		t.Errorf("average %v", got)
	}
	// Identity and degenerate sizes do not panic.
	if got := Scale(src, 8, 4); got.RGBAAt(5, 2).R != 255 || got.RGBAAt(2, 2).R != 0 {
		t.Error("identity changed the picture")
	}
	if Scale(src, 0, 0).Bounds().Dx() != 0 {
		t.Error("empty target")
	}
	// A sub-image (non-zero origin) is read from its own pixels.
	sub := src.SubImage(image.Rect(4, 0, 8, 4)).(*image.RGBA)
	if got := Scale(sub, 2, 2).RGBAAt(0, 0); got.R != 255 {
		t.Errorf("sub-image: %v", got)
	}
}

func TestIsBlank(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 640, 360))
	fillRGBA(img, color.RGBA{0, 0, 0, 255})
	if !IsBlank(img) {
		t.Error("black is not blank")
	}
	fillRGBA(img, color.RGBA{3, 2, 5, 255})
	if !IsBlank(img) {
		t.Error("near black is not blank")
	}
	fillRGBA(img, color.RGBA{12, 12, 12, 255}) // a dark terminal
	if IsBlank(img) {
		t.Error("a dark window counts as blank")
	}
	fillRGBA(img, color.RGBA{0, 0, 0, 255})
	img.SetRGBA(320, 180, color.RGBA{200, 200, 200, 255}) // one lit pixel on the sample grid
	if IsBlank(img) {
		t.Error("a lit pixel was missed")
	}
	if !IsBlank(image.NewRGBA(image.Rectangle{})) {
		t.Error("empty is not blank")
	}
}

func TestLimiterTimeoutAndConcurrency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLimiter(4)
		// At most 4 run at once.
		var cur, peak atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := l.run(ThumbTimeout, func() (*image.RGBA, error) {
					n := cur.Add(1)
					for {
						p := peak.Load()
						if n <= p || peak.CompareAndSwap(p, n) {
							break
						}
					}
					time.Sleep(10 * time.Millisecond)
					cur.Add(-1)
					return image.NewRGBA(image.Rect(0, 0, 1, 1)), nil
				})
				if err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		if p := peak.Load(); p != 4 {
			t.Errorf("peak concurrency %d, want 4", p)
		}

		// A hung capture times out and does not hold up the others.
		release := make(chan struct{})
		start := time.Now()
		_, err := l.run(ThumbTimeout, func() (*image.RGBA, error) { <-release; return nil, nil })
		if err != ErrTimeout || time.Since(start) != ThumbTimeout {
			t.Fatalf("hung capture: %v after %v", err, time.Since(start))
		}
		img, err := l.run(ThumbTimeout, func() (*image.RGBA, error) { return image.NewRGBA(image.Rect(0, 0, 2, 2)), nil })
		if err != nil || img == nil {
			t.Fatalf("capture after a hung one: %v", err)
		}
		l.mu.Lock()
		if l.stuck != 1 {
			t.Errorf("stuck = %d, want 1", l.stuck)
		}
		l.mu.Unlock()
		close(release)
		synctest.Wait()
		l.mu.Lock()
		if l.stuck != 0 {
			t.Errorf("abandoned capture never released: stuck = %d", l.stuck)
		}
		l.mu.Unlock()

		// Too many stuck captures: no new one starts.
		block := make(chan struct{})
		defer close(block)
		for i := 0; i < maxStuck; i++ {
			if _, err := l.run(ThumbTimeout, func() (*image.RGBA, error) { <-block; return nil, nil }); err != ErrTimeout {
				t.Fatalf("stuck %d: %v", i, err)
			}
		}
		if _, err := l.run(ThumbTimeout, func() (*image.RGBA, error) { return nil, nil }); err != ErrBusy {
			t.Fatalf("with %d stuck: %v", maxStuck, err)
		}
	})
}
