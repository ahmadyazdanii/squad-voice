package screen

import (
	"errors"
	"image"
	"sync"
	"time"
)

// Thumbnails for the source picker: small pictures of a window or display,
// made locally and handed to the caller, never stored or sent. The capture
// itself is Windows-only (thumbs_windows.go); the helpers here are portable.

// Errors of Thumbnail and Icon.
var (
	// ErrHung means the window's program does not respond, so it was not asked
	// for a picture.
	ErrHung = errors.New("screen: the window does not respond")
	// ErrBlank means the capture came back (almost) all black, which is what
	// a window that cannot be copied looks like.
	ErrBlank = errors.New("screen: the picture is blank")
	// ErrTimeout means the capture took too long and was given up.
	ErrTimeout = errors.New("screen: the capture timed out")
	// ErrBusy means too many captures are stuck, so no new one was started.
	ErrBusy = errors.New("screen: too many captures are stuck")
	// ErrNoIcon means the window has no icon to show.
	ErrNoIcon = errors.New("screen: no icon")
)

const (
	// ThumbTimeout is how long one capture may take.
	ThumbTimeout = 1500 * time.Millisecond
	// ThumbConcurrency is how many captures run at the same time.
	ThumbConcurrency = 4
	// maxStuck is how many abandoned captures are tolerated; each holds a
	// goroutine (and an OS thread) until its window answers.
	maxStuck = 8
)

// ThumbSize is the size of a picture of srcW x srcH scaled down to fit in
// maxW x maxH, aspect ratio kept, never larger than the source and at least
// 1x1. Zero or negative sizes give 0x0.
func ThumbSize(srcW, srcH, maxW, maxH int) (w, h int) {
	if srcW <= 0 || srcH <= 0 || maxW <= 0 || maxH <= 0 {
		return 0, 0
	}
	w, h = srcW, srcH
	if w > maxW {
		h = int(int64(h) * int64(maxW) / int64(w))
		w = maxW
	}
	if h > maxH {
		w = int(int64(w) * int64(maxH) / int64(h))
		h = maxH
	}
	return max(w, 1), max(h, 1)
}

// Scale returns src scaled to w x h with a box filter (every output pixel is
// the average of the source pixels it covers), which keeps text and edges
// readable in a big reduction. The source is not modified.
func Scale(src *image.RGBA, w, h int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, max(w, 0), max(h, 0)))
	if sw <= 0 || sh <= 0 || w <= 0 || h <= 0 {
		return dst
	}
	for y := 0; y < h; y++ {
		y0, y1 := y*sh/h, (y+1)*sh/h
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for x := 0; x < w; x++ {
			x0, x1 := x*sw/w, (x+1)*sw/w
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var r, g, b, a, n uint32
			for sy := y0; sy < y1 && sy < sh; sy++ {
				i := src.PixOffset(sb.Min.X+x0, sb.Min.Y+sy)
				for sx := x0; sx < x1 && sx < sw; sx++ {
					p := src.Pix[i : i+4 : i+4]
					r += uint32(p[0])
					g += uint32(p[1])
					b += uint32(p[2])
					a += uint32(p[3])
					n++
					i += 4
				}
			}
			if n == 0 {
				continue
			}
			o := dst.PixOffset(x, y)
			dst.Pix[o], dst.Pix[o+1], dst.Pix[o+2], dst.Pix[o+3] = uint8(r/n), uint8(g/n), uint8(b/n), uint8(a/n)
		}
	}
	return dst
}

// IsBlank reports whether the picture is all but black: no sampled pixel has a
// colour channel above the threshold. A real dark window (a terminal, a dark
// theme) is well above it; a failed capture of a hardware-drawn window is
// exactly black.
func IsBlank(img *image.RGBA) bool {
	const threshold = 6
	b := img.Bounds()
	if b.Empty() {
		return true
	}
	// Up to about 64x64 sample points over the picture.
	sx, sy := max(1, b.Dx()/64), max(1, b.Dy()/64)
	for y := b.Min.Y; y < b.Max.Y; y += sy {
		for x := b.Min.X; x < b.Max.X; x += sx {
			i := img.PixOffset(x, y)
			if img.Pix[i] > threshold || img.Pix[i+1] > threshold || img.Pix[i+2] > threshold {
				return false
			}
		}
	}
	return true
}

// limiter runs captures with a bound on how many run at once and a time limit
// for each. A capture that outlives its limit is abandoned: its result is
// dropped and its slot given up, but it is counted until it returns, and when
// too many are stuck no new ones start.
type limiter struct {
	sem   chan struct{}
	mu    sync.Mutex
	stuck int
}

func newLimiter(n int) *limiter { return &limiter{sem: make(chan struct{}, n)} }

type capResult struct {
	img *image.RGBA
	err error
}

func (l *limiter) run(timeout time.Duration, f func() (*image.RGBA, error)) (*image.RGBA, error) {
	l.mu.Lock()
	if l.stuck >= maxStuck {
		l.mu.Unlock()
		return nil, ErrBusy
	}
	l.mu.Unlock()
	l.sem <- struct{}{} // waiting for a slot does not count against the time limit
	done := make(chan capResult, 1)
	abandoned := false
	go func() {
		img, err := f()
		l.mu.Lock()
		if abandoned {
			l.stuck--
		}
		l.mu.Unlock()
		done <- capResult{img, err}
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case r := <-done:
		<-l.sem
		return r.img, r.err
	case <-t.C:
		l.mu.Lock()
		select {
		case r := <-done: // finished at the last moment
			l.mu.Unlock()
			<-l.sem
			return r.img, r.err
		default:
		}
		abandoned = true
		l.stuck++
		l.mu.Unlock()
		<-l.sem
		return nil, ErrTimeout
	}
}

var thumbLimiter = newLimiter(ThumbConcurrency)
