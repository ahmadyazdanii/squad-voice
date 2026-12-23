package engine

import (
	"math"
	"math/cmplx"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/codec"
	"squadvoice/internal/config"
	"squadvoice/internal/proto"
	"squadvoice/internal/share"
)

// synthSound is the injected sound capture of a share: a stereo tone, 523 Hz on
// the left and 1046 Hz on the right, in 20 ms frames on a ticker.
type synthSound struct {
	mu      sync.Mutex
	reqs    []share.AudioRequest
	live    atomic.Int32
	quiet   atomic.Bool // digital silence instead of the tone
	left    float64
	right   float64
	stopped atomic.Int32
}

func newSynthSound() *synthSound { return &synthSound{left: 0.3, right: 0.2} }

func (s *synthSound) start(req share.AudioRequest, onFrame func(share.AudioFrame), onEnd func(error)) (share.AudioCapture, error) {
	s.mu.Lock()
	s.reqs = append(s.reqs, req)
	s.mu.Unlock()
	s.live.Add(1)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tk := time.NewTicker(20 * time.Millisecond)
		defer tk.Stop()
		buf := make([]float32, codec.MusicFrameValues)
		phase := 0
		for {
			select {
			case <-stop:
				return
			case <-tk.C:
			}
			clear(buf)
			silent := s.quiet.Load()
			for i := 0; i < codec.FrameSamples; i++ {
				if !silent {
					buf[2*i] = float32(s.left * math.Sin(2*math.Pi*523*float64(phase)/48000))
					buf[2*i+1] = float32(s.right * math.Sin(2*math.Pi*1046*float64(phase)/48000))
				}
				phase++
			}
			onFrame(share.AudioFrame{Samples: buf, At: time.Now()})
		}
	}()
	return stopFn(func() { close(stop); <-done; s.live.Add(-1); s.stopped.Add(1) }), nil
}

type stopFn func()

func (f stopFn) Stop() { f() }

func (s *synthSound) requests() []share.AudioRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]share.AudioRequest(nil), s.reqs...)
}

// tone returns the amplitude of the sinusoid of hz in x (a Goertzel/DFT bin).
func tone(x []float32, hz float64) float64 {
	if len(x) == 0 {
		return 0
	}
	var acc complex128
	for n, v := range x {
		acc += complex(float64(v), 0) * cmplx.Exp(complex(0, -2*math.Pi*hz*float64(n)/48000))
	}
	return 2 * cmplx.Abs(acc) / float64(len(x))
}

func near(t *testing.T, what string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s = %.3f, want %.3f +- %.3f", what, got, want, tol)
	}
}

func shareAudioNodes(t *testing.T) (alice, bob *node, snd *synthSound, bobID uint8) {
	t.Helper()
	requireVideo(t)
	snd = newSynthSound()
	alice = newShareNode(t, "Alice", nil)
	bob = newShareNode(t, "Bob", func(s *config.Settings) { s.ShareAudio = true },
		func(o *Options) { o.ShareAudio = snd.start })
	room(t, alice, bob)
	waitCaps(t, bob)
	waitFor(t, "audio devices", func() bool { return alice.fac.r() != nil && bob.fac.c() != nil })
	bobID = alice.uid("Bob")
	return
}

