package ui

import (
	"testing"
	"time"
)

func run(p *pulse, from time.Time, d time.Duration, fps int, target float64) time.Time {
	dt := time.Second / time.Duration(fps)
	t := from
	for el := time.Duration(0); el < d; el += dt {
		t = t.Add(dt)
		p.step(t, target)
	}
	return t
}

func TestPulseTargetMapping(t *testing.T) {
	cases := map[float64]float64{-120: 0, -60: 0, -35: 0.5, -10: 1, 0: 1}
	for db, want := range cases {
		if got := pulseTarget(db); got < want-0.001 || got > want+0.001 {
			t.Errorf("%v dB: %v want %v", db, got, want)
		}
	}
}

func TestPulseFastAttack(t *testing.T) {
	var p pulse
	t0 := time.Unix(100, 0)
	p.step(t0, 0)
	run(&p, t0, 140*time.Millisecond, 60, 1) // about 2 time constants
	if p.inner < 0.85 {
		t.Fatalf("attack too slow: %v", p.inner)
	}
	if p.outer >= p.inner {
		t.Fatalf("outer must lag inner: %v %v", p.outer, p.inner)
	}
}

func TestPulseReleaseIsSlowerAndSettles(t *testing.T) {
	var p pulse
	t0 := time.Unix(100, 0)
	p.step(t0, 0)
	now := run(&p, t0, 300*time.Millisecond, 60, 1)
	now = run(&p, now, 60*time.Millisecond, 60, 0)
	if p.inner < 0.2 {
		t.Fatalf("release must be slower than attack: %v after 60 ms", p.inner)
	}
	moving := true
	for i := 0; i < 200 && moving; i++ {
		now = now.Add(33 * time.Millisecond)
		moving = p.step(now, 0)
		if p.inner < 0 {
			t.Fatal("went negative")
		}
	}
	if moving {
		t.Fatal("never settled")
	}
}

func TestPulseIndependentOfFrameRate(t *testing.T) {
	a, b := pulse{}, pulse{}
	t0 := time.Unix(100, 0)
	a.step(t0, 0)
	b.step(t0, 0)
	run(&a, t0, 500*time.Millisecond, 30, 0.7)
	run(&b, t0, 500*time.Millisecond, 5, 0.7)
	if d := a.inner - b.inner; d > 0.02 || d < -0.02 {
		t.Fatalf("30 fps %v vs 5 fps %v", a.inner, b.inner)
	}
}

func TestFPSPolicy(t *testing.T) {
	if animInterval(true, false, true) != time.Second/30 {
		t.Error("foreground must be 30 fps")
	}
	if animInterval(true, false, false) != 200*time.Millisecond {
		t.Error("background must be at most 5 fps")
	}
	if animInterval(true, true, true) != 0 || animInterval(false, false, true) != 0 {
		t.Error("minimized or hidden must not animate")
	}
	if pollInterval(time.Second/30, false) < 100*time.Millisecond || pollInterval(time.Second/30, true) != time.Second/30 {
		t.Error("poll interval")
	}
}
