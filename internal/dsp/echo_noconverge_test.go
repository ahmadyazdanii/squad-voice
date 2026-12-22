package dsp

import (
	"math"
	"math/rand"
	"testing"

	"squadvoice/internal/aec/sim"
)

// Echo that the linear filter cannot learn. The microphone holds the echo of
// the far end, the reference is present and audible, but it does not line up
// with the echo the way the filter needs (a pairing of the two capture streams
// that slips and jumps under load, a delay that sweeps) or the loudspeaker is
// so nonlinear that the linear part is too small to show. Whatever the reason,
// the far end must not hear itself: the frames that are transmitted while only
// the far end is talking stay few.

// sliceAt copies the frame that starts at sample off (any integer, zeros
// outside ref) of ref into dst.
func sliceAt(ref []float32, off int, dst []float32) {
	for j := range dst {
		if k := off + j; k >= 0 && k < len(ref) {
			dst[j] = ref[k]
		} else {
			dst[j] = 0
		}
	}
}

var (
	// jitterMs: every frame's reference is read from a random place within
	// +-jitterMs of where it belongs (a pairer that re-primes all the time).
	jitterMangle = func(ms float64) refMangle {
		rng := rand.New(rand.NewSource(5))
		return func(ref []float32, i int, dst []float32) {
			sliceAt(ref, i*chainFrame+int((rng.Float64()*2-1)*ms*sim.Rate/1000), dst)
		}
	}
	// sweepMangle: the reference runs ahead and behind with a period of 4 s and
	// an amplitude of ms (a delay that moves faster than the tracker follows).
	sweepMangle = func(ms float64) refMangle {
		return func(ref []float32, i int, dst []float32) {
			off := ms * sim.Rate / 1000 * math.Sin(2*math.Pi*float64(i)*0.02/4)
			sliceAt(ref, i*chainFrame+int(off), dst)
		}
	}
	// stepMangle: the reference jumps by 25 ms every 700 ms (an underrun of the
	// pairer each time, which re-primes the ring).
	stepMangle = func(ref []float32, i int, dst []float32) {
		sliceAt(ref, i*chainFrame+(i/35%2)*int(0.025*sim.Rate), dst)
	}
)

func TestFarEndOnlyNotSentWhenTheFilterCannotConverge(t *testing.T) {
	scene := txScenes[2] // the nonlinear speaker, +9 dB
	cases := []struct {
		name   string
		scn    txScn
		mangle refMangle
	}{
		{"reference jittered by 30 ms every frame", scene, jitterMangle(30)},
		{"reference jittered by 5 ms every frame", scene, jitterMangle(5)},
		{"delay sweeping by 20 ms", scene, sweepMangle(20)},
		{"reference jumping by 25 ms every 0.7 s", scene, stepMangle},
		{"echo 190 ms behind the reference (a wireless speaker)", scene, func(ref []float32, i int, dst []float32) { sliceAt(ref, i*chainFrame+7200, dst) }},
	}
	for _, c := range cases {
		for _, seed := range []int64{51, 52} {
			r, _ := txRunRef(c.scn, 8, false, seed, c.mangle)
			var sent, total int
			worst := math.Inf(-1)
			for w := 1; w < len(txWin); w++ {
				sent += r.frames[w]
				total += r.total[w]
				if r.frames[w] > 0 {
					worst = math.Max(worst, r.relDB[w])
				}
			}
			t.Logf("%-52s seed %d: %d of %d frames sent from 0.5 s on:%s", c.name, seed, sent, total, r)
			// Few frames, or frames that hold next to nothing of the echo (a
			// frame that slips through while the filter's figures cross the line
			// carries the echo at -50 dB or lower).
			if float64(sent) > 0.02*float64(total) && worst > -35 {
				t.Errorf("%s, seed %d: %d of %d frames of a far-end-only call were transmitted, their echo only %.0f dB below the microphone's", c.name, seed, sent, total, -worst)
			}
		}
	}
}
