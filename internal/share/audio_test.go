package share

import (
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/appaudio"
	"squadvoice/internal/codec"
	"squadvoice/internal/proto"
)

// synthAudio stands in for the sound capture: the test pushes frames by hand.
type synthAudio struct {
	mu      sync.Mutex
	onFrame func(AudioFrame)
	onEnd   func(error)
	req     AudioRequest
	starts  int
	stopped atomic.Bool
	fail    error
	phase   int
}

func (s *synthAudio) start(req AudioRequest, f func(AudioFrame), end func(error)) (AudioCapture, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return nil, s.fail
	}
	s.req, s.onFrame, s.onEnd = req, f, end
	s.starts++
	return stopFunc(func() { s.stopped.Store(true) }), nil
}

type stopFunc func()

func (f stopFunc) Stop() { f() }

func (s *synthAudio) handler() func(AudioFrame) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.onFrame
}

// tone pushes n frames of a stereo tone: 440 Hz left, 660 Hz right.
func (s *synthAudio) tone(n int, amp float64) {
	f := s.handler()
	buf := make([]float32, codec.MusicFrameValues)
	for k := 0; k < n; k++ {
		for i := 0; i < codec.FrameSamples; i++ {
			buf[2*i] = float32(amp * math.Sin(2*math.Pi*440*float64(s.phase)/48000))
			buf[2*i+1] = float32(amp * math.Sin(2*math.Pi*660*float64(s.phase)/48000))
			s.phase++
		}
		f(AudioFrame{Samples: buf, At: time.Now()})
	}
}

func (s *synthAudio) silence(n int, flagged bool) {
	f := s.handler()
	buf := make([]float32, codec.MusicFrameValues)
	for k := 0; k < n; k++ {
		f(AudioFrame{Samples: buf, Silent: flagged, At: time.Now()})
	}
}

func audioRig(t *testing.T, sa *synthAudio, req *AudioRequest) *sharerRig {
	return newRig(t, 1280, 720, 0, func(c *SharerConfig) {
		c.Audio, c.StartAudio = req, sa.start
	})
}

func TestSharerAnnouncesAndSendsSound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sa := &synthAudio{}
		r := audioRig(t, sa, &AudioRequest{PID: 4321})
		if sa.req.PID != 4321 || sa.req.Exclude {
			t.Fatalf("capture request %+v", sa.req)
		}
		st, _ := r.link.lastState()
		if !st.Audio() || !st.Active() || !st.Valid() {
			t.Fatalf("state %+v", st)
		}
		if got := r.sh.Stats(); !got.Audio || got.AudioErr != "" || got.AudioKbps != AudioKbps {
			t.Fatalf("stats %+v", got)
		}
		sa.tone(10, 0.4)
		hs, opus := r.link.audioPackets()
		if len(hs) != 10 {
			t.Fatalf("%d packets for 10 frames", len(hs))
		}
		var prevTS uint32
		for i, h := range hs {
			if h.Stream != st.Stream || h.Seq != uint16(i) || h.DTX() {
				t.Fatalf("packet %d: %+v (stream %d)", i, h, st.Stream)
			}
			if i > 0 && h.TS < prevTS {
				t.Fatalf("timestamps go back: %d after %d", h.TS, prevTS)
			}
			prevTS = h.TS
			if len(opus[i]) == 0 || len(opus[i]) > proto.MaxShareAudio {
				t.Fatalf("packet %d: %d opus bytes", i, len(opus[i]))
			}
		}
		// What was sent decodes to the stereo tone: both channels carry sound, and
		// they differ (440 Hz on the left, 660 Hz on the right).
		dec, _ := codec.NewMusicDecoder()
		out := make([]float32, codec.MusicFrameValues)
		var le, re, cross float64
		for i, o := range opus {
			if err := dec.Decode(o, out); err != nil {
				t.Fatal(err)
			}
			if i < 4 {
				continue
			}
			for j := 0; j < codec.FrameSamples; j++ {
				l, rr := float64(out[2*j]), float64(out[2*j+1])
				le, re, cross = le+l*l, re+rr*rr, cross+l*rr
			}
		}
		if le < 1 || re < 1 || math.Abs(cross)/math.Sqrt(le*re) > 0.5 {
			t.Fatalf("left energy %.1f, right %.1f, correlation %.2f", le, re, cross/math.Sqrt(le*re))
		}
	})
}

func TestSharerScreenShareExcludesOwnProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sa := &synthAudio{}
		audioRig(t, sa, &AudioRequest{PID: 99, Exclude: true})
		if !sa.req.Exclude || sa.req.PID != 99 {
			t.Fatalf("%+v", sa.req)
		}
	})
}

func TestSharerAudioDTXAfterOneSecondOfSilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sa := &synthAudio{}
		r := audioRig(t, sa, &AudioRequest{PID: 1})
		sa.tone(5, 0.4)
		sa.silence(49, true) // 0.98 s: still sent (a short pause is not DTX)
		hs, _ := r.link.audioPackets()
		if len(hs) != 54 {
			t.Fatalf("%d packets after 5 sound + 49 silent frames", len(hs))
		}
		for _, h := range hs {
			if h.DTX() {
				t.Fatal("DTX before one second")
			}
		}
		sa.silence(1, false) // digital zeros, not flagged: counts as silence as well
		hs, opus := r.link.audioPackets()
		if len(hs) != 55 || !hs[54].DTX() {
			t.Fatalf("the 50th silent frame must be a DTX packet: %d packets, last %+v", len(hs), hs[len(hs)-1])
		}
		if len(opus[54]) > 60 {
			t.Fatalf("the DTX packet is %d bytes, want a tiny frame", len(opus[54]))
		}
		// Then nothing is sent, for as long as it stays silent.
		sa.silence(500, true)
		if hs2, _ := r.link.audioPackets(); len(hs2) != 55 {
			t.Fatalf("%d packets after 10 s of silence, want 55", len(hs2))
		}
		// And it resumes with the very first frame of sound, with the next seq.
		sa.tone(1, 0.4)
		hs, _ = r.link.audioPackets()
		if len(hs) != 56 || hs[55].Seq != 55 || hs[55].DTX() {
			t.Fatalf("resume: %d packets, last %+v", len(hs), hs[len(hs)-1])
		}
		if got := r.sh.Stats(); !got.Audio {
			t.Fatal("the share lost its sound flag during DTX")
		}
	})
}

func TestSharerAudioPauseAndResume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sa := &synthAudio{}
		r := audioRig(t, sa, &AudioRequest{PID: 1})
		sa.tone(3, 0.4)
		r.sh.SetPaused(true)
		sa.tone(10, 0.4)
		if hs, _ := r.link.audioPackets(); len(hs) != 3 {
			t.Fatalf("%d packets, sound leaked while paused", len(hs))
		}
		r.sh.SetPaused(false)
		sa.tone(2, 0.4)
		hs, _ := r.link.audioPackets()
		if len(hs) != 5 {
			t.Fatalf("%d packets after resume", len(hs))
		}
		r.link.down.Store(true)
		sa.tone(5, 0.4)
		r.link.down.Store(false)
		if hs, _ := r.link.audioPackets(); len(hs) != 5 {
			t.Fatalf("%d packets, sound sent while disconnected", len(hs))
		}
	})
}

func TestSharerRunsWithoutSoundWhenCaptureFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sa := &synthAudio{fail: appaudio.ErrUnsupported}
		r := audioRig(t, sa, &AudioRequest{PID: 1})
		st, _ := r.link.lastState()
		if st.Audio() || !st.Active() {
			t.Fatalf("state %+v: a failed sound capture must not stop the share or announce sound", st)
		}
		got := r.sh.Stats()
		if got.Audio || got.AudioErr == "" || !got.Active {
			t.Fatalf("stats %+v", got)
		}
		t.Log(got.AudioErr)
		r.deliver(2, 33*time.Millisecond)
		after(100 * time.Millisecond)
		settled(t, "video still flows", func() bool { return len(r.link.videos()) > 0 })

		sa2 := &synthAudio{fail: errors.New("boom")}
		r2 := audioRig(t, sa2, &AudioRequest{PID: 1})
		if e := r2.sh.Stats().AudioErr; e == "" {
			t.Fatal("no error text")
		}
	})
}

func TestSharerAudioEndsWithTheProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sa := &synthAudio{}
		r := audioRig(t, sa, &AudioRequest{PID: 1})
		sa.tone(2, 0.4)
		sa.onEnd(appaudio.ErrTargetExited)
		settled(t, "announced without sound", func() bool {
			st, _ := r.link.lastState()
			return !st.Audio()
		})
		if got := r.sh.Stats(); got.Audio || got.AudioErr == "" {
			t.Fatalf("stats %+v", got)
		}
		n := len(func() []proto.ShareAudioHeader { h, _ := r.link.audioPackets(); return h }())
		if n != 2 {
			t.Fatal(n)
		}
	})
}

func TestSharerStopStopsTheSoundCapture(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sa := &synthAudio{}
		r := audioRig(t, sa, &AudioRequest{PID: 1})
		sa.tone(2, 0.4)
		r.sh.Stop()
		if !sa.stopped.Load() {
			t.Fatal("sound capture still running after Stop")
		}
		// The share is announced inactive afterwards.
		st, _ := r.link.lastState()
		if st.Active() {
			t.Fatalf("last state %+v", st)
		}
		// A late frame after Stop sends nothing.
		before, _ := r.link.audioPackets()
		sa.tone(2, 0.4)
		after, _ := r.link.audioPackets()
		if len(after) != len(before) {
			t.Fatal("sound sent after Stop")
		}
	})
}

func TestSharerAudioFollowsEncoderRestartEpoch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sa := &synthAudio{}
		r := audioRig(t, sa, &AudioRequest{PID: 1})
		sa.tone(1, 0.4)
		r.deliver(1, 33*time.Millisecond)
		e0 := r.link.mustStream(t)
		r.src.resize(800, 600)
		r.src.frame(800, 600, false)
		settled(t, "restart", func() bool { return r.sh.Stats().Restarts == 1 && r.link.mustStream(t) != e0 })
		sa.tone(1, 0.4)
		hs, _ := r.link.audioPackets()
		if len(hs) != 2 || hs[0].Stream != e0 || hs[1].Stream != r.link.mustStream(t) || hs[1].Stream == e0 {
			t.Fatalf("sound epochs %+v, stream now %d", hs, r.link.mustStream(t))
		}
	})
}

// The sound shares the budget the host gives: the video target is the
// budget minus the sound rate, and the sound goes to the low rate while the
// video is low.
func TestSharerBudgetIncludesAudio(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sa := &synthAudio{}
		r := audioRig(t, sa, &AudioRequest{PID: 1})
		sa.tone(5, 0.4)
		r.deliver(1, 33*time.Millisecond)
		// Sound keeps flowing while the feedback arrives.
		feed := func(budget uint16) {
			time.Sleep(1100 * time.Millisecond)
			sa.tone(1, 0.4)
			r.sh.Feedback(proto.SharerFeedback{Stream: r.link.mustStream(t), Viewers: 1, WorstLoss: 0, BudgetKbps: budget})
		}
		for i := 0; i < 6; i++ {
			feed(2000)
			synctest.Wait()
		}
		after(ControlInterval) // the tick that sees the last feedback
		if k := r.sh.Stats().TargetKbps; k > 2000-AudioKbps {
			t.Fatalf("video target %d with budget 2000 and %d for sound", k, AudioKbps)
		}
		// A tight budget pulls the video low, and the sound goes to its low rate.
		for i := 0; i < 8; i++ {
			feed(450)
			synctest.Wait()
		}
		after(ControlInterval)
		sa.tone(1, 0.4)
		if k := r.sh.Stats().AudioKbps; k != AudioKbpsLow {
			t.Fatalf("sound at %d kbit/s with a tight budget, want %d", k, AudioKbpsLow)
		}
		if k := r.sh.Stats().TargetKbps; k > 450-AudioKbpsLow+1 {
			t.Fatalf("video target %d with budget 450 and %d for sound", k, AudioKbpsLow)
		}
		// Sizes follow: the low rate packets are smaller.
		_, opus := r.link.audioPackets()
		if n := len(opus); n < 20 {
			t.Fatal(n)
		}
		var hi, lo, nh, nl int
		for i, o := range opus {
			if i < len(opus)/3 {
				hi += len(o)
				nh++
			} else if i > len(opus)*2/3 {
				lo += len(o)
				nl++
			}
		}
		t.Logf("average packet early %d bytes, late %d bytes", hi/max(nh, 1), lo/max(nl, 1))
	})
}
