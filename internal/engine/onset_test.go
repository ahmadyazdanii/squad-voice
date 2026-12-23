package engine

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"squadvoice/internal/config"
	"squadvoice/internal/dsp"
	"squadvoice/internal/jitter"
)

const onsetSeed = 7

// voiced is a vowel-like voiced signal (pulse train through four formant
// resonators) with a 3.5 Hz syllable envelope; the AI voice check takes it
// for speech.
func voiced(n int, f0, level float64) []float32 {
	x := make([]float32, n)
	type res struct{ a1, a2, g, y1, y2 float64 }
	mk := func(f, bw float64) *res {
		r := math.Exp(-math.Pi * bw / 48000)
		return &res{a1: 2 * r * math.Cos(2*math.Pi*f/48000), a2: -r * r, g: 1 - r}
	}
	fs := []*res{mk(700, 110), mk(1200, 120), mk(2600, 180), mk(3400, 250)}
	ph := 0.0
	for i := range x {
		t := float64(i) / 48000
		ph += f0 * (1 + 0.03*math.Sin(2*math.Pi*5*t)) / 48000
		var src float64
		if ph >= 1 {
			ph--
			src = 1
		}
		env := 0.55 + 0.45*math.Sin(2*math.Pi*3.5*t)
		var y float64
		for k, r := range fs {
			o := r.g*src + r.a1*r.y1 + r.a2*r.y2
			r.y2, r.y1 = r.y1, o
			y += o / float64(k+1)
		}
		x[i] = float32(level * env * y)
	}
	return x
}

// offline runs the capture chain the engine uses (AI mode, manual threshold,
// seeded gate) over x and returns the number of frames the gate sent, the
// look-back frames it asked for, and the look-back of the first send.
func offline(x []float32) (sent, lookback, firstLB int) {
	c := dsp.NewCaptureChain()
	c.Noise, c.AutoGain, c.AutoSens = dsp.NoiseAI, false, false
	c.Gate = dsp.NewGateSeeded(onsetSeed)
	c.Gate.SetThreshold(-45)
	f := make([]float32, frameSamples)
	first := true
	for i := 0; i+frameSamples <= len(x); i += frameSamples {
		copy(f, x[i:i+frameSamples])
		if s, _ := c.Process(f, false); s {
			sent++
			lookback += c.LookBack()
			if first {
				firstLB, first = c.LookBack(), false
			}
		}
	}
	return
}

// onsetScript is 40 silent frames, an 80 ms unvoiced onset (high-passed noise,
// like an "s"), a vowel and 2 s of silence. The network takes a few frames to
// call the onset voice, so the gate holds frames back and asks for them to be
// looked back.
func onsetScript(t *testing.T) (x []float32, wantSent, wantLB int) {
	t.Helper()
	x = make([]float32, 48000*4)
	r := rand.New(rand.NewPCG(1, 1))
	start := 40*frameSamples + 300
	n := 80 * 48
	var prev float64
	for i := 0; i < n; i++ {
		w := r.NormFloat64()
		x[start+i] = float32(0.05 * (w - prev) * 0.7)
		prev = w
	}
	copy(x[start+n:], voiced(48000*12/10, 130, 0.5))
	sent, lb, first := offline(x)
	if first < 1 {
		t.Fatalf("test signal needs a held-back onset frame, got %d", first)
	}
	return x, sent, lb
}

func aiNode(t *testing.T, name string) *node {
	n := newNode(t, name, func(s *config.Settings) {
		s.NoiseMode, s.AutoGain, s.AutoSensitivity, s.GateThresholdDB = config.NoiseAI, false, false, -45
	})
	n.e.cap.chain.Gate = dsp.NewGateSeeded(onsetSeed) // before audio runs
	return n
}

func (n *node) packetsFrom(user uint8) []tapPacket {
	n.tapMu.Lock()
	defer n.tapMu.Unlock()
	var out []tapPacket
	for _, p := range n.pkts {
		if p.user == user {
			out = append(out, p)
		}
	}
	return out
}

