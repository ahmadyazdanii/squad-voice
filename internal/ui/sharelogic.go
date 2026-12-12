package ui

import (
	"fmt"
	"image"
	"regexp"
	"strings"
	"sync"
	"time"

	"squadvoice/internal/engine"
	"squadvoice/internal/share"
)

// Pure helpers of the screen share UI. They hold no Gio state, so they are
// tested directly.

// letterbox returns where a picture of size pic is drawn inside an area of
// size area: as large as fits, aspect ratio kept, centred. The unused strips
// are the letterbox bars. A zero size gives an empty rectangle.
func letterbox(area, pic image.Point) image.Rectangle {
	if area.X <= 0 || area.Y <= 0 || pic.X <= 0 || pic.Y <= 0 {
		return image.Rectangle{}
	}
	// Compare area.X/area.Y with pic.X/pic.Y without floating point.
	var w, h int
	if area.X*pic.Y <= area.Y*pic.X {
		w = area.X
		h = max(1, area.X*pic.Y/pic.X)
	} else {
		h = area.Y
		w = max(1, area.Y*pic.X/pic.Y)
	}
	x, y := (area.X-w)/2, (area.Y-h)/2
	return image.Rect(x, y, x+w, y+h)
}

// overlayHold is how long the viewer's top bar stays after the last mouse
// movement.
const overlayHold = 2 * time.Second

// autoHide decides when the viewer overlay is shown: while the mouse moved
// within the last overlayHold.
type autoHide struct {
	last time.Time
	set  bool
}

// touch records mouse activity at now.
func (h *autoHide) touch(now time.Time) { h.last, h.set = now, true }

// visible reports whether the overlay shows at now.
func (h *autoHide) visible(now time.Time) bool {
	return h.set && now.Sub(h.last) < overlayHold
}

// remaining is how long until the overlay hides (0 when hidden).
func (h *autoHide) remaining(now time.Time) time.Duration {
	if !h.visible(now) {
		return 0
	}
	return overlayHold - now.Sub(h.last)
}

// endedClose is how long a viewer window stays after the share ended.
const endedClose = 3 * time.Second

// endClock closes a viewer window endedClose after the share ended.
type endClock struct {
	at  time.Time
	set bool
}

// update is called with every frame; ended is the viewer state. It reports
// first when the end was seen now (call Watch(uid, false) then) and closeNow
// when the window should close.
func (e *endClock) update(ended bool, now time.Time) (first, closeNow bool) {
	if !ended {
		e.set = false
		return false, false
	}
	if !e.set {
		e.at, e.set = now, true
		return true, false
	}
	return false, now.Sub(e.at) >= endedClose
}

// remaining is the time until the window closes (0 if not ended).
func (e *endClock) remaining(now time.Time) time.Duration {
	if !e.set {
		return 0
	}
	return max(0, endedClose-now.Sub(e.at))
}

// pickerTracker turns the engine's picker request counter into "open the
// picker now" events. The counter lives as long as the engine and the snapshot
// only has it while in a room, so the first value seen after joining is a
// baseline, not a request.
type pickerTracker struct {
	mu   sync.Mutex
	init bool
	seen uint64
}

// observe is called with every snapshot and reports whether the counter grew
// since the last call.
func (t *pickerTracker) observe(inRoom bool, cur uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !inRoom {
		t.init = false
		return false
	}
	if !t.init {
		t.init, t.seen = true, cur
		return false
	}
	if cur > t.seen {
		t.seen = cur
		return true
	}
	t.seen = cur
	return false
}

var dimsSuffix = regexp.MustCompile(`,?\s*\d+\s*[x×]\s*\d+\s*$`)

// sourceTitle is the name line of a source card. A display's name comes as
// "Screen 1 (main), 1920x1080"; the size and "Primary" go on the second line.
func sourceTitle(s engine.ShareSource) string {
	if s.Window {
		return s.Name
	}
	n := strings.TrimSpace(dimsSuffix.ReplaceAllString(s.Name, ""))
	n = strings.TrimSpace(strings.NewReplacer("(main)", "", "(primary)", "").Replace(n))
	return n
}

// sourceDetail is the muted line of a source card: the program and size of a
// window, "Primary · 1920×1080" or the size of a display.
func sourceDetail(s engine.ShareSource) string {
	size := ""
	if s.W > 0 && s.H > 0 {
		size = fmt.Sprintf("%d×%d", s.W, s.H)
	}
	join := func(a, b string) string {
		switch {
		case a == "":
			return b
		case b == "":
			return a
		}
		return a + " · " + b
	}
	if !s.Window {
		if s.Primary {
			return join("Primary", size)
		}
		return size
	}
	return join(s.Exe, size)
}

// splitSources returns the windows and the displays of a list, in list order.
func splitSources(list []engine.ShareSource) (windows, screens []engine.ShareSource) {
	for _, s := range list {
		if s.Window {
			windows = append(windows, s)
		} else {
			screens = append(screens, s)
		}
	}
	return
}

// statLine is "1920×1080 · 30 fps · 2400 kbps"; unknown parts are left out.
func statLine(w, h int, fps float64, kbps int) string {
	var parts []string
	if w > 0 && h > 0 {
		parts = append(parts, fmt.Sprintf("%d×%d", w, h))
	}
	if fps > 0 {
		parts = append(parts, fmt.Sprintf("%.0f fps", fps))
	}
	if kbps > 0 {
		parts = append(parts, fmt.Sprintf("%d kbps", kbps))
	}
	return strings.Join(parts, " · ")
}

// viewerText is the centred message of a viewer window for a state, and
// whether the last picture is dimmed behind it.
func viewerText(st share.ViewerState) (txt string, dimPicture bool) {
	switch st {
	case share.ViewerWaiting:
		return "Waiting for picture…", false
	case share.ViewerPaused:
		return "Paused", true
	case share.ViewerEnded:
		return "Stopped sharing", true
	}
	return "", false
}

// roomEnded reports whether the snapshot is out of a room, where no viewer
// window may stay open.
func roomEnded(p engine.Phase) bool {
	return p != engine.PhaseConnected && p != engine.PhaseReconnecting
}
