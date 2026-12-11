package codec

import "time"

// Thresholds of the adaptive FEC controller.
const (
	// FECOnLossPct turns FEC on when the worst loss reported by the other
	// users reaches this percentage.
	FECOnLossPct = 2
	// FECQuietLossPct is the loss below which FEC may be turned off again.
	FECQuietLossPct = 1
	// FECHoldOff is how long the loss must stay below FECQuietLossPct before
	// FEC is turned off.
	FECHoldOff = 30 * time.Second

	fecMinHint = 5
	fecMaxHint = 20
)

// FECController decides whether in-band FEC is on. FEC costs bitrate, so it is
// off while nobody reports loss. It turns on at once when the loss reaches
// FECOnLossPct and turns off only after FECHoldOff below FECQuietLossPct, so
// it does not flap on a link with occasional loss.
//
// The zero value is ready to use (FEC off). It is not safe for concurrent use
// and does not allocate; time is passed in so it can be tested.
type FECController struct {
	on    bool
	quiet time.Time // start of the current run below FECQuietLossPct
	hint  int
}

// Update feeds the current worst loss in percent and returns whether FEC
// should be on and the packet-loss hint to give the encoder. The hint is the
// loss clamped to 5..20 and is only meaningful while FEC is on.
func (f *FECController) Update(now time.Time, lossPct int) (on bool, hint int) {
	switch {
	case lossPct >= FECOnLossPct:
		f.on = true
		f.quiet = time.Time{}
	case !f.on:
	case lossPct >= FECQuietLossPct:
		f.quiet = time.Time{}
	case f.quiet.IsZero():
		f.quiet = now
	case now.Sub(f.quiet) >= FECHoldOff:
		f.on = false
		f.quiet = time.Time{}
	}
	if !f.on {
		f.hint = 0
		return false, 0
	}
	if lossPct >= FECOnLossPct {
		f.hint = min(max(lossPct, fecMinHint), fecMaxHint)
	} else if f.hint == 0 {
		f.hint = fecMinHint
	}
	return true, f.hint
}

// On reports the current state without feeding a value.
func (f *FECController) On() bool { return f.on }

// Reset turns FEC off, e.g. when a new session starts.
func (f *FECController) Reset() { *f = FECController{} }
