package engine

import (
	"math"
	"testing"
	"time"

	"squadvoice/internal/codec"
	"squadvoice/internal/config"
	"squadvoice/internal/proto"
	"squadvoice/internal/udpsock"
)

// allSame reports whether the last k packet sizes at n are all want.
func (n *node) steadyAt(want, k int) bool {
	s := n.lastSizes(k)
	if len(s) < k {
		return false
	}
	for _, v := range s {
		if v != want {
			return false
		}
	}
	return true
}

// A sender's quality setting changes its packet size live, without a restart.
func TestVoiceQualityAppliesLive(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		b := newNode(t, "Bob", nil)
		room(t, a, b)
		waitFor(t, "audio", func() bool { return a.fac.c() != nil && b.fac.r() != nil })
		a.fac.c().setAmp(0.3)

		cases := []struct {
			q    string
			size int
		}{{config.QualityMedium, 70}, {config.QualityLow, 50}, {config.QualityHigh, 100}, {config.QualityLow, 50}, {config.QualityMedium, 70}}
		for _, c := range cases {
			a.cfg.Update(func(s *config.Settings) { s.VoiceQuality = c.q })
			a.e.ApplyConfig()
			waitFor(t, c.q+" packets", func() bool { return b.steadyAt(c.size, 25) })
		}
		// A value this version does not know is treated as medium.
		a.cfg.Update(func(s *config.Settings) { s.VoiceQuality = "bogus" })
		a.e.ApplyConfig()
		waitFor(t, "unknown quality is medium", func() bool { return b.steadyAt(70, 25) })
		// The default for a fresh config is medium.
		if got := config.Default().VoiceQuality; got != config.QualityMedium {
			t.Fatalf("default %q", got)
		}
	})
}

// Loss reported by others turns FEC on, which raises the rate; the packet size
// stays constant per setting (CBR) whatever is said.
func TestAdaptiveFECChangesRate(t *testing.T) {
	bubble(t, func(t *testing.T) {
		for _, c := range []struct {
			q       string
			off, on int
		}{{config.QualityLow, 50, 60}, {config.QualityMedium, 70, 80}, {config.QualityHigh, 100, 100}} {
			a := newNode(t, "Alice", func(s *config.Settings) { s.VoiceQuality = c.q })
			b := newNode(t, "Bob", nil)
			room(t, a, b)
			waitFor(t, "audio", func() bool { return a.fac.c() != nil && b.fac.r() != nil })
			a.fac.c().setAmp(0.3)
			waitFor(t, c.q+" without loss", func() bool { return b.steadyAt(c.off, 25) })
			a.e.testLoss.Store(10)
			waitFor(t, c.q+" with loss", func() bool { return b.steadyAt(c.on, 25) })
			a.e.testLoss.Store(0)
			// 30 s of quiet are needed to turn it off: still on a second later.
			time.Sleep(300 * time.Millisecond)
			if !b.steadyAt(c.on, 10) {
				t.Fatalf("%s: FEC turned off without the 30 s hold-off", c.q)
			}
		}
	})
}

func TestFECLoss(t *testing.T) {
	r := []proto.RosterEntry{{ID: 1, Loss: 40}, {ID: 2, Loss: 3}, {ID: 3, Loss: 7}}
	if got := fecLoss(r, 1, -1); got != 7 {
		t.Fatalf("worst %d, self excluded", got)
	}
	if got := fecLoss(r, 9, -1); got != 40 {
		t.Fatalf("worst %d", got)
	}
	if fecLoss(nil, 0, -1) != 0 || fecLoss(r[:1], 1, -1) != 0 {
		t.Fatal("alone in the room must be 0")
	}
	// our own uplink counts, and our own roster entry does not
	if got := fecLoss(r, 1, 12); got != 12 {
		t.Fatalf("own uplink ignored: %d", got)
	}
	if got := fecLoss(r, 1, 4); got != 7 {
		t.Fatalf("%d", got)
	}
}

