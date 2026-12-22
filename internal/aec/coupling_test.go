package aec

import (
	"testing"

	"squadvoice/internal/aec/sim"
)

// runCoupling feeds mic and ref (the reference as the canceller is given it)
// through a canceller and reports the frame at which the coupling was first
// found (-1: never).
func runCoupling(t *testing.T, mic, ref []float32) (first int, c *Canceller) {
	t.Helper()
	c = New(Config{})
	t.Cleanup(c.Close)
	out := make([]float32, FrameSize)
	first = -1
	for i := 0; i+FrameSize <= len(mic); i += FrameSize {
		c.Process(mic[i:i+FrameSize], ref[i:i+FrameSize], out)
		if c.cp.on && first < 0 {
			first = i / FrameSize
		}
	}
	return first, c
}

// Whatever the alignment of the reference, a microphone that carries the echo
// of it follows its level; a microphone that does not (headphones, a talker
// that is not related to the far end) does not, however talkative both are.
func TestCouplingFindsEchoNotCoincidence(t *testing.T) {
	const sec = 12
	n := sec * sim.Rate / FrameSize * FrameSize
	// Echo of the far end, the reference shifted by 80 ms (not aligned to the
	// echo by anything the filter could use) and jittered.
	sc := sim.NewScene(n, 3, 0.1, 0.03, 0.25, 40, sim.Speaker{TiltDB: -4, Knee: 0.25, H2: 0.1, H3: 0.08})
	mic := sim.Add(sc.Echo, sim.Noise(n, 4, 0.0003))
	shifted := make([]float32, n)
	copy(shifted[4*FrameSize:], sc.Ref)
	first, c := runCoupling(t, mic, shifted)
	if first < 0 || first > 150 {
		t.Errorf("echo behind a mis-timed reference: coupling found at frame %d (r %.2f)", first, c.cp.R)
	}
	if !c.cp.on {
		t.Errorf("coupling lost at the end (r %.2f)", c.cp.R)
	}

	// No echo: a talker as talkative as the far end, 20 seeds.
	fp := 0
	for seed := int64(1); seed <= 20; seed++ {
		ref := sim.Speech(n, seed, 0.1)
		mic := sim.Add(sim.Speech(n, seed+2000, 0.1), sim.Noise(n, seed+5, 0.0003))
		if first, _ := runCoupling(t, mic, ref); first >= 0 {
			fp++
		}
	}
	if fp > 0 {
		t.Errorf("coupling found in %d of 20 runs without any echo", fp)
	}
}
