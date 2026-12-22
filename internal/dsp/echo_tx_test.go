package dsp

import (
	"fmt"
	"math"
	"testing"

	"squadvoice/internal/aec"
	"squadvoice/internal/aec/sim"
)

// What the far end hears: the whole capture chain (echo canceller, AI noise
// suppression, AGC, voice-activation gate) run on a far-end-only call, the
// user silent, with the output switching from headphones to speakers at 10 s.
// Reported: of the frames that would be transmitted, their echo energy
// relative to the echo at the microphone.

const (
	txPre      = 10.0 // seconds on headphones
	txNearRMS  = 0.03
	txNoiseRMS = 0.0003
)

type txScn struct {
	name   string
	overDB float64
	spk    sim.Speaker
	rt60   float64
	delay  float64
}

var txScenes = []txScn{
	{"a laptop +9 dB linear", 9, sim.Speaker{}, 0.25, 40},
	{"a laptop +12 dB linear", 12, sim.Speaker{}, 0.35, 60},
	{"b nonlinear mild +9 dB", 9, sim.Speaker{TiltDB: -4, Knee: 0.25, H2: 0.1, H3: 0.08}, 0.25, 40},
	{"b nonlinear hard +12 dB", 12, sim.Speaker{TiltDB: -6, Knee: 0.12, H2: 0.2, H3: 0.15}, 0.35, 60},
}

type txResult struct {
	frames   [4]int     // sent frames per window
	total    [4]int     // frames per window
	relDB    [4]float64 // sent echo energy over mic echo energy, dB (-Inf: nothing sent)
	nearGain float64
}

var txWin = [][2]float64{{0, 0.5}, {0.5, 1}, {1, 2}, {2, 6}}

// newTxChain is a capture chain whose outcome depends on the input only: the
// gate's random overhang (RFC 6562) is seeded, and the clock behind the AI
// fallback (a frame that takes more than 10 ms) is a counter, so a slow or busy
// machine cannot change what is sent.
func newTxChain() *CaptureChain {
	ch := NewCaptureChain()
	ch.Gate = NewGateSeeded(1)
	var tn int64
	ch.Now = func() int64 { tn += 1e6; return tn }
	ch.AutoSens = true
	return ch
}

// txRun runs sec seconds after the switch. When nearTalk is set the near-end
// talker speaks from 2 s after the switch on (double talk) and nearGain is
// measured over the sent frames there.
func txRun(s txScn, sec float64, nearTalk bool, seed int64) (r txResult, ch *CaptureChain) {
	return txRunRef(s, sec, nearTalk, seed, nil)
}

// refMangle fills dst with the reference the canceller is given for frame i,
// instead of the frame of ref that was really played with it: a reference that
// the pairing of the two capture streams got wrong.
type refMangle func(ref []float32, i int, dst []float32)

// txRunRef is txRun with a reference that may be mangled (nil: as played).
func txRunRef(s txScn, sec float64, nearTalk bool, seed int64, mangle refMangle) (r txResult, ch *CaptureChain) {
	n := int((txPre+sec)*sim.Rate) / chainFrame * chainFrame
	echoRMS := txNearRMS * math.Pow(10, s.overDB/20)
	sc := sim.NewScene(n, seed, 0.1, echoRMS, s.rt60, s.delay, s.spk)
	nearEnd := make([]float32, n)
	if nearTalk {
		a := int((txPre + 2) * sim.Rate)
		copy(nearEnd[a:], sim.Speech(n-a, seed+7, txNearRMS))
	}
	mic := sim.Add(sc.Echo, nearEnd, sim.Noise(n, seed+200, txNoiseRMS))
	n0 := int(txPre * sim.Rate)
	pre := sim.Noise(n0, seed+300, txNoiseRMS)
	copy(mic[:n0], pre) // headphones: nothing of the far end reaches the microphone
	for i := 0; i < n0; i++ {
		sc.Echo[i] = 0
	}
	ch = newTxChain()
	canc := aec.New(aec.Config{AsyncDelay: true})
	defer canc.Close()
	frames := n / chainFrame
	f0 := n0 / chainFrame
	cur := 0
	ref := func(dst []float32) { copy(dst, sc.Ref[cur*chainFrame:(cur+1)*chainFrame]) }
	if mangle != nil {
		ref = func(dst []float32) { mangle(sc.Ref, cur, dst) }
	}
	buf := make([]float32, chainFrame)
	// sent[i] says the processed frame i is transmitted (also through look-back).
	sent := make([]bool, frames)
	processed := make([][]float32, frames)
	for i := 0; i < frames; i++ {
		cur = i
		if i == f0 {
			ch.SetEcho(canc, ref)
		}
		copy(buf, mic[i*chainFrame:])
		send, _ := ch.Process(buf, false)
		processed[i] = append([]float32(nil), buf...)
		canc.Flush()
		if send {
			sent[i] = true
			for k := 1; k <= ch.LookBack() && i-k >= 0; k++ {
				sent[i-k] = true
			}
		}
	}
	for w, x := range txWin {
		a, b := f0+int(x[0]*50), f0+int(x[1]*50)
		var eSent, eEcho float64
		for i := a; i < b && i < frames; i++ {
			r.total[w]++
			for _, v := range sc.Echo[i*chainFrame : (i+1)*chainFrame] {
				eEcho += float64(v) * float64(v)
			}
			if sent[i] {
				r.frames[w]++
				for _, v := range processed[i] {
					eSent += float64(v) * float64(v)
				}
			}
		}
		r.relDB[w] = 10 * math.Log10(eSent/eEcho)
	}
	if nearTalk {
		a, b := f0+2*50, frames
		var xy, xx float64
		for i := a; i < b; i++ {
			if !sent[i] {
				continue
			}
			for j, v := range processed[i] {
				x := float64(nearEnd[i*chainFrame+j])
				xy += x * float64(v)
				xx += x * x
			}
		}
		_ = xy
		var en, es float64
		for i := a; i < b; i++ {
			for j := 0; j < chainFrame; j++ {
				x := float64(nearEnd[i*chainFrame+j])
				en += x * x
				if sent[i] {
					v := float64(processed[i][j])
					es += v * v
				}
			}
		}
		r.nearGain = 10 * math.Log10(es/en)
	}
	return
}

