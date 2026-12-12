package music

import (
	"math"
	"testing"
)

func TestDuckerEnvelope(t *testing.T) {
	d := NewDucker()
	// Quiet: full gain, no change.
	if f, to := d.Step(false, true); f != 1 || to != 1 {
		t.Fatalf("idle %v %v", f, to)
	}
	// A voice starts: the floor is reached in 80 ms (4 frames), never below it.
	var gains []float32
	for i := 0; i < 8; i++ {
		_, to := d.Step(true, true)
		gains = append(gains, to)
	}
	if math.Abs(float64(gains[3])-DuckFloor) > 1e-6 {
		t.Fatalf("not at the floor after 80 ms: %v", gains)
	}
	for i := 1; i < len(gains); i++ {
		if gains[i] > gains[i-1] || gains[i] < DuckFloor-1e-6 {
			t.Fatalf("not monotone to the floor: %v", gains)
		}
	}
	if gains[0] < 0.8 || gains[0] > 0.83 {
		t.Fatalf("first frame %v: the ramp is not 80 ms long", gains[0])
	}
	// The voice stops: held for 600 ms (30 frames), then back to full over 200 ms.
	for i := 0; i < duckHoldFrames; i++ {
		if _, to := d.Step(false, true); math.Abs(float64(to)-DuckFloor) > 1e-6 {
			t.Fatalf("released early at hold frame %d: %v", i, to)
		}
	}
	var up []float32
	for i := 0; i < duckReleaseFrames+2; i++ {
		_, to := d.Step(false, true)
		up = append(up, to)
	}
	if up[0] <= DuckFloor || up[duckReleaseFrames-1] != 1 {
		t.Fatalf("release %v", up)
	}
	// A new word during the hold keeps it down and restarts the hold.
	for i := 0; i < 5; i++ {
		d.Step(true, true)
	}
	for i := 0; i < duckHoldFrames-1; i++ {
		d.Step(false, true)
	}
	d.Step(true, true)
	for i := 0; i < duckHoldFrames; i++ {
		if _, to := d.Step(false, true); to > DuckFloor+1e-6 {
			t.Fatal("the hold did not restart")
		}
	}
}

func TestDuckerDisabledAndZeroValue(t *testing.T) {
	d := NewDucker()
	for i := 0; i < 10; i++ {
		d.Step(true, true)
	}
	// Turning the setting off brings the music back at the release speed.
	var last float32
	for i := 0; i < duckReleaseFrames+1; i++ {
		_, last = d.Step(true, false)
	}
	if last != 1 {
		t.Fatalf("disabled ducker at %v", last)
	}
	var z Ducker
	if f, to := z.Step(false, true); f != 1 || to != 1 {
		t.Fatalf("zero value %v %v", f, to)
	}
}

func TestMixRampsAndAdds(t *testing.T) {
	const n = 8
	l, r := make([]float32, n), make([]float32, n)
	in := make([]float32, 2*n)
	for i := range in {
		in[i] = 1
	}
	Mix(l, r, in, 1, 0.3, 0.5)
	if l[0] < 0.4 || math.Abs(float64(l[n-1])-0.15) > 1e-4 || math.Abs(float64(r[n-1])-0.15) > 1e-4 {
		t.Fatalf("ramp %v", l)
	}
	for i := 1; i < n; i++ {
		if l[i] > l[i-1] {
			t.Fatalf("not falling: %v", l)
		}
	}
	Mix(l, r, in, 1, 1, 1) // adds to what is there
	if math.Abs(float64(l[n-1])-1.15) > 1e-4 {
		t.Fatalf("add %v", l[n-1])
	}
	Mix(nil, nil, nil, 1, 1, 1)
}

func TestDuckerDoesNotAllocate(t *testing.T) {
	d := NewDucker()
	l, r, in := make([]float32, 960), make([]float32, 960), make([]float32, 1920)
	if a := testing.AllocsPerRun(100, func() {
		f, to := d.Step(true, true)
		Mix(l, r, in, f, to, 1)
	}); a != 0 {
		t.Fatalf("%v allocs", a)
	}
}
