package audio

import (
	"testing"
	"time"
)

// recorder collects what refSource emits.
type recorder struct{ x []float32 }

func (r *recorder) emit(s []float32) { r.x = append(r.x, s...) }

func ones(n int) []float32 {
	x := make([]float32, n)
	for i := range x {
		x[i] = 1
	}
	return x
}

// qpcAt is the device time (100 ns units) of ms milliseconds after the start.
func qpcAt(ms float64) int64 { return 1_000_000_000 + int64(ms*10_000) }

func TestRefSourceSilenceThenSoundKeepsPosition(t *testing.T) {
	for _, silenceMs := range []int{40, 100, 333, 1000, 5000} {
		for _, lateMs := range []int{0, 3, 9} { // how late the thread notices the packet
			rec := &recorder{}
			s := &refSource{emit: rec.emit}
			t0 := time.Unix(100, 0)
			s.start(t0, qpcAt(0))
			// Sound for 100 ms (10 ms packets), then silence, then sound again.
			ms := 0
			for ; ms < 100; ms += 10 {
				s.packet(t0.Add(time.Duration(ms+10)*time.Millisecond), qpcAt(float64(ms)), ones(480), false)
			}
			for w := 100; w < 100+silenceMs; w += 10 {
				s.idle(t0.Add(time.Duration(w) * time.Millisecond))
			}
			resume := 100 + silenceMs
			s.idle(t0.Add(time.Duration(resume+lateMs) * time.Millisecond))
			s.packet(t0.Add(time.Duration(resume+lateMs+10)*time.Millisecond), qpcAt(float64(resume)), ones(480), false)
			// The first sample of the second burst must sit resume ms after the start.
			want := resume * 48
			first := -1
			for i := 100 * 48; i < len(rec.x); i++ {
				if rec.x[i] == 1 {
					first = i
					break
				}
			}
			// With lateMs > 0 the zeros made while the packet waited cover its
			// first samples, which are dropped: the position stays right.
			if first != want {
				t.Errorf("silence %d ms, late %d ms: sound resumes at sample %d, want %d", silenceMs, lateMs, first, want)
			}
			if got := len(rec.x); got != want+480-max(0, first-want) && got != want+480 {
				t.Errorf("silence %d late %d: total %d", silenceMs, lateMs, got)
			}
		}
	}
}

func TestRefSourceContinuousIsUntouchedByTimestampJitter(t *testing.T) {
	rec := &recorder{}
	s := &refSource{emit: rec.emit}
	t0 := time.Unix(100, 0)
	s.start(t0, qpcAt(0))
	for i := 0; i < 200; i++ {
		// Timestamps wander by +-3 ms; the samples must simply be appended.
		j := float64((i*7)%7) - 3
		s.packet(t0.Add(time.Duration(i+1)*10*time.Millisecond), qpcAt(float64(i*10)+j), ones(480), false)
	}
	if len(rec.x) != 200*480 {
		t.Fatalf("emitted %d samples, want %d", len(rec.x), 200*480)
	}
}

func TestRefSourceNoPacketsMakesZerosAtWallClockPace(t *testing.T) {
	rec := &recorder{}
	s := &refSource{emit: rec.emit}
	t0 := time.Unix(100, 0)
	s.start(t0, qpcAt(0))
	for ms := 0; ms <= 2000; ms += 10 {
		s.idle(t0.Add(time.Duration(ms) * time.Millisecond))
	}
	// 2 s minus the lag.
	want := 48 * (2000 - 10)
	if d := len(rec.x) - want; d < -480 || d > 480 {
		t.Fatalf("made %d zeros, want about %d", len(rec.x), want)
	}
	for _, v := range rec.x {
		if v != 0 {
			t.Fatal("non-zero sample made while idle")
		}
	}
	// A short pause between packets is not silence: nothing is made.
	rec.x = nil
	s.start(t0, qpcAt(0))
	s.idle(t0.Add(25 * time.Millisecond))
	if len(rec.x) != 0 {
		t.Fatalf("made %d samples in a 25 ms gap", len(rec.x))
	}
}

func TestRefSourceDiscontinuityFlagUsesTimestamp(t *testing.T) {
	rec := &recorder{}
	s := &refSource{emit: rec.emit}
	t0 := time.Unix(100, 0)
	s.start(t0, qpcAt(0))
	s.packet(t0.Add(10*time.Millisecond), qpcAt(0), ones(480), false)
	// The device lost 20 ms and says so.
	s.packet(t0.Add(40*time.Millisecond), qpcAt(30), ones(480), true)
	if len(rec.x) != 480+960+480 {
		t.Fatalf("emitted %d samples, want %d (20 ms of zeros inserted)", len(rec.x), 480+960+480)
	}
}

func TestRefSourceBadTimestampsAreIgnored(t *testing.T) {
	rec := &recorder{}
	s := &refSource{emit: rec.emit}
	t0 := time.Unix(100, 0)
	s.start(t0, qpcAt(0))
	s.packet(t0.Add(10*time.Millisecond), qpcAt(0), ones(480), false)
	s.idle(t0.Add(200 * time.Millisecond))
	n := len(rec.x)
	// A timestamp from before the last packet, and one a day ahead.
	s.packet(t0.Add(210*time.Millisecond), qpcAt(-50), ones(480), false)
	s.idle(t0.Add(500 * time.Millisecond))
	s.packet(t0.Add(510*time.Millisecond), qpcAt(86_400_000), ones(480), false)
	if len(rec.x) < n+960 {
		t.Fatalf("samples lost to bad timestamps: %d", len(rec.x))
	}
	// no timestamp at all
	s.idle(t0.Add(800 * time.Millisecond))
	s.packet(t0.Add(810*time.Millisecond), 0, ones(480), false)
}