// The automatic threshold follows the room noise and is shown in the snapshot;
// switching it off returns to the stored manual value.
func TestAutoSensitivityThreshold(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		a.e.SetMicTest(true)
		waitFor(t, "audio", func() bool { return a.fac.c() != nil })
		a.fac.c().setAmp(0.0012) // a steady hum around -61 dBFS
		waitFor(t, "threshold follows the hum", func() bool {
			th := a.e.Snapshot().ThresholdDB
			return th > -52 && th < -47
		})
		if a.e.Snapshot().Talking {
			t.Fatal("the hum is being transmitted")
		}
		a.cfg.Update(func(s *config.Settings) { s.AutoSensitivity = false; s.GateThresholdDB = -42 })
		a.e.ApplyConfig()
		waitFor(t, "manual threshold", func() bool { return math.Abs(a.e.Snapshot().ThresholdDB+42) < 0.01 })
		a.cfg.Update(func(s *config.Settings) { s.AutoSensitivity = true })
		a.e.ApplyConfig()
		waitFor(t, "automatic again", func() bool { th := a.e.Snapshot().ThresholdDB; return th > -52 && th < -47 })
	})
}

// Loopback traffic (the host's own client) does not count as network use.
func TestDataMeterIgnoresLoopback(t *testing.T) {
	bubble(t, func(t *testing.T) {
		// Both on one machine, so that all their traffic is loopback.
		dir := t.TempDir()
		a := newNodeAt(t, "Alice", dir, false, nil, false, loopbackInvites)
		b := newNodeAt(t, "Bob", t.TempDir(), false, nil, false, onMachineOf(t, dir))
		room(t, a, b)
		waitFor(t, "audio", func() bool { return a.fac.c() != nil && b.fac.r() != nil })
		a.fac.c().setAmp(0.3)
		waitFor(t, "B hears A", func() bool { return b.fac.r().avg(200*time.Millisecond) > 0.03 })
		for _, n := range []*node{a, b} {
			d := n.e.Snapshot().Data
			if d.UpBytes != 0 || d.DownBytes != 0 || d.UpKbps != 0 || d.DownKbps != 0 {
				t.Fatalf("%s counted loopback traffic: %+v", n.e.userName(), d)
			}
		}
		a.e.Leave()
		if d := a.e.Snapshot().Data; d != (DataView{}) {
			t.Fatalf("data after leaving: %+v", d)
		}
	})
}

// What Activity reports for the settings screen changes with the threshold
// marker and the data line, and only while the settings screen asks for detail.
func TestActivityIncludesDataAndThresholdOnlyInDetail(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		a.e.SetMicTest(true)
		waitFor(t, "audio", func() bool { return a.fac.c() != nil })
		a.fac.c().setAmp(0.0012)
		waitFor(t, "threshold settled", func() bool { th := a.e.Snapshot().ThresholdDB; return th > -52 && th < -47 })
		a.e.SetMeterDetail(true) // the peak hold needs a few seconds to settle after the start
		waitFor(t, "peak settled", func() bool {
			s0 := a.e.Activity()
			time.Sleep(150 * time.Millisecond)
			return s0 == a.e.Activity()
		})
		stable := func(detail bool) bool {
			a.e.SetMeterDetail(detail)
			s0 := a.e.Activity()
			time.Sleep(200 * time.Millisecond)
			return s0 == a.e.Activity()
		}
		if !stable(false) {
			t.Error("Activity changes while the settings screen is closed and nothing is happening")
		}
		if !stable(true) {
			t.Error("Activity changes with a steady hum and a settled threshold")
		}
		// Moving the threshold moves the signature.
		a.e.SetMeterDetail(true)
		s0 := a.e.Activity()
		a.fac.c().setAmp(0.003) // threshold rises by ~15 dB within seconds
		waitFor(t, "threshold moved", func() bool { return a.e.Activity() != s0 })
		a.e.SetMeterDetail(false)
	})
}

