package engine

import (
	"math"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/audio"
	"squadvoice/internal/client"
	"squadvoice/internal/codec"
	"squadvoice/internal/config"
	"squadvoice/internal/proto"
)

// legacyPeer behaves like a v1.0.0 client on the wire: 20 ms frames, always
// 100-byte Opus packets (40 kbps CBR, complexity 5, FEC on, 10% loss hint),
// and a plain decoder for what it receives. It uses the current transport,
// which did not change.
type legacyPeer struct {
	t    *testing.T
	s    *client.Session
	enc  *codec.Encoder
	seq  uint16
	ph   float64
	mu   sync.Mutex
	dec  map[uint8]*codec.Decoder
	rms  map[uint8][]float64
	size map[int]int
	bad  int
}

func joinLegacy(t *testing.T, host *node, name string) *legacyPeer {
	t.Helper()
	enc, err := codec.NewEncoder()
	if err != nil {
		t.Fatal(err)
	}
	// What v1.0.0 configured.
	if err := enc.Apply(codec.Settings{Bitrate: codec.LegacyBitrate, FEC: true, LossPct: 10, Complexity: 5}); err != nil {
		t.Fatal(err)
	}
	l := &legacyPeer{t: t, enc: enc, dec: map[uint8]*codec.Decoder{}, rms: map[uint8][]float64{}, size: map[int]int{}}
	key, err := freshKey()
	if err != nil {
		t.Fatal(err)
	}
	// A device of its own on the test's network, with the product's timings.
	tn := netOf(t)
	l.s = client.New(client.Config{
		Key: key, Name: name, Bind4: "0.0.0.0:0", Network: tn.nw.Host(tn.addr(name)),
		Stamper: proto.NewStamper(nil, nil),
		OnVoice: l.onVoice,
	})
	t.Cleanup(l.s.Close)
	code, err := host.e.CreateInvite(time.Hour, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.s.ConnectInvite(code); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "legacy pending", func() bool { return len(host.e.Snapshot().Host.Pending) == 1 })
	if err := host.e.Allow(host.e.Snapshot().Host.Pending[0].ID, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "legacy connected", func() bool { return l.s.State() == client.StateConnected })
	waitFor(t, "legacy in roster", func() bool { return len(l.s.Status().Roster) >= 2 })
	return l
}

func (l *legacyPeer) onVoice(user uint8, _ uint16, _ byte, opus []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.size[len(opus)]++
	d := l.dec[user]
	if d == nil {
		d, _ = codec.NewDecoder()
		l.dec[user] = d
	}
	pcm := make([]float32, codec.FrameSamples)
	if err := d.Decode(opus, pcm); err != nil {
		l.bad++
		return
	}
	var s float64
	for _, v := range pcm {
		s += float64(v) * float64(v)
	}
	l.rms[user] = append(l.rms[user], math.Sqrt(s/float64(len(pcm))))
}

// speak sends frames of a 440 Hz tone for d, then a last frame.
func (l *legacyPeer) speak(d time.Duration) {
	pcm := make([]float32, codec.FrameSamples)
	pkt := make([]byte, codec.MaxPacketBytes)
	n := int(d / (20 * time.Millisecond))
	tk := time.NewTicker(20 * time.Millisecond)
	defer tk.Stop()
	for i := 0; i < n; i++ {
		<-tk.C
		for j := range pcm {
			pcm[j] = float32(0.3 * math.Sin(l.ph))
			l.ph += 2 * math.Pi * 440 / codec.SampleRate
		}
		m, err := l.enc.Encode(pcm, pkt)
		if err != nil || m != codec.LegacyPacketBytes {
			l.t.Fatalf("legacy encode: %d bytes, %v", m, err)
		}
		var flags byte
		if i == n-1 {
			flags = 1
		}
		if err := l.s.SendVoice(l.seq, flags, pkt[:m]); err != nil {
			l.t.Fatal(err)
		}
		l.seq++
	}
}

// heard returns how many frames from user decoded with energy of a tone.
func (l *legacyPeer) heard(user uint8) (loud, total int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.rms[user] {
		total++
		if r > 0.05 {
			loud++
		}
	}
	return
}