func (r txResult) String() string {
	s := ""
	for w, x := range txWin {
		s += fmt.Sprintf(" %.1f-%.1fs:%2d/%2d fr %6.1f dB |", x[0], x[1], r.frames[w], r.total[w], r.relDB[w])
	}
	return s
}

// TestTransmittedEcho: from half a second after the output switched to
// speakers, what is sent of the far end is at least 37 dB below the echo at the
// microphone (the target is 40 dB; the measured range is 38 to 53 dB), or
// nothing is sent at all. The first half second is reported only.
func TestTransmittedEcho(t *testing.T) {
	for _, seed := range []int64{51, 52} {
		for _, s := range txScenes {
			r, _ := txRun(s, 8, false, seed)
			t.Logf("seed %d %-26s far end only, sent echo vs mic echo:%s", seed, s.name, r)
			for w := 1; w < len(txWin); w++ {
				if r.frames[w] > 0 && r.relDB[w] > -37 {
					t.Errorf("seed %d %s, %.1f-%.1f s: %d frames sent with echo only %.1f dB below the microphone's", seed, s.name, txWin[w][0], txWin[w][1], r.frames[w], -r.relDB[w])
				}
			}
			if r.frames[0] > 0 && r.relDB[0] > -30 {
				t.Errorf("seed %d %s, first 0.5 s: %d frames sent, echo only %.1f dB below", seed, s.name, r.frames[0], -r.relDB[0])
			}
		}
	}
}

// TestTransmittedDoubleTalk: with a talker joining the echo, what is sent holds
// the talker, at most 13 dB lower and not louder than the talker (an echo
// leaking through would add to it).
func TestTransmittedDoubleTalk(t *testing.T) {
	for _, s := range txScenes {
		r, _ := txRun(s, 14, true, 61)
		t.Logf("%-26s double talk: sent energy over near-end energy %.1f dB", s.name, r.nearGain)
		if r.nearGain < -13 || r.nearGain > 1 {
			t.Errorf("%s: sent energy %.1f dB against the talker's", s.name, r.nearGain)
		}
	}
}

// TestEchoOnWithoutEchoCostsNothing: headphones with the cancellation forced on
// (the reference plays, the microphone holds only the talker): after the
// warm-up (the first 1.2 s of reference activity, in which an echo is assumed
// until the filter shows there is none; it ends after 0.6 s of reference
// activity at the latest when no delay has been found) the talker is sent as
// before: at most 2 % of the frames and 0.5 dB of the energy are lost. The run
// is deterministic (see newTxChain): it does not depend on the machine's speed.
func TestEchoOnWithoutEchoCostsNothing(t *testing.T) {
	n := int(12*sim.Rate) / chainFrame * chainFrame
	other := sim.Speech(n, 9, 0.1)
	talker := sim.Speech(n, 10, txNearRMS*3)
	mic := sim.Add(talker, sim.Noise(n, 11, txNoiseRMS))
	run := func(echo bool) (sent int, energy float64) {
		ch := newTxChain()
		ch.AutoGain = false
		cur := 0
		if echo {
			canc := aec.New(aec.Config{AsyncDelay: true})
			defer canc.Close()
			ch.SetEcho(canc, func(dst []float32) { copy(dst, other[cur*chainFrame:(cur+1)*chainFrame]) })
			buf := make([]float32, chainFrame)
			for i := 0; i < n/chainFrame; i++ {
				cur = i
				copy(buf, mic[i*chainFrame:])
				if send, _ := ch.Process(buf, false); send && i >= 100 {
					sent++
					for _, v := range buf {
						energy += float64(v) * float64(v)
					}
				}
				canc.Flush()
			}
			return
		}
		buf := make([]float32, chainFrame)
		for i := 0; i < n/chainFrame; i++ {
			copy(buf, mic[i*chainFrame:])
			if send, _ := ch.Process(buf, false); send && i >= 100 {
				sent++
				for _, v := range buf {
					energy += float64(v) * float64(v)
				}
			}
		}
		return
	}
	sOff, eOff := run(false)
	sOn, eOn := run(true)
	t.Logf("sent frames %d without the canceller, %d with; energy %.2f dB", sOff, sOn, 10*math.Log10(eOn/eOff))
	if float64(sOn) < 0.98*float64(sOff) {
		t.Errorf("%d frames sent with the canceller, %d without (more than 2%% lost)", sOn, sOff)
	}
	if loss := 10 * math.Log10(eOn/eOff); loss < -0.5 {
		t.Errorf("the talker lost %.1f dB", -loss)
	}
}