func TestShareAudioEndToEnd(t *testing.T) {
	bubble(t, func(t *testing.T) {
		alice, bob, snd, bobID := shareAudioNodes(t)

		if err := bob.e.StartShare("s1", "auto", true); err != nil {
			t.Fatal(err)
		}
		// A screen share carries the sound of the whole computer without us.
		if reqs := snd.requests(); len(reqs) != 1 || !reqs[0].Exclude || reqs[0].PID != uint32(os.Getpid()) {
			t.Fatalf("capture requests %+v, want one that excludes our own process", reqs)
		}
		waitFor(t, "Bob's share has sound", func() bool {
			m := bob.e.Snapshot().MyShare
			return m.Active && m.Audio && m.AudioKbps == share.AudioKbps && m.AudioNote == ""
		})
		waitFor(t, "roster flag", func() bool { u, _ := alice.userByName("Bob"); return u.Sharing && u.ShareAudio })

		// Nothing reaches an engine that does not watch.
		time.Sleep(300 * time.Millisecond)
		if v := alice.e.ShareAudio(bobID); v.Playing || v.Percent != 100 {
			t.Fatalf("before watching: %+v", v)
		}
		l, r := alice.fac.r().record(300 * time.Millisecond)
		if tone(l, 523) > 0.02 || tone(r, 1046) > 0.02 {
			t.Fatal("share sound without watching")
		}

		if err := alice.e.Watch(bobID, true); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "sound arrives", func() bool { v := alice.e.ShareAudio(bobID); return v.Present && v.Playing })
		time.Sleep(600 * time.Millisecond) // the jitter buffer settles

		// The samples reach the render mix, in stereo: 523 Hz on the left only,
		// 1046 Hz on the right only.
		l, r = alice.fac.r().record(600 * time.Millisecond)
		t.Logf("render mix: L 523 Hz %.3f (sent 0.30), R 1046 Hz %.3f (sent 0.20); L 1046 Hz %.3f, R 523 Hz %.3f",
			tone(l, 523), tone(r, 1046), tone(l, 1046), tone(r, 523))
		near(t, "left 523 Hz", tone(l, 523), 0.30, 0.05)
		near(t, "right 1046 Hz", tone(r, 1046), 0.20, 0.04)
		if tone(l, 1046) > 0.02 || tone(r, 523) > 0.02 {
			t.Errorf("channels leak: L1046 %.3f R523 %.3f", tone(l, 1046), tone(r, 523))
		}
		if len(l) < 20*codec.FrameSamples {
			t.Fatalf("recorded only %d samples", len(l))
		}

		// Lip-sync: sound and picture stay within the limit.
		if v := alice.e.ShareAudio(bobID); v.OffsetMs > share.MaxAudioSkewMs+50 || v.OffsetMs < -share.MaxAudioSkewMs-50 {
			t.Fatalf("sound is %d ms off the picture", v.OffsetMs)
		}

		// Voice keeps flowing next to the sound, and is mixed with it.
		bob.fac.c().setAmp(0.2)
		waitFor(t, "Alice hears Bob's voice", func() bool { return alice.fac.r().avg(200*time.Millisecond) > 0.1 })
		l, r = alice.fac.r().record(600 * time.Millisecond)
		t.Logf("with voice: L 440 Hz %.3f R 440 Hz %.3f L 523 Hz %.3f", tone(l, 440), tone(r, 440), tone(l, 523))
		near(t, "voice left", tone(l, 440), 0.20, 0.05)
		near(t, "voice right", tone(r, 440), 0.20, 0.05)
		near(t, "sound left with voice", tone(l, 523), 0.30, 0.06)
		near(t, "sound right with voice", tone(r, 1046), 0.20, 0.05)

		// Volume: 50% halves the sound and leaves the voice.
		alice.e.SetShareVolume(bobID, 50)
		if v := alice.e.ShareAudio(bobID); v.Percent != 50 || v.Muted {
			t.Fatalf("view %+v", v)
		}
		time.Sleep(100 * time.Millisecond)
		l, r = alice.fac.r().record(500 * time.Millisecond)
		near(t, "sound left at 50%", tone(l, 523), 0.15, 0.04)
		near(t, "sound right at 50%", tone(r, 1046), 0.10, 0.03)
		near(t, "voice at 50% sound", tone(l, 440), 0.20, 0.05)
		alice.e.SetShareVolume(bobID, 200)
		time.Sleep(100 * time.Millisecond)
		l, _ = alice.fac.r().record(500 * time.Millisecond)
		near(t, "sound left at 200%", tone(l, 523), 0.60, 0.1)

		// It is remembered per sharer, apart from the voice volume of Bob.
		key := config.UserKey(alice.e.hostKeyForTest(), "Bob")
		if p := alice.cfg.Get().ShareAudioPref(key); p.Percent != 200 || p.Muted {
			t.Fatalf("stored pref %+v", p)
		}
		if p := alice.cfg.Get().User(key); p.Percent != 100 {
			t.Fatalf("voice volume was changed too: %+v", p)
		}

		// Mute silences the sound only.
		alice.e.SetShareVolume(bobID, 100)
		alice.e.SetShareMuted(bobID, true)
		if v := alice.e.ShareAudio(bobID); !v.Muted {
			t.Fatalf("view %+v", v)
		}
		time.Sleep(100 * time.Millisecond)
		l, r = alice.fac.r().record(500 * time.Millisecond)
		if tone(l, 523) > 0.02 || tone(r, 1046) > 0.02 {
			t.Fatalf("muted sound is audible: %.3f %.3f", tone(l, 523), tone(r, 1046))
		}
		near(t, "voice while the sound is muted", tone(l, 440), 0.20, 0.05)
		if !alice.cfg.Get().ShareAudioPref(key).Muted {
			t.Fatal("mute not stored")
		}
		alice.e.SetShareMuted(bobID, false)
		time.Sleep(100 * time.Millisecond)
		l, _ = alice.fac.r().record(500 * time.Millisecond)
		near(t, "sound after unmute", tone(l, 523), 0.30, 0.05)

		// Deafen silences everything, then it all returns.
		alice.e.SetDeafened(true)
		// Frames already queued in the playback path still drain after the
		// switch; wait until the output is silent, then it must stay silent.
		waitFor(t, "deafened output to drain", func() bool { return alice.fac.r().avg(100*time.Millisecond) == 0 })
		if v := alice.fac.r().avg(300 * time.Millisecond); v != 0 {
			t.Fatalf("deafened output must be silence, got %v", v)
		}
		l, r = alice.fac.r().record(300 * time.Millisecond)
		for i := range l {
			if l[i] != 0 || r[i] != 0 {
				t.Fatal("deafened user hears share sound")
			}
		}
		alice.e.SetMuted(false)
		time.Sleep(300 * time.Millisecond)
		l, _ = alice.fac.r().record(500 * time.Millisecond)
		near(t, "sound after deafen", tone(l, 523), 0.30, 0.05)

		// DTX: after a second of silence the sender stops, the receiver goes quiet,
		// and the sound returns at once with the next sound.
		sentBefore := bob.e.sh.cur.Load()
		_ = sentBefore
		snd.quiet.Store(true)
		waitFor(t, "receiver sees the pause", func() bool { return !alice.e.ShareAudio(bobID).Playing })
		up0, _ := bob.e.sess.VideoBytes()
		time.Sleep(500 * time.Millisecond)
		up1, _ := bob.e.sess.VideoBytes()
		t.Logf("share bytes sent during 0.5 s of DTX: %d (video included)", up1-up0)
		if v := alice.fac.r().avg(200 * time.Millisecond); v > 0.001 {
			// voice is still on at 0.2 amplitude: only check the sound's bins
			l, r = alice.fac.r().record(300 * time.Millisecond)
			if tone(l, 523) > 0.02 || tone(r, 1046) > 0.02 {
				t.Fatalf("sound during the pause")
			}
		}
		snd.quiet.Store(false)
		waitFor(t, "sound resumes", func() bool { return alice.e.ShareAudio(bobID).Playing })
		time.Sleep(400 * time.Millisecond)
		l, r = alice.fac.r().record(500 * time.Millisecond)
		near(t, "sound after the pause", tone(l, 523), 0.30, 0.05)
		near(t, "sound right after the pause", tone(r, 1046), 0.20, 0.04)

		// Stopping the share ends the sound and the capture.
		bob.e.StopShare()
		waitFor(t, "capture stopped", func() bool { return snd.live.Load() == 0 })
		waitFor(t, "flag gone", func() bool { u, _ := alice.userByName("Bob"); return !u.Sharing && !u.ShareAudio })
		bob.fac.c().setAmp(0)
	})
}

