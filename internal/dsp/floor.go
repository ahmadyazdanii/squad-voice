package dsp

import "math"

// Automatic sensitivity: the gate threshold follows the microphone's noise
// floor.
const (
	// AutoMarginDB is how far above the noise floor the gate opens.
	AutoMarginDB = 12.0
	// AutoMinDB and AutoMaxDB clamp the automatic threshold.
	AutoMinDB = -60.0
	AutoMaxDB = -30.0

	floorShortFrames = 25  // 0.5 s: window of one local estimate
	floorStepFrames  = 10  // an estimate every 0.2 s
	floorMemory      = 16  // estimates kept: the floor is their minimum, 3.2 s
	floorStatFrames  = 150 // 3 s: window of the stationarity test
	// floorStationaryDB is the spread (p90 - p10) below which the last 3 s count
	// as steady noise rather than speech.
	floorStationaryDB = 6.0
	// floorRiseDBPerStep limits how fast the floor may rise when the level is
	// not steady: 0.6 dB per 0.2 s, 3 dB/s.
	floorRiseDBPerStep = 0.6
)

// NoiseFloor tracks the noise floor of the gate level with minimum statistics.
//
// Every 0.2 s it takes the 10th percentile of the last 0.5 s of frame levels
// and keeps the minimum of the last 3.2 s of those. That is a robust minimum:
// one quiet frame does not move it, a pause between words does. The floor
// falls at once and rises when the old low values have aged out, which is
// about 4 s after a fan switches on.
//
// While the gate is open the floor may only rise if the last 3 s were steady
// (a fan, not speech), and a floor that rises while the level is not steady is
// rate limited, so long speech without pauses does not pull it up.
//
// Digital silence is the level FloorDB and needs no special case.
// Not safe for concurrent use; Update does not allocate.
type NoiseFloor struct {
	lv    [floorStatFrames]float32
	nlv   int // frames received since the last reset, saturating at len(lv)
	pos   int
	since int

	mins  [floorMemory]float32
	nmin  int
	mpos  int
	floor float64
	have  bool // floor holds a value from the current data
	held  bool // floor holds a value kept across Reset
}

// Reset forgets the level history. With keep the last floor still answers
// Threshold until the first new estimate (after 0.5 s); without it Threshold
// reports not ready.
func (n *NoiseFloor) Reset(keep bool) {
	held := keep && (n.have || n.held)
	f := n.floor
	*n = NoiseFloor{}
	if held {
		n.floor, n.held = f, true
	}
}

// Shift moves the floor and the history by db, for a change of the input gain
// (all levels move by the same amount). Digital silence stays silence.
func (n *NoiseFloor) Shift(db float64) {
	if db == 0 {
		return
	}
	mv := func(v float32) float32 {
		if v <= float32(FloorDB)+0.5 {
			return v
		}
		return float32(math.Max(FloorDB, float64(v)+db))
	}
	for i := range n.lv {
		n.lv[i] = mv(n.lv[i])
	}
	for i := range n.mins {
		n.mins[i] = mv(n.mins[i])
	}
	if n.have || n.held {
		n.floor = math.Max(FloorDB, n.floor+db)
	}
}

// Floor returns the current noise floor estimate in dBFS and whether there is one.
func (n *NoiseFloor) Floor() (float64, bool) { return n.floor, n.have || n.held }

// Threshold returns the gate threshold for the current floor, clamped to
// AutoMinDB..AutoMaxDB, and whether an estimate exists yet.
func (n *NoiseFloor) Threshold() (float64, bool) {
	if !n.have && !n.held {
		return 0, false
	}
	return math.Min(AutoMaxDB, math.Max(AutoMinDB, n.floor+AutoMarginDB)), true
}

// Update feeds the level of one 20 ms frame (after noise suppression, before
// AGC) and whether the gate is currently open.
func (n *NoiseFloor) Update(levelDB float64, gateOpen bool) {
	n.lv[n.pos] = float32(levelDB)
	n.pos = (n.pos + 1) % len(n.lv)
	if n.nlv < len(n.lv) {
		n.nlv++
	}
	if n.since++; n.since < floorStepFrames || n.nlv < floorShortFrames {
		return
	}
	n.since = 0

	var w [floorShortFrames]float32
	for i := range w {
		w[i] = n.lv[(n.pos-1-i+len(n.lv))%len(n.lv)]
	}
	sortF32(w[:])
	p10 := w[floorShortFrames/10]
	n.mins[n.mpos] = p10
	n.mpos = (n.mpos + 1) % len(n.mins)
	if n.nmin < len(n.mins) {
		n.nmin++
	}
	m := float64(n.mins[0])
	for _, v := range n.mins[:n.nmin] {
		m = math.Min(m, float64(v))
	}

	switch {
	case !n.have, m <= n.floor:
		n.floor, n.have, n.held = m, true, false
	case n.steady():
		n.floor = m
	case gateOpen:
		// Speech in progress: hold.
	default:
		n.floor = math.Min(m, n.floor+floorRiseDBPerStep)
	}
}

// steady reports whether the last 3 s varied by less than floorStationaryDB
// (10th to 90th percentile), which a fan or hiss does and speech does not.
func (n *NoiseFloor) steady() bool {
	if n.nlv < len(n.lv) {
		return false
	}
	w := n.lv
	sortF32(w[:])
	return float64(w[len(w)*9/10]-w[len(w)/10]) < floorStationaryDB
}

// sortF32 is an insertion sort; the slices are short and it never allocates.
func sortF32(a []float32) {
	for i := 1; i < len(a); i++ {
		v := a[i]
		j := i - 1
		for ; j >= 0 && a[j] > v; j-- {
			a[j+1] = a[j]
		}
		a[j+1] = v
	}
}