// Interoperability with v1.0.0 in both directions, on the wire: a fixed
// 100-byte / 40 kbps sender is heard by the current receiver, and every new
// quality (with and without FEC) is heard by a v1.0.0-style receiver and by
// the current one.
func TestInteropWithV100(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil) // current host and receiver
		if err := a.e.Host(); err != nil {
			t.Fatal(err)
		}
		a.waitPhase(PhaseConnected)
		waitFor(t, "audio", func() bool { return a.fac.r() != nil })
		old := joinLegacy(t, a, "Old")
		oldID := a.uid("Old")

		// 1. v1.0.0 sender -> current receiver.
		done := make(chan struct{})
		go func() { old.speak(1500 * time.Millisecond); close(done) }()
		waitFor(t, "current receiver plays the v1.0.0 sender", func() bool { return a.fac.r().avg(150*time.Millisecond) > 0.05 })
		<-done
		rm := a.e.remoteByID(oldID)
		if rm == nil {
			t.Fatal("no playback state for the v1.0.0 sender")
		}
		st := rm.buf.Stats()
		t.Logf("v1.0.0 -> current: %+v", st)
		if st.Played < 60 || st.DecodeErrors != 0 || st.Rejected != 0 {
			t.Fatalf("v1.0.0 frames not played cleanly: %+v", st)
		}

		// 2. current sender (a second engine as guest) at every quality -> v1.0.0
		// receiver and current receiver.
		b := newNode(t, "Bob", nil)
		code, err := a.e.CreateInvite(time.Hour, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.e.Join(code); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "pending", func() bool { return len(a.e.Snapshot().Host.Pending) == 1 })
		if err := a.e.Allow(a.e.Snapshot().Host.Pending[0].ID, false); err != nil {
			t.Fatal(err)
		}
		b.waitPhase(PhaseConnected)
		waitFor(t, "b audio", func() bool { return b.fac.c() != nil })
		var bobID uint8
		waitFor(t, "bob in roster", func() bool {
			for _, u := range old.s.Status().Roster {
				if u.Name == "Bob" {
					bobID = u.ID
					return true
				}
			}
			return false
		})
		b.fac.c().setAmp(0.3)
		for _, c := range []struct {
			q    string
			loss int32
			size int
		}{
			{config.QualityLow, 0, 50}, {config.QualityMedium, 0, 70}, {config.QualityHigh, 0, 100},
			{config.QualityLow, 10, 60}, {config.QualityMedium, 10, 80}, {config.QualityHigh, 10, 100},
		} {
			b.cfg.Update(func(s *config.Settings) { s.VoiceQuality = c.q })
			b.e.ApplyConfig()
			b.e.testLoss.Store(c.loss)
			waitFor(t, "packets of the new size", func() bool { return a.steadyAt(c.size, 20) })
			// Measure over a number of frames, not a fixed 400 ms: on a starved
			// machine the 20 ms senders and receivers fall behind in wall time,
			// but the share of loud frames among those decoded does not.
			const frames = 25
			oldLoud0, oldTotal0 := old.heard(bobID)
			avgA := a.fac.r().avgFrames(t, frames)
			waitFor(t, "the v1.0.0 receiver to decode frames", func() bool {
				_, total := old.heard(bobID)
				return total-oldTotal0 >= frames
			})
			oldLoud1, oldTotal1 := old.heard(bobID)
			loud, total := oldLoud1-oldLoud0, oldTotal1-oldTotal0
			if avgA < 0.05 {
				t.Errorf("%s loss %d%%: current receiver hears RMS %.3f", c.q, c.loss, avgA)
			}
			if loud*4 < total*3 { // at least 75% of the frames carry the tone
				t.Errorf("%s loss %d%%: the v1.0.0 receiver decoded only %d loud frames of %d", c.q, c.loss, loud, total)
			}
		}
		old.mu.Lock()
		t.Logf("v1.0.0 receiver: packet sizes seen %v, decode failures %d", old.size, old.bad)
		bad := old.bad
		old.mu.Unlock()
		if bad != 0 {
			t.Fatalf("%d packets failed to decode at the v1.0.0 receiver", bad)
		}
		_ = audio.FrameSamples
	})
}

// avgFrames returns the mean RMS of the next n frames played, however long
// they take (up to a generous limit).
func (r *fakeRen) avgFrames(t *testing.T, n int) float64 {
	t.Helper()
	r.mu.Lock()
	start := len(r.rms)
	r.mu.Unlock()
	var out float64
	waitFor(t, "frames to play", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		if len(r.rms) < start+n {
			return false
		}
		var sum float64
		for _, v := range r.rms[start : start+n] {
			sum += v
		}
		out = sum / float64(n)
		return true
	})
	return out
}
