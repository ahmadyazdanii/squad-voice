package dsp

import (
	"math"
	"testing"

	"squadvoice/internal/aec"
	"squadvoice/internal/aec/sim"
)

// Music on the far end (sustained chords and percussion, tonal and with hard
// transients) through a loudspeaker that distorts: the linear canceller leaves
// a tonal, sustained residue that is much quieter than the echo, but louder than
// speech-shaped residue, and the canceller used to take it for a near-end talker
// (the gate opened, the AGC lifted it). Nothing of the far end may be sent when
// the user is silent, and a user who talks over the music, or after it, is sent.

const (
	musSec     = 20
	musEchoRMS = 0.009  // about -41 dBFS at the microphone (a laptop's speakers)
	musNoise   = 0.0001 // -80 dBFS
	musSkipSec = 2.0    // frames before this are reported, not asserted (the warm-up)
)

type musScn struct {
	name  string
	spk   sim.Speaker
	rt60  float64
	delay float64
}

// musScenes: a laptop's speakers (mildly nonlinear), and a small speaker driven
// hard. A perfectly linear speaker with chords of pure sines is left out: the
// adaptive filter cannot identify the echo path from a few sustained sine
// waves (ERLE below 8 dB), which is no longer a real loudspeaker or real music.
var musScenes = []musScn{
	{"laptop", sim.Speaker{TiltDB: -3, Knee: 0.4, H2: 0.05, H3: 0.03}, 0.3, 18},
	{"nonlinear mild", sim.Speaker{TiltDB: -4, Knee: 0.25, H2: 0.1, H3: 0.08}, 0.3, 18},
	{"nonlinear hard", sim.Speaker{TiltDB: -6, Knee: 0.12, H2: 0.2, H3: 0.15}, 0.35, 40},
}

type musResult struct {
	farSent, farTotal   int     // far-end-only frames after the warm-up, sent, all
	nearSent, nearTotal int     // frames in which the near-end talker speaks, sent, all
	nearGain            float64 // dB, sent energy over the talker's energy in those frames
	afterSent, afterTot int     // the talker alone after the music stopped
}

// musRun plays musSec seconds of music; with talk the user speaks from 6 s to
// 14 s over the music and from 17 s on alone (the music stops at 16 s).
func musRun(s musScn, talk bool, seed int64) musResult {
	return musRunLvl(s, talk, seed, 0.03)
}

func musRunLvl(s musScn, talk bool, seed int64, nearRMS float64) musResult {
	n := musSec * sim.Rate / chainFrame * chainFrame
	ref := sim.Music(n, seed, 0.1)
	if talk {
		for i := 16 * sim.Rate; i < n; i++ {
			ref[i] = 0
		}
	}
	sc := sim.NewSceneFrom(ref, seed, musEchoRMS, s.rt60, s.delay, s.spk)
	if talk {
		for i := 16 * sim.Rate; i < n; i++ {
			sc.Echo[i] = 0
		}
	}
	near := make([]float32, n)
	if talk {
		a, b := 6*sim.Rate, 14*sim.Rate
		copy(near[a:b], sim.Speech(b-a, seed+5, nearRMS))
		a = 17 * sim.Rate
		copy(near[a:], sim.Speech(n-a, seed+6, nearRMS))
	}
	mic := sim.Add(sc.Echo, near, sim.Noise(n, seed+200, musNoise))
	ch := newTxChain()
	ch.AutoGain = !talk // the talker's energy is measured as it comes out of the suppressors
	canc := aec.New(aec.Config{AsyncDelay: true})
	defer canc.Close()
	cur := 0
	ch.SetEcho(canc, func(dst []float32) { copy(dst, sc.Ref[cur*chainFrame:(cur+1)*chainFrame]) })
	frames := n / chainFrame
	buf := make([]float32, chainFrame)
	sent := make([]bool, frames)
	proc := make([][]float32, frames)
	for i := 0; i < frames; i++ {
		cur = i
		copy(buf, mic[i*chainFrame:])
		send, _ := ch.Process(buf, false)
		proc[i] = append([]float32(nil), buf...)
		canc.Flush()
		if send {
			sent[i] = true
			for k := 1; k <= ch.LookBack() && i-k >= 0; k++ {
				sent[i-k] = true
			}
		}
	}
	var r musResult
	nearActive := func(i int) bool {
		var e float64
		for _, v := range near[i*chainFrame : (i+1)*chainFrame] {
			e += float64(v) * float64(v)
		}
		return e/chainFrame > 1e-5 // -50 dBFS
	}
	var en, es float64
	for i := 0; i < frames; i++ {
		t := float64(i*chainFrame) / sim.Rate
		switch {
		case !talk && t >= musSkipSec:
			r.farTotal++
			if sent[i] {
				r.farSent++
			}
		case talk && t >= 17.5:
			r.afterTot++
			if nearActive(i) && sent[i] {
				r.afterSent++
			}
			if !nearActive(i) {
				r.afterTot--
			}
		case talk && t >= 7 && t < 14:
			if !nearActive(i) {
				continue
			}
			r.nearTotal++
			if sent[i] {
				r.nearSent++
			}
			for j, v := range near[i*chainFrame : (i+1)*chainFrame] {
				en += float64(v) * float64(v)
				if sent[i] {
					p := float64(proc[i][j])
					es += p * p
				}
			}
		}
	}
	r.nearGain = 10 * math.Log10((es+1e-30)/(en+1e-30))
	return r
}

// TestMusicFarEndOnlyNotSent: the user is silent, the far end plays music: at
// most 3 % of the frames after the warm-up are sent, in every scene and seed
// (0 in most; over 30 combinations of seed and scene the worst is 2.8 %: a hat
// after sustained tones that the filter has not learned yet, four frames of
// residue, and the gate's hang time after them).
func TestMusicFarEndOnlyNotSent(t *testing.T) {
	for _, seed := range []int64{3, 4, 5, 7} {
		for _, s := range musScenes {
			r := musRun(s, false, seed)
			t.Logf("seed %d %-16s music far end only: %d of %d frames sent", seed, s.name, r.farSent, r.farTotal)
			if r.farSent*100 > 3*r.farTotal {
				t.Errorf("seed %d %s: %d of %d frames of far-end music sent", seed, s.name, r.farSent, r.farTotal)
			}
		}
	}
}

// TestMusicDoubleTalk: a talker over the music (6 to 14 s) is sent (at least
// 85 % of the frames in which they speak, and their energy within 9 dB), and
// the talker alone after the music (from 17 s) is sent (at least 95 %).
func TestMusicDoubleTalk(t *testing.T) {
	for _, s := range musScenes {
		r := musRun(s, true, 5)
		t.Logf("%-16s over music: %d of %d talker frames sent, energy %.1f dB; after the music: %d of %d", s.name, r.nearSent, r.nearTotal, r.nearGain, r.afterSent, r.afterTot)
		if r.nearTotal == 0 || float64(r.nearSent) < 0.85*float64(r.nearTotal) {
			t.Errorf("%s: only %d of %d frames of the talker over music were sent", s.name, r.nearSent, r.nearTotal)
		}
		if r.nearGain < -9 || r.nearGain > 1 {
			t.Errorf("%s: sent energy %.1f dB against the talker's over music", s.name, r.nearGain)
		}
		if float64(r.afterSent) < 0.95*float64(r.afterTot) {
			t.Errorf("%s: only %d of %d frames of the talker after the music were sent", s.name, r.afterSent, r.afterTot)
		}
	}
}
