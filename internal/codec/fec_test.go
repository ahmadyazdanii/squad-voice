package codec

import (
	"testing"
	"time"
)

func TestFECController(t *testing.T) {
	var f FECController
	t0 := time.Unix(1000, 0)
	at := func(sec float64) time.Time { return t0.Add(time.Duration(sec * float64(time.Second))) }
	step := func(sec float64, loss int, wantOn bool, wantHint int) {
		t.Helper()
		on, hint := f.Update(at(sec), loss)
		if on != wantOn || hint != wantHint {
			t.Fatalf("t=%.0fs loss=%d: on=%v hint=%d, want %v/%d", sec, loss, on, hint, wantOn, wantHint)
		}
	}
	// No loss: off, and stays off. 1% is not enough.
	step(0, 0, false, 0)
	step(10, 1, false, 0)
	step(20, 0, false, 0)
	// 2% turns it on at once, hint clamped up to 5.
	step(21, 2, true, 5)
	step(22, 4, true, 5)
	step(23, 8, true, 8)
	step(24, 50, true, 20) // clamped down to 20
	step(25, 12, true, 12)
	// Loss falls below 2% but not below 1%: stays on, and the hold-off never starts.
	step(26, 1, true, 12)
	step(100, 1, true, 12)
	// Below 1%: counts 30 s from the first quiet reading.
	step(101, 0, true, 12)
	step(130.9, 0, true, 12)
	// A blip of 1% restarts the count.
	step(131, 1, true, 12)
	step(132, 0, true, 12)
	step(161.9, 0, true, 12)
	step(162, 0, false, 0) // 30 s after 132
	step(163, 0, false, 0)
	// Loss returns: on again at once.
	step(164, 3, true, 5)
	// A reading at >= 2% during the hold-off cancels it.
	step(170, 0, true, 5)
	step(190, 2, true, 5)
	step(215, 0, true, 5) // quiet since 215, not since 170
	step(244.9, 0, true, 5)
	step(245, 0, false, 0)
	f.Reset()
	if f.On() {
		t.Fatal("Reset left FEC on")
	}
}

// A link with occasional loss does not flap: readings of 0 and 2 alternating
// keep it on.
func TestFECControllerDoesNotFlap(t *testing.T) {
	var f FECController
	t0 := time.Unix(0, 0)
	on, _ := f.Update(t0, 2)
	if !on {
		t.Fatal("not on")
	}
	for i := 1; i < 600; i++ {
		loss := 0
		if i%20 == 0 {
			loss = 2
		}
		if on, _ := f.Update(t0.Add(time.Duration(i)*time.Second), loss); !on {
			t.Fatalf("flapped off at %ds", i)
		}
	}
}

func TestFECControllerAllocatesNothing(t *testing.T) {
	var f FECController
	now := time.Now()
	if n := testing.AllocsPerRun(1000, func() { now = now.Add(time.Second); f.Update(now, int(now.Unix()%7)) }); n != 0 {
		t.Fatalf("%.1f allocs", n)
	}
}