// The wire size is what the sender's meter counts per voice packet. Protocol v2
// seals the Opus bytes: 27 bytes more than v1 (107, 127 and 157) per packet, and
// 64 more for the sender signature.
func TestVoiceWireSizes(t *testing.T) {
	for _, c := range []struct {
		q     codec.Quality
		bytes int
		kbps  float64
	}{{codec.QualityLow, 198, 79.2}, {codec.QualityMedium, 218, 87.2}, {codec.QualityHigh, 248, 99.2}} {
		if got := VoiceWireBytes(c.q); got != c.bytes {
			t.Errorf("%v: %d bytes, want %d", c.q, got, c.bytes)
		}
		if got := VoiceWireKbps(c.q); math.Abs(got-c.kbps) > 0.01 {
			t.Errorf("%v: %.2f kbit/s, want %.1f", c.q, got, c.kbps)
		}
	}
}

// The mic test plays the voice through Opus at the selected quality, on its
// own encoder and decoder, without touching the live encoder or sequence.
func TestMicTestUsesSelectedQualityOnSeparateCodec(t *testing.T) {
	a := newNode(t, "Alice", nil)
	c := &a.e.cap
	c.apply(a.e.capSet.Load())
	liveBefore, seqBefore := c.enc.Current(), c.seq
	in := make([]float32, frameSamples)
	work := make([]float32, frameSamples)
	lastOut := func(q codec.Quality) []float32 {
		c.testTalking = false
		c.applied = &capSettings{quality: q}
		for k := 0; k < 60; k++ {
			for i := range in {
				ph := float64(k*frameSamples+i) / 48000
				in[i] = float32(0.2*math.Sin(2*math.Pi*300*ph) + 0.1*math.Sin(2*math.Pi*2100*ph) + 0.05*math.Sin(2*math.Pi*5300*ph))
			}
			copy(work, in)
			out := c.throughCodec(work)
			if k == 59 {
				return append([]float32(nil), out...)
			}
		}
		return nil
	}
	low, high := lastOut(codec.QualityLow), lastOut(codec.QualityHigh)
	var diff float64
	for i := range low {
		diff += math.Abs(float64(low[i] - high[i]))
	}
	if diff < 0.5 {
		t.Fatalf("low and high sound alike (difference %.3f)", diff)
	}
	if got := c.testEnc.Current().Bitrate; got != codec.QualityHigh.Bitrate(false) {
		t.Fatalf("test encoder at %d bit/s after selecting High", got)
	}
	if c.enc.Current() != liveBefore || c.seq != seqBefore {
		t.Fatal("the mic test touched the live encoder or sequence")
	}
	if n := testing.AllocsPerRun(100, func() { copy(work, in); c.throughCodec(work) }); n != 0 {
		t.Fatalf("mic test path allocates %.1f per frame", n)
	}
}

// Nothing extra reaches the network while the test runs in a room.
func TestMicTestInRoomSendsNothingExtra(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		b := newNode(t, "Bob", nil)
		room(t, a, b)
		waitFor(t, "audio", func() bool { return a.fac.c() != nil && b.fac.r() != nil })
		a.e.SetMuted(true)
		waitFor(t, "quiet", func() bool { return b.fac.r().avg(100*time.Millisecond) < 0.001 })
		n0 := b.sizeCount()
		a.e.SetMicTest(true)
		a.fac.c().setAmp(0.3)
		waitFor(t, "loopback", func() bool { return a.fac.r().avg(200*time.Millisecond) > 0.03 })
		time.Sleep(300 * time.Millisecond)
		if b.sizeCount() != n0 {
			t.Fatalf("%d packets sent during the mic test while muted", b.sizeCount()-n0)
		}
	})
}