// The setting is off by default and then nothing is captured or announced.
func TestShareWithoutSoundCapturesNothing(t *testing.T) {
	bubble(t, func(t *testing.T) {
		requireVideo(t)
		snd := newSynthSound()
		alice := newShareNode(t, "Alice", nil)
		bob := newShareNode(t, "Bob", nil, func(o *Options) { o.ShareAudio = snd.start })
		room(t, alice, bob)
		waitCaps(t, bob)
		if bob.cfg.Get().ShareAudio {
			t.Fatal("shareAudio must default to off")
		}
		if err := bob.e.StartShare("s1", "auto", true); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "Bob sharing", func() bool { u, _ := alice.userByName("Bob"); return u.Sharing })
		time.Sleep(500 * time.Millisecond)
		if len(snd.requests()) != 0 || snd.live.Load() != 0 {
			t.Fatalf("a capture was opened with the setting off: %+v", snd.requests())
		}
		if u, _ := alice.userByName("Bob"); u.ShareAudio {
			t.Fatal("roster says the share has sound")
		}
		if m := bob.e.Snapshot().MyShare; m.Audio || m.AudioNote != "" {
			t.Fatalf("MyShare %+v", m)
		}
		if !bob.e.Snapshot().ShareCaps.AudioSupported {
			t.Fatal("sound sharing reported unsupported with an injected capture")
		}
	})
}