// The frames the voice check held back are sent before the frame that opened
// the gate: every packet of the talkspurt arrives once, in order, with
// consecutive sequence numbers, and only the final one carries the last flag.
func TestHeldBackOnsetFramesAreSentInOrder(t *testing.T) {
	bubble(t, func(t *testing.T) {
		x, wantSent, wantLB := onsetScript(t)
		a := aiNode(t, "Alice")
		b := newNode(t, "Bob", nil)
		room(t, a, b)
		waitFor(t, "audio", func() bool { return a.fac.c() != nil && a.fac.c().running.Load() })
		aliceID := a.e.Snapshot().Self.ID
		time.Sleep(100 * time.Millisecond)
		if n := len(b.packetsFrom(aliceID)); n != 0 {
			t.Fatalf("%d packets before speech", n)
		}
		a.fac.c().setScript(x)
		waitFor(t, "last frame", func() bool {
			p := b.packetsFrom(aliceID)
			return len(p) > 0 && p[len(p)-1].flags&jitter.FlagLast != 0
		})
		time.Sleep(200 * time.Millisecond)
		pk := b.packetsFrom(aliceID)
		if len(pk) != wantSent+wantLB {
			t.Errorf("%d packets, want %d sent frames + %d held-back frames", len(pk), wantSent, wantLB)
		}
		lasts := 0
		for i, p := range pk {
			if i > 0 && p.seq != pk[i-1].seq+1 {
				t.Fatalf("packet %d: seq %d after %d", i, p.seq, pk[i-1].seq)
			}
			if p.flags&jitter.FlagLast != 0 {
				lasts++
				if i != len(pk)-1 {
					t.Errorf("last flag on packet %d of %d", i, len(pk))
				}
			}
		}
		if lasts != 1 {
			t.Errorf("%d packets with the last flag", lasts)
		}
		t.Logf("%d packets, %d of them held-back onset frames", len(pk), wantLB)
	})
}

// Nothing is sent while muted or server-muted, speech frames included; sending
// resumes afterwards with consecutive numbers and no old frames.
func TestNothingSentWhileMutedOrServerMuted(t *testing.T) {
	bubble(t, func(t *testing.T) {
		x, _, _ := onsetScript(t)
		a := newNode(t, "Alice", nil)
		b := aiNode(t, "Bob")
		room(t, a, b)
		waitFor(t, "audio", func() bool { return b.fac.c() != nil && b.fac.c().running.Load() })
		bobID := b.e.Snapshot().Self.ID
		play := func(what string) {
			b.fac.c().setScript(x)
			time.Sleep(4*time.Second + 200*time.Millisecond)
			_ = what
		}

		b.e.SetMuted(true)
		waitFor(t, "muted", func() bool { return b.e.Snapshot().Self.Muted })
		play("muted")
		if n := len(a.packetsFrom(bobID)); n != 0 {
			t.Fatalf("%d packets while muted", n)
		}
		b.e.SetMuted(false)

		if err := a.e.SetServerMuted(bobID, true); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "server muted", func() bool { return b.e.Snapshot().Self.ServerMuted })
		play("server muted")
		if n := len(a.packetsFrom(bobID)); n != 0 {
			t.Fatalf("%d packets while server-muted", n)
		}
		if b.e.Snapshot().Talking {
			t.Error("talking while server-muted")
		}
		if err := a.e.SetServerMuted(bobID, false); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "server unmuted", func() bool { return !b.e.Snapshot().Self.ServerMuted })
		time.Sleep(300 * time.Millisecond)

		play("after")
		pk := a.packetsFrom(bobID)
		if len(pk) < 20 {
			t.Fatalf("only %d packets after unmuting", len(pk))
		}
		lasts := 0
		for i, p := range pk {
			if i > 0 && p.seq != pk[i-1].seq+1 {
				t.Fatalf("packet %d: seq %d after %d", i, p.seq, pk[i-1].seq)
			}
			if p.flags&jitter.FlagLast != 0 {
				lasts++
			}
		}
		if lasts != 1 || pk[len(pk)-1].flags&jitter.FlagLast == 0 {
			t.Errorf("last flags: %d, on the final packet: %v", lasts, pk[len(pk)-1].flags&jitter.FlagLast != 0)
		}
	})
}
