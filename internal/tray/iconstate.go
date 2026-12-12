package tray

import "time"

// IconKind is the main state the tray icon shows.
type IconKind int

// Icon kinds, in priority order: the first that applies wins.
const (
	IconHome        IconKind = iota // not in a room: the plain app icon
	IconConnecting                  // connecting or reconnecting: amber ring
	IconServerMuted                 // muted by the host: red octagon, mic-slash
	IconDeafened                    // red headphones-slash
	IconMuted                       // red mic-slash
	IconTalking                     // voice is being sent: green ring and dot
	IconIdle                        // in the room, nothing special: green dot
	numIconKinds
)

var iconKindNames = [numIconKinds]string{
	"home", "connecting", "servermuted", "deafened", "muted", "talking", "idle",
}

func (k IconKind) String() string {
	if k < 0 || k >= numIconKinds {
		return "unknown"
	}
	return iconKindNames[k]
}

// Icon identifies one picture: a kind plus the screen-share dot, which only
// combines with IconTalking and IconIdle.
type Icon struct {
	Kind    IconKind
	Sharing bool
}

// AllIcons lists every distinct picture, for caches, tests and previews.
func AllIcons() []Icon {
	var out []Icon
	for k := IconHome; k < numIconKinds; k++ {
		out = append(out, Icon{Kind: k})
		if k == IconTalking || k == IconIdle {
			out = append(out, Icon{Kind: k, Sharing: true})
		}
	}
	return out
}

// IconFor maps the state to the picture. Push-to-talk with the key up is
// simply "not talking" (idle); it is never shown as muted.
func IconFor(s State) Icon {
	switch {
	case s.Reconnecting || s.Connecting || s.Waiting:
		return Icon{Kind: IconConnecting}
	case !s.InRoom:
		return Icon{Kind: IconHome}
	case s.ServerMuted:
		return Icon{Kind: IconServerMuted}
	case s.Deafened:
		return Icon{Kind: IconDeafened}
	case s.Muted:
		return Icon{Kind: IconMuted}
	case s.Talking:
		return Icon{Kind: IconTalking, Sharing: s.Sharing}
	}
	return Icon{Kind: IconIdle, Sharing: s.Sharing}
}

// Debounce times for the talking indicator, so the icon does not flicker and
// the shell is not flooded with updates.
const (
	TalkShowAfter = 150 * time.Millisecond // talking must last this long to show
	TalkHideAfter = 400 * time.Millisecond // silence must last this long to hide
)

// IconRateLimit is the minimum time between two icon updates.
const IconRateLimit = 100 * time.Millisecond

// Debounce turns a fast on/off signal into a steady one. It has no clock: the
// caller passes the time, so it is testable with a fake clock.
type Debounce struct {
	OnAfter, OffAfter time.Duration

	shown bool
	raw   bool
	since time.Time // when raw last changed
}

// Reset forces the output (and input) off at once.
func (d *Debounce) Reset() { d.shown, d.raw = false, false }

// Update feeds the current raw value at time now. It returns the debounced
// value and, if that value will change later while raw stays as it is, how
// long to wait before calling Update again (0 if it is settled).
func (d *Debounce) Update(now time.Time, raw bool) (shown bool, wait time.Duration) {
	if raw != d.raw {
		d.raw, d.since = raw, now
	}
	if d.raw == d.shown {
		return d.shown, 0
	}
	delay := d.OnAfter
	if !d.raw {
		delay = d.OffAfter
	}
	if elapsed := now.Sub(d.since); elapsed < delay {
		return d.shown, delay - elapsed
	}
	d.shown = d.raw
	return d.shown, 0
}

// pickIconSize chooses the variant (16, 20, 24 or 32) nearest to the system's
// small-icon size; ties go to the larger one.
func pickIconSize(want int) int {
	best := IconSizes[0]
	for _, s := range IconSizes {
		if abs(s-want) <= abs(best-want) {
			best = s
		}
	}
	return best
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