// A window share captures the sound of that program only.
func TestWindowShareCapturesItsProcess(t *testing.T) {
	bubble(t, func(t *testing.T) {
		requireVideo(t)
		snd := newSynthSound()
		backend := &share.SyntheticBackend{Infos: []share.SourceInfo{{ID: "w1", Kind: share.KindWindow, Name: "Player", Exe: "player.exe", PID: 4242, W: testW, H: testH}}}
		alice := newShareNode(t, "Alice", nil)
		bob := newNodeAt(t, "Bob", t.TempDir(), false, func(s *config.Settings) { s.ShareAudio = true }, false,
			withBackend(backend), func(o *Options) { o.ShareAudio = snd.start })
		room(t, alice, bob)
		waitCaps(t, bob)
		if err := bob.e.StartShare("w1", "auto", true); err != nil {
			t.Fatal(err)
		}
		reqs := snd.requests()
		if len(reqs) != 1 || reqs[0].Exclude || reqs[0].PID != 4242 {
			t.Fatalf("capture requests %+v, want the player process, not excluded", reqs)
		}
	})
}

// A capture that fails leaves the share running and says why.
func TestShareSoundFailureKeepsTheVideo(t *testing.T) {
	bubble(t, func(t *testing.T) {
		requireVideo(t)
		alice := newShareNode(t, "Alice", nil)
		bob := newShareNode(t, "Bob", func(s *config.Settings) { s.ShareAudio = true }, func(o *Options) {
			o.ShareAudio = func(share.AudioRequest, func(share.AudioFrame), func(error)) (share.AudioCapture, error) {
				return nil, os.ErrPermission
			}
		})
		room(t, alice, bob)
		waitCaps(t, bob)
		if err := bob.e.StartShare("s1", "auto", true); err != nil {
			t.Fatalf("a sound failure must not fail the share: %v", err)
		}
		m := bob.e.Snapshot().MyShare
		if !m.Active || m.Audio || m.AudioNote == "" {
			t.Fatalf("MyShare %+v", m)
		}
		t.Log(m.AudioNote)
		waitFor(t, "Bob sharing without the flag", func() bool { u, _ := alice.userByName("Bob"); return u.Sharing && !u.ShareAudio })
	})
}

