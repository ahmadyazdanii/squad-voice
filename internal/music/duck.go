package music

// Ducking: while somebody else talks the music goes down so the voices stay
// easy to follow, and comes back when they are quiet.

// Ducking parameters, in 20 ms frames.
const (
	// DuckFloor is the music gain while people talk: -10.5 dB, about 30%.
	DuckFloor = 0.3
	// duckAttackFrames: from full to the floor in 80 ms.
	duckAttackFrames = 4
	// duckHoldFrames: the music stays down for 600 ms after the last voice.
	duckHoldFrames = 30
	// duckReleaseFrames: and then comes back over 200 ms.
	duckReleaseFrames = 10
)

// Ducker is the gain envelope of the music. It is stepped once per 20 ms frame
// and gives the gain at the start and at the end of the frame, between which
// the mixer interpolates per sample, so there are no steps to hear. It does
// not allocate. Not safe for concurrent use: the render thread owns it.
type Ducker struct {
	gain float32
	hold int
}

// NewDucker returns a ducker at full gain.
func NewDucker() *Ducker { return &Ducker{gain: 1} }

// Gain is the current gain (the end of the last frame).
func (d *Ducker) Gain() float32 { return d.gain }

// Step advances one frame. voice says that a remote voice is audible in this
// frame; enabled is the setting (when off the gain returns to full at the
// release speed). It returns the gain at the start and at the end of the frame.
func (d *Ducker) Step(voice, enabled bool) (from, to float32) {
	from = d.gain
	if d.gain == 0 {
		d.gain, from = 1, 1 // a zero value is a fresh ducker
	}
	if !enabled {
		voice, d.hold = false, 0
	}
	if voice {
		d.hold = duckHoldFrames
	}
	if voice || d.hold > 0 {
		d.gain = max(d.gain-(1-DuckFloor)/duckAttackFrames, DuckFloor)
		if !voice {
			d.hold--
		}
	} else {
		d.gain = min(d.gain+(1-DuckFloor)/duckReleaseFrames, 1)
		if d.gain > 0.9999 {
			d.gain = 1
		}
	}
	return from, d.gain
}

// Mix adds in (interleaved stereo) times the gain ramp from..to, times vol,
// into l and r. len(l) == len(r) == len(in)/2.
func Mix(l, r, in []float32, from, to, vol float32) {
	n := len(l)
	if n == 0 {
		return
	}
	step := (to - from) / float32(n)
	g := from
	for j := 0; j < n; j++ {
		g += step
		k := g * vol
		l[j] += in[2*j] * k
		r[j] += in[2*j+1] * k
	}
}
