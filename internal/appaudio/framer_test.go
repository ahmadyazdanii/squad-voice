package appaudio

import (
	"math"
	"testing"
	"time"
)

var epoch = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

type sink struct {
	frames []Frame
	data   [][]float32
}

func (s *sink) emit(f Frame) {
	s.frames = append(s.frames, Frame{Silent: f.Silent, At: f.At})
	s.data = append(s.data, append([]float32(nil), f.Samples...))
}

func ramp(frames int, from float32) []float32 {
	out := make([]float32, frames*Channels)
	for i := 0; i < frames; i++ {
		out[2*i], out[2*i+1] = from+float32(i), -(from + float32(i))
	}
	return out
}

func TestFramerCutsPacketsIntoFrames(t *testing.T) {
	s := &sink{}
	f := &framer{emit: s.emit}
	now := epoch
	// Packets of 480 frames (10 ms) and one odd one of 1500.
	f.write(ramp(480, 0), 480, false, now)
	if len(s.frames) != 0 {
		t.Fatal("emitted from half a frame")
	}
	now = now.Add(10 * time.Millisecond)
	f.write(ramp(480, 480), 480, false, now)
	if len(s.frames) != 1 || len(s.data[0]) != FrameValues {
		t.Fatalf("%d frames", len(s.frames))
	}
	for i := 0; i < FrameSamples; i++ {
		if s.data[0][2*i] != float32(i) || s.data[0][2*i+1] != -float32(i) {
			t.Fatalf("frame content wrong at %d", i)
		}
	}
	now = now.Add(10 * time.Millisecond)
	f.write(ramp(1500, 960), 1500, false, now)
	if len(s.frames) != 2 { // 960 emitted, 540 left
		t.Fatalf("%d frames", len(s.frames))
	}
	if s.data[1][0] != 960 {
		t.Fatalf("second frame starts at %v", s.data[1][0])
	}
	if s.frames[0].Silent || s.frames[1].Silent {
		t.Fatal("sound frames flagged silent")
	}
	// Frames are 20 ms apart on the clock.
	if d := s.frames[1].At.Sub(s.frames[0].At); d != FrameDuration {
		t.Fatalf("spacing %v", d)
	}
}

func TestFramerSilentFlag(t *testing.T) {
	s := &sink{}
	f := &framer{emit: s.emit}
	now := epoch
	f.write(nil, 960, true, now)
	f.write(ramp(960, 1), 960, true, now.Add(20*time.Millisecond)) // data flagged silent is silence
	f.write(ramp(480, 1), 480, false, now.Add(40*time.Millisecond))
	f.write(nil, 480, true, now.Add(50*time.Millisecond)) // half sound: the frame has sound
	if len(s.frames) != 3 {
		t.Fatalf("%d frames", len(s.frames))
	}
	if !s.frames[0].Silent || !s.frames[1].Silent || s.frames[2].Silent {
		t.Fatalf("silent flags %v %v %v", s.frames[0].Silent, s.frames[1].Silent, s.frames[2].Silent)
	}
	for _, v := range s.data[1] {
		if v != 0 {
			t.Fatal("silent packet data was copied")
		}
	}
}

// With no packets at all (nothing plays) the frames keep coming at 20 ms.
func TestFramerIdleKeepsCadence(t *testing.T) {
	s := &sink{}
	f := &framer{emit: s.emit}
	now := epoch
	f.idle(now) // anchors
	for i := 0; i < 500; i++ {
		now = now.Add(10 * time.Millisecond)
		f.idle(now)
	}
	// 5 s elapsed: about 250 frames, a couple fewer for the grace.
	if n := len(s.frames); n < 245 || n > 250 {
		t.Fatalf("%d frames in 5 s of quiet, want ~249", n)
	}
	for i, fr := range s.frames {
		if !fr.Silent {
			t.Fatalf("frame %d not silent", i)
		}
		if i > 0 && fr.At.Sub(s.frames[i-1].At) != FrameDuration {
			t.Fatalf("frame %d spacing %v", i, fr.At.Sub(s.frames[i-1].At))
		}
	}
}