// The mono render path (a stream that cannot play two channels) gets the
// downmix (L+R)/2, the stereo path keeps both channels, and a deaf user gets
// neither.
func TestShareSoundMonoDownmixAndStereoMix(t *testing.T) {
	n := newNode(t, "Solo", nil)
	e := n.e
	a, err := newShareAudio(config.UserPref{Percent: 100})
	if err != nil {
		t.Fatal(err)
	}
	e.sh.aud[7].Store(a)

	enc, _ := codec.NewMusicEncoder()
	pcm := make([]float32, codec.MusicFrameValues)
	pkt := make([]byte, codec.MaxPacketBytes)
	phase := 0
	seq := uint16(0)
	feed := func(frames int) {
		for k := 0; k < frames; k++ {
			for i := 0; i < codec.FrameSamples; i++ {
				pcm[2*i] = float32(0.4 * math.Sin(2*math.Pi*523*float64(phase)/48000))
				pcm[2*i+1] = float32(0.2 * math.Sin(2*math.Pi*1046*float64(phase)/48000))
				phase++
			}
			nn, _ := enc.Encode(pcm, pkt)
			a.rcv.Push(proto.ShareAudioHeader{Stream: 1, Seq: seq}, pkt[:nn])
			seq++
		}
	}
	// Five frames ahead, then one in and one out like a live stream.
	feed(5)
	l, r := make([]float32, frameSamples), make([]float32, frameSamples)
	var sl, sr, ml []float32
	for i := 0; i < 20; i++ {
		feed(1)
		e.onRenderStereo(l, r)
		if i >= 6 {
			sl, sr = append(sl, l...), append(sr, r...)
		}
	}
	if tone(sl, 523) < 0.3 || tone(sr, 1046) < 0.15 || tone(sl, 1046) > 0.02 || tone(sr, 523) > 0.02 {
		t.Fatalf("stereo: L523 %.3f R1046 %.3f L1046 %.3f R523 %.3f", tone(sl, 523), tone(sr, 1046), tone(sl, 1046), tone(sr, 523))
	}

	a2, _ := newShareAudio(config.UserPref{Percent: 100})
	e.sh.aud[7].Store(a2)
	a = a2
	phase, seq = 0, 0
	enc.Reset()
	feed(5)
	out := make([]float32, frameSamples)
	for i := 0; i < 20; i++ {
		feed(1)
		e.onRender(out)
		if i >= 6 {
			ml = append(ml, out...)
		}
	}
	// (L+R)/2: half of each tone.
	near(t, "mono 523 Hz", tone(ml, 523), 0.20, 0.05)
	near(t, "mono 1046 Hz", tone(ml, 1046), 0.10, 0.04)

	// Deaf: silence, but the receiver is still popped (it keeps its pace).
	e.deaf.Store(true)
	feed(2)
	before := a2.rcv.Stats().Jitter.Played
	e.onRender(out)
	e.onRenderStereo(l, r)
	for i := range out {
		if out[i] != 0 || l[i] != 0 || r[i] != 0 {
			t.Fatal("deaf output is not silent")
		}
	}
	if a2.rcv.Stats().Jitter.Played == before {
		t.Fatal("a deaf engine stopped consuming the share sound")
	}
}

func BenchmarkRenderStereoWithShareSound(b *testing.B) {
	n := newNode(&testing.T{}, "Solo", nil)
	e := n.e
	a, _ := newShareAudio(config.UserPref{Percent: 100})
	e.sh.aud[7].Store(a)
	enc, _ := codec.NewMusicEncoder()
	pcm := make([]float32, codec.MusicFrameValues)
	pkt := make([]byte, codec.MaxPacketBytes)
	for i := range pcm {
		pcm[i] = float32(0.3 * math.Sin(float64(i)*0.05))
	}
	nn, _ := enc.Encode(pcm, pkt)
	l, r := make([]float32, frameSamples), make([]float32, frameSamples)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		a.rcv.Push(proto.ShareAudioHeader{Stream: 1, Seq: uint16(i)}, pkt[:nn])
		e.onRenderStereo(l, r)
	}
}