// onCapture with everything on: chain with automatic sensitivity, adaptive FEC,
// and the mic test through Opus. It must not allocate.
func captureRig(t testing.TB) (*Engine, [][]float32) {
	cfg := config.Open("")
	cfg.Update(func(s *config.Settings) { s.NoiseMode, s.AutoGain = config.NoiseAI, true })
	e, err := New(Options{Config: cfg, DisableHotkeys: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	e.micTest.Store(true)
	e.testLoss.Store(10)
	frames := make([][]float32, 50)
	for k := range frames {
		frames[k] = make([]float32, frameSamples)
		for i := range frames[k] {
			ph := float64(k*frameSamples+i) / 48000
			frames[k][i] = float32(0.2*math.Sin(2*math.Pi*300*ph)*math.Abs(math.Sin(math.Pi*3*ph)) + 0.001*math.Sin(2*math.Pi*50*ph))
		}
	}
	return e, frames
}

func TestOnCaptureAllocatesNothing(t *testing.T) {
	e, frames := captureRig(t)
	work := make([]float32, frameSamples)
	i := 0
	step := func() {
		copy(work, frames[i%len(frames)])
		e.onCapture(work)
		e.loop.clear()
		i++
	}
	for k := 0; k < 300; k++ { // warm up: floor, FEC, both codecs
		step()
	}
	if n := testing.AllocsPerRun(300, step); n != 0 {
		t.Fatalf("onCapture allocates %.1f per frame", n)
	}
}

func BenchmarkOnCapture(b *testing.B) {
	e, frames := captureRig(b)
	work := make([]float32, frameSamples)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copy(work, frames[i%len(frames)])
		e.onCapture(work)
		e.loop.clear()
	}
}

// A guest sees its own upload and download loss (0 on a clean link) and every
// row shows 0; the host's own client talks over loopback, so it gets no
// connection line at all.
func TestSnapshotLinkFigures(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		b := newNode(t, "Bob", nil)
		room(t, a, b)
		waitFor(t, "Bob's link figures", func() bool {
			s := b.e.Snapshot().Self
			return s.LinkKnown && s.UpLossPct == 0 && s.DownLossPct == 0
		})
		waitFor(t, "rows", func() bool {
			u, ok := b.userByName("Alice")
			return ok && u.PingMs >= 0 && len(b.e.Snapshot().Users) == 2
		})
		for _, n := range []*node{a, b} {
			for _, u := range n.e.Snapshot().Users {
				if u.LossPct != 0 {
					t.Fatalf("%s shows %d%% loss for %s on a perfect link", n.e.Snapshot().Self.Name, u.LossPct, u.Name)
				}
			}
		}
		if s := a.e.Snapshot().Self; s.LinkKnown {
			t.Fatalf("the host's loopback link must not be shown: %+v", s)
		}
	})
}

// The voice figures are the total without the video; video never exceeds the
// total, so voice is never negative.
func TestNewDataView(t *testing.T) {
	r := udpsock.Rates{Up: 3000, Down: 250, VideoUp: 2900, VideoDown: 0}
	d := newDataView(r, 40_000_000, 2_000_000, 38_000_000, 0, 0, 0)
	if d.UpKbps != 3000 || d.UpBytes != 40_000_000 {
		t.Fatalf("totals changed meaning: %+v", d)
	}
	if d.VideoUpKbps != 2900 || d.VoiceUpKbps != 100 || d.VoiceDownKbps != 250 || d.VideoDownKbps != 0 {
		t.Fatalf("rates %+v", d)
	}
	if d.VoiceUpBytes != 2_000_000 || d.VideoUpBytes != 38_000_000 || d.VoiceDownBytes != 2_000_000 {
		t.Fatalf("bytes %+v", d)
	}
	// Skewed counters (video read after the total) are clamped.
	d = newDataView(udpsock.Rates{Up: 100, VideoUp: 130}, 1000, 0, 1200, 5, 0, 0)
	if d.VoiceUpBytes != 0 || d.VideoUpBytes != 1000 || d.VoiceUpKbps != 0 || d.VideoDownBytes != 0 {
		t.Fatalf("clamp %+v", d)
	}
}