// Sound after a quiet spell: no frame is lost or doubled, and the clock follows.
func TestFramerQuietThenSound(t *testing.T) {
	s := &sink{}
	f := &framer{emit: s.emit}
	now := epoch
	f.idle(now)
	for i := 0; i < 100; i++ { // 1 s quiet
		now = now.Add(10 * time.Millisecond)
		f.idle(now)
	}
	quiet := len(s.frames)
	for i := 0; i < 100; i++ { // 1 s of sound in 10 ms packets
		now = now.Add(10 * time.Millisecond)
		f.write(ramp(480, 1), 480, false, now)
		f.idle(now)
	}
	sound := 0
	for _, fr := range s.frames[quiet:] {
		if !fr.Silent {
			sound++
		}
	}
	if sound < 45 || sound > 50 {
		t.Fatalf("%d sound frames, want ~49", sound)
	}
	total := len(s.frames)
	if total < 95 || total > 101 {
		t.Fatalf("%d frames in 2 s, want ~99", total)
	}
	// Monotonic clock, 20 ms apart (or a resync).
	for i := 1; i < len(s.frames); i++ {
		if d := s.frames[i].At.Sub(s.frames[i-1].At); d != FrameDuration {
			t.Fatalf("frame %d spacing %v", i, d)
		}
	}
}

func TestFramerPadsAStuckPartialFrame(t *testing.T) {
	s := &sink{}
	f := &framer{emit: s.emit}
	now := epoch
	f.write(ramp(300, 1), 300, false, now)
	for i := 0; i < 10; i++ {
		now = now.Add(10 * time.Millisecond)
		f.idle(now)
	}
	if len(s.frames) == 0 || s.frames[0].Silent {
		t.Fatalf("stuck partial frame: %d frames", len(s.frames))
	}
	// 300 sound frames then zeros.
	if s.data[0][2*299] == 0 || s.data[0][2*300] != 0 {
		t.Fatal("padding wrong")
	}
}

func TestFramerResyncsAfterAStall(t *testing.T) {
	s := &sink{}
	f := &framer{emit: s.emit}
	now := epoch
	f.write(ramp(960, 1), 960, false, now)
	now = now.Add(3 * time.Second) // the capture thread was blocked
	f.write(ramp(960, 1), 960, false, now)
	if len(s.frames) != 2 {
		t.Fatal(len(s.frames))
	}
	if d := now.Sub(s.frames[1].At); d < 0 || d > 2*FrameDuration {
		t.Fatalf("frame time %v behind arrival, clock was not resynced", d)
	}
}

func TestMeterStats(t *testing.T) {
	var m meter
	buf := make([]float32, FrameValues)
	buf[10] = -0.5
	m.frame(Frame{Samples: buf})
	m.frame(Frame{Samples: buf, Silent: true})
	buf[11] = float32(math.NaN())
	m.frame(Frame{Samples: buf})
	m.packet()
	st := m.stats()
	if st.Frames != 3 || st.SilentFrames != 1 || st.Packets != 1 || st.Peak != 0.5 {
		t.Fatalf("%+v", st)
	}
}

func TestProducing(t *testing.T) {
	in := []Session{{PID: 1, Active: true}, {PID: 2}, {PID: 3, Active: true, System: true}, {PID: 0, Active: true}}
	out := Producing(in)
	if len(out) != 1 || out[0].PID != 1 {
		t.Fatalf("%+v", out)
	}
}

// Packets of plain zeros without the silent flag (what the system sends while
// the target plays nothing) make silent frames too.
func TestFramerDigitalZerosAreSilent(t *testing.T) {
	s := &sink{}
	f := &framer{emit: s.emit}
	now := epoch
	f.write(make([]float32, FrameValues), FrameSamples, false, now)
	quiet := ramp(960, 1)
	for i := range quiet {
		quiet[i] *= 1e-9 // far below half a 16-bit step
	}
	f.write(quiet, FrameSamples, false, now.Add(20*time.Millisecond))
	f.write(ramp(960, 1), FrameSamples, false, now.Add(40*time.Millisecond))
	if len(s.frames) != 3 || !s.frames[0].Silent || !s.frames[1].Silent || s.frames[2].Silent {
		t.Fatalf("%+v", s.frames)
	}
}
