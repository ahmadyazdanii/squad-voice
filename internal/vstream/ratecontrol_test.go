package vstream

import (
	"testing"
	"time"
)

// drive feeds n updates, 500 ms apart, starting at *now.
func drive(rc *RateController, now *time.Time, n int, in Input) Decision {
	var d Decision
	for i := 0; i < n; i++ {
		d = rc.Update(in, *now)
		*now = now.Add(500 * time.Millisecond)
	}
	return d
}

var goodLink = Input{LossPct: 0, RTTMs: 30, QueueMs: 5}

func TestRateStartValues(t *testing.T) {
	tests := []struct {
		preset Preset
		start  int
		cap    int
	}{
		{PresetAuto, 1500, 4000},
		{PresetHigh, 1500, 4000},
		{PresetMedium, 1500, 2000},
		{PresetLow, 1000, 1000},
	}
	for _, tt := range tests {
		rc := New(tt.preset, 1920, 1080)
		if got := rc.Current().TargetKbps; got != tt.start {
			t.Errorf("preset %d: start %d, want %d", tt.preset, got, tt.start)
		}
		if tt.preset.CapKbps() != tt.cap {
			t.Errorf("preset %d: cap %d", tt.preset, tt.preset.CapKbps())
		}
	}
	if PresetFromQuality(2) != PresetMedium || PresetFromQuality(9) != PresetAuto {
		t.Error("PresetFromQuality")
	}
}

func TestLadderSelection(t *testing.T) {
	type step struct {
		target int
		h, fps int
	}
	tests := []struct {
		preset Preset
		steps  []step
	}{
		{PresetHigh, []step{{4000, 1080, 30}, {2500, 1080, 30}, {2499, 720, 30}, {1200, 720, 30},
			{1199, 720, 15}, {600, 720, 15}, {599, 540, 15}, {350, 540, 15}, {349, 360, 10}, {250, 360, 10}}},
		{PresetAuto, []step{{4000, 1080, 30}, {1500, 720, 30}, {300, 360, 10}}},
		{PresetMedium, []step{{2000, 720, 30}, {1200, 720, 30}, {1199, 720, 15}, {349, 360, 10}}},
		{PresetLow, []step{{1000, 720, 15}, {600, 720, 15}, {599, 540, 15}, {349, 360, 10}}},
	}
	for _, tt := range tests {
		for _, s := range tt.steps {
			rc := New(tt.preset, 1920, 1080)
			l := rc.ladder[rc.pickLevel(float64(s.target), -1)]
			if l.height != s.h || l.fps != s.fps {
				t.Errorf("preset %d target %d: got %dp%d, want %dp%d", tt.preset, s.target, l.height, l.fps, s.h, s.fps)
			}
		}
	}
}

func TestFitSize(t *testing.T) {
	tests := []struct {
		name          string
		srcW, srcH, h int
		wantW, wantH  int
	}{
		{"16:9 to 720", 1920, 1080, 720, 1280, 720},
		{"16:9 to 540", 1920, 1080, 540, 960, 540},
		{"16:9 to 360", 1920, 1080, 360, 640, 360},
		{"no upscale", 1280, 720, 1080, 1280, 720},
		{"no upscale small", 640, 360, 720, 640, 360},
		{"4:3", 1600, 1200, 720, 960, 720},
		{"odd source", 1367, 769, 1080, 1366, 768},
		{"ultrawide capped to 1920", 5120, 1440, 1080, 1920, 540},
		{"tall window", 600, 1400, 540, 230, 540},
		{"4k", 3840, 2160, 1080, 1920, 1080},
		{"tiny", 20, 20, 360, 20, 20},
		{"unknown source", 0, 0, 720, 1280, 720},
		{"very thin", 1000, 10, 720, 1000, 16},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, h := fitSize(tt.srcW, tt.srcH, tt.h)
			if w != tt.wantW || h != tt.wantH {
				t.Fatalf("got %dx%d, want %dx%d", w, h, tt.wantW, tt.wantH)
			}
			if w%2 != 0 || h%2 != 0 || w < minDim || h < minDim || w > maxWidth || h > maxHeight {
				t.Fatalf("size %dx%d violates the wire bounds", w, h)
			}
		})
	}
}

func TestFitSizeProperties(t *testing.T) {
	for srcW := 16; srcW <= 8000; srcW += 397 {
		for srcH := 16; srcH <= 4500; srcH += 211 {
			for _, h := range []int{360, 540, 720, 1080} {
				w, hh := fitSize(srcW, srcH, h)
				if w%2 != 0 || hh%2 != 0 || w < minDim || hh < minDim || w > maxWidth || hh > maxHeight {
					t.Fatalf("%dx%d@%d -> %dx%d", srcW, srcH, h, w, hh)
				}
				if w > srcW+1 && srcW >= minDim || hh > srcH+1 && srcH >= minDim {
					t.Fatalf("upscaled %dx%d@%d -> %dx%d", srcW, srcH, h, w, hh)
				}
			}
		}
	}
}

func TestRampUpOnCleanLink(t *testing.T) {
	rc := New(PresetAuto, 1920, 1080)
	now := t0
	prev := rc.Current().TargetKbps
	var reached time.Time
	var last Decision
	for i := 0; i < 80; i++ { // 40 s
		last = rc.Update(goodLink, now)
		if last.TargetKbps < prev {
			t.Fatalf("target fell on a clean link: %d -> %d", prev, last.TargetKbps)
		}
		prev = last.TargetKbps
		if prev == 4000 && reached.IsZero() {
			reached = now
		}
		now = now.Add(500 * time.Millisecond)
	}
	if reached.IsZero() || reached.Sub(t0) > 20*time.Second {
		t.Fatalf("did not reach the 4000 kbps cap in time (reached %v)", reached.Sub(t0))
	}
	if prev != 4000 {
		t.Fatalf("final target %d", prev)
	}
	if last.Width != 1920 || last.Height != 1080 || last.FPS != 30 {
		t.Fatalf("final format %+v", last)
	}
}

func TestRampRateIsEightPercentPerSecond(t *testing.T) {
	rc := New(PresetHigh, 1920, 1080)
	now := t0
	drive(rc, &now, 2, goodLink) // 1 s of "good" required first
	before := rc.Current().TargetKbps
	drive(rc, &now, 2, goodLink) // 1 more second
	after := rc.Current().TargetKbps
	growth := float64(after) / float64(before)
	if growth < 1.07 || growth > 1.10 {
		t.Fatalf("grew %.3fx in one second, want ~1.08x (%d -> %d)", growth, before, after)
	}
}

func TestNoIncreaseBeforeGoodHold(t *testing.T) {
	rc := New(PresetHigh, 1920, 1080)
	now := t0
	if d := rc.Update(goodLink, now); d.TargetKbps != 1500 {
		t.Fatal("first update must not change the target")
	}
	if d := rc.Update(goodLink, now.Add(500*time.Millisecond)); d.TargetKbps != 1500 {
		t.Fatal("must wait one second of good conditions")
	}
}

func TestSevereLossDropsFast(t *testing.T) {
	rc := New(PresetHigh, 1920, 1080)
	now := t0
	drive(rc, &now, 30, goodLink)
	start := rc.Current().TargetKbps
	if start < 2500 {
		t.Fatalf("setup: only %d kbps", start)
	}
	d := rc.Update(Input{LossPct: 15, RTTMs: 30}, now)
	if want := int(float64(start)*0.7 + 0.5); abs(d.TargetKbps-want) > 2 {
		t.Fatalf("15%% loss: %d -> %d, want ~%d", start, d.TargetKbps, want)
	}
	// Second sample within the same second must not cut again.
	d2 := rc.Update(Input{LossPct: 15, RTTMs: 30}, now.Add(500*time.Millisecond))
	if d2.TargetKbps != d.TargetKbps {
		t.Fatalf("decreased twice within a second: %d -> %d", d.TargetKbps, d2.TargetKbps)
	}
	d3 := rc.Update(Input{LossPct: 15, RTTMs: 30}, now.Add(time.Second))
	if d3.TargetKbps >= d.TargetKbps {
		t.Fatal("no further decrease after a second")
	}
	// After 3 s of sustained loss the rate fell to ~34% (0.7^3) or below.
	d4 := drive(rc, &now, 8, Input{LossPct: 15, RTTMs: 30})
	if d4.TargetKbps > start*35/100 && d4.TargetKbps > MinKbps {
		t.Fatalf("after 4 s of severe loss still at %d (from %d)", d4.TargetKbps, start)
	}
}

func TestNoIncreaseForThreeSecondsAfterSevere(t *testing.T) {
	rc := New(PresetHigh, 1920, 1080)
	now := t0
	drive(rc, &now, 20, goodLink)
	t1 := now
	cut := rc.Update(Input{LossPct: 12, RTTMs: 30}, now).TargetKbps
	for dt := 500 * time.Millisecond; dt < 3*time.Second; dt += 500 * time.Millisecond {
		if d := rc.Update(goodLink, t1.Add(dt)); d.TargetKbps != cut {
			t.Fatalf("target changed to %d at +%v during the hold-off", d.TargetKbps, dt)
		}
	}
	var grew bool
	for dt := 3 * time.Second; dt <= 6*time.Second; dt += 500 * time.Millisecond {
		if rc.Update(goodLink, t1.Add(dt)).TargetKbps > cut {
			grew = true
		}
	}
	if !grew {
		t.Fatal("no recovery after the hold-off")
	}
}

func TestMildCongestion(t *testing.T) {
	tests := []struct {
		name string
		in   Input
		want float64
	}{
		{"loss 3%", Input{LossPct: 3, RTTMs: 30}, 0.9},
		{"loss 9%", Input{LossPct: 9, RTTMs: 30}, 0.9},
		{"rtt +60", Input{LossPct: 0, RTTMs: 90}, 0.9},
		{"loss 10% is severe", Input{LossPct: 10, RTTMs: 30}, 0.7},
		{"rtt +101 is severe", Input{LossPct: 0, RTTMs: 131}, 0.7},
		{"queue 201 is severe", Input{LossPct: 0, RTTMs: 30, QueueMs: 201}, 0.7},
		{"loss unknown counts as 0", Input{LossPct: 255, RTTMs: 30}, 1.08},
		{"loss 2% holds", Input{LossPct: 2, RTTMs: 30}, 1.0},
		{"rtt +45 holds", Input{LossPct: 0, RTTMs: 75}, 1.0},
		{"queue 100 holds", Input{LossPct: 0, RTTMs: 30, QueueMs: 100}, 1.0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rc := New(PresetHigh, 1920, 1080)
			now := t0
			rc.Update(Input{RTTMs: 30}, now) // establishes the baseline
			now = now.Add(time.Second)
			d := rc.Update(tt.in, now)
			want := int(1500*tt.want + 0.5)
			if abs(d.TargetKbps-want) > 1 {
				t.Fatalf("got %d, want %d", d.TargetKbps, want)
			}
		})
	}
}

func TestMildDecreaseOncePerSecond(t *testing.T) {
	rc := New(PresetHigh, 1920, 1080)
	now := t0
	bad := Input{LossPct: 5, RTTMs: 30}
	var seen []int
	for i := 0; i < 6; i++ { // 3 s
		seen = append(seen, rc.Update(bad, now).TargetKbps)
		now = now.Add(500 * time.Millisecond)
	}
	want := []int{1350, 1350, 1215, 1215, 1094, 1094}
	for i := range want {
		if abs(seen[i]-want[i]) > 1 {
			t.Fatalf("sequence %v, want %v", seen, want)
		}
	}
}

func TestRTTBaselineIsMinOver30Seconds(t *testing.T) {
	rc := New(PresetHigh, 1920, 1080)
	now := t0
	rc.Update(Input{RTTMs: 30}, now)
	// A permanently higher RTT looks like bufferbloat at first...
	now = now.Add(500 * time.Millisecond)
	d := rc.Update(Input{RTTMs: 120}, now)
	if d.TargetKbps >= 1500 {
		t.Fatal("RTT increase over baseline ignored")
	}
	// ...but after the old minimum leaves the 30 s window it becomes the new baseline.
	drive(rc, &now, 70, Input{RTTMs: 120})
	low := rc.Current().TargetKbps
	drive(rc, &now, 30, Input{RTTMs: 120})
	if rc.Current().TargetKbps <= low {
		t.Fatalf("no recovery after the baseline adapted: %d -> %d", low, rc.Current().TargetKbps)
	}
}

func TestUnknownRTTIgnored(t *testing.T) {
	rc := New(PresetHigh, 1920, 1080)
	now := t0
	d := drive(rc, &now, 10, Input{RTTMs: 0})
	if d.TargetKbps <= 1500 {
		t.Fatalf("unknown RTT should not block ramping: %d", d.TargetKbps)
	}
}

func TestBudgetClamp(t *testing.T) {
	tests := []struct {
		name   string
		preset Preset
		budget int
		want   int
	}{
		{"budget below target", PresetHigh, 800, 800},
		{"budget above cap", PresetHigh, 9000, 4000},
		{"no budget", PresetHigh, 0, 4000},
		{"budget under floor", PresetHigh, 100, MinKbps},
		{"cap beats budget", PresetLow, 5000, 1000},
		{"budget equals floor", PresetMedium, 250, 250},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rc := New(tt.preset, 1920, 1080)
			now := t0
			in := goodLink
			in.BudgetKbps = tt.budget
			d := drive(rc, &now, 100, in)
			if d.TargetKbps != tt.want {
				t.Fatalf("got %d, want %d", d.TargetKbps, tt.want)
			}
		})
	}
}

func TestBudgetDropAppliesImmediately(t *testing.T) {
	rc := New(PresetHigh, 1920, 1080)
	now := t0
	drive(rc, &now, 40, goodLink)
	in := goodLink
	in.BudgetKbps = 700
	if d := rc.Update(in, now); d.TargetKbps != 700 {
		t.Fatalf("got %d", d.TargetKbps)
	}
}

func TestFloorHolds(t *testing.T) {
	rc := New(PresetHigh, 1920, 1080)
	now := t0
	d := drive(rc, &now, 100, Input{LossPct: 50, RTTMs: 30})
	if d.TargetKbps != MinKbps || d.Height != 360 || d.FPS != 10 {
		t.Fatalf("%+v", d)
	}
}

func TestLadderHysteresisNoFlapping(t *testing.T) {
	tests := []struct {
		name       string
		budgets    [2]int
		maxChanges int
	}{
		{"within the dead band", [2]int{1160, 1240}, 0},
		{"across a threshold", [2]int{1100, 1300}, 1},
		{"around 600", [2]int{580, 650}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rc := New(PresetHigh, 1920, 1080)
			now := t0
			drive(rc, &now, 4, goodLink)
			prev := rc.Current()
			changes := 0
			for i := 0; i < 200; i++ {
				in := goodLink
				in.BudgetKbps = tt.budgets[i%2]
				d := rc.Update(in, now)
				now = now.Add(500 * time.Millisecond)
				if d.Height != prev.Height || d.FPS != prev.FPS || d.Width != prev.Width {
					changes++
				}
				prev = d
			}
			if changes > tt.maxChanges+2 { // the first moves onto the band may count
				t.Fatalf("%d format changes while the budget oscillates", changes)
			}
		})
	}
}

func TestResolutionChangeSpacing(t *testing.T) {
	rc := New(PresetHigh, 1920, 1080)
	now := t0
	type change struct {
		at time.Time
		up bool
	}
	var changes []change
	prev := rc.Current()
	for i := 0; i < 400; i++ { // 200 s, budget swings between 4000 and 300 every 3 s
		in := goodLink
		in.BudgetKbps = 4000
		if (i/6)%2 == 1 {
			in.BudgetKbps = 300
		}
		if d := rc.Update(in, now); d.Restart {
			changes = append(changes, change{now, d.Width*d.Height > prev.Width*prev.Height})
		}
		prev = rc.Current()
		now = now.Add(500 * time.Millisecond)
	}
	if len(changes) < 4 {
		t.Fatalf("setup: only %d restarts", len(changes))
	}
	downs := 0
	for i := 1; i < len(changes); i++ {
		gap := changes[i].at.Sub(changes[i-1].at)
		want := demotionSpacing
		if changes[i].up {
			want = resolutionSpacing
		} else {
			downs++
		}
		if gap < want {
			t.Fatalf("change %d (up=%v) only %v after the previous", i, changes[i].up, gap)
		}
	}
	if downs == 0 {
		t.Fatal("no demotion happened")
	}
}

func TestDemotionWaitsTwoSecondsNotTen(t *testing.T) {
	rc := New(PresetHigh, 1920, 1080)
	now := t0
	var d Decision
	for i := 0; i < 80 && d.Height != 1080; i++ {
		d = rc.Update(goodLink, now)
		now = now.Add(500 * time.Millisecond)
	}
	if d.Height != 1080 {
		t.Fatal("never reached 1080p")
	}
	promoted := now.Add(-500 * time.Millisecond)
	in := goodLink
	in.BudgetKbps = 700
	var at time.Time
	for i := 0; i < 40 && at.IsZero(); i++ {
		if d = rc.Update(in, now); d.Restart {
			at = now
		}
		now = now.Add(500 * time.Millisecond)
	}
	if at.IsZero() || d.Height >= 1080 {
		t.Fatalf("no demotion: %+v", d)
	}
	if gap := at.Sub(promoted); gap < demotionSpacing || gap > demotionSpacing+time.Second {
		t.Fatalf("demoted %v after the promotion, want about %v", gap, demotionSpacing)
	}
}

func TestStalePromotionIsNotApplied(t *testing.T) {
	rc := New(PresetHigh, 1920, 1080)
	now := t0
	d := drive(rc, &now, 4, goodLink)
	if d.Height != 720 {
		t.Fatalf("setup %+v", d)
	}
	// A short budget spike inside the resize spacing makes 1080p attractive
	// (the level moves up) but is blocked; then the target falls back into
	// the dead band of the 1080p step, which would keep the stale level.
	in := goodLink
	in.BudgetKbps = 4000
	rc.resized, rc.lastResize = true, now.Add(-time.Second) // a resize one second ago
	rc.target = 2900
	if d = rc.Update(in, now); d.Restart || d.Height != 720 {
		t.Fatalf("promotion not blocked: %+v", d)
	}
	rc.target = 2500 // between 1.15 x 2500 (promote) and 0.95 x 2500 (demote)
	now = now.Add(resolutionSpacing + time.Second)
	in.BudgetKbps = 2500
	if d = rc.Update(in, now); d.Restart || d.Height != 720 {
		t.Fatalf("stale promotion applied at target %d: %+v", d.TargetKbps, d)
	}
}

func TestFPSChangesWithoutRestartAnyTime(t *testing.T) {
	rc := New(PresetHigh, 1920, 1080)
	now := t0
	drive(rc, &now, 4, goodLink)
	cur := rc.Current()
	if cur.Height != 720 || cur.FPS != 30 {
		t.Fatalf("setup %+v", cur)
	}
	// A budget of 1000 sends the ladder to 720p15 right away (same size).
	in := goodLink
	in.BudgetKbps = 1000
	d := rc.Update(in, now)
	if d.Restart || d.Height != 720 || d.FPS != 15 {
		t.Fatalf("%+v", d)
	}
}

func TestDemotionBlockedByResizeLimitStillCutsFPS(t *testing.T) {
	rc := New(PresetHigh, 1920, 1080)
	now := t0
	// Climb to 1080p30 (restart), then collapse the budget within 10 s.
	var d Decision
	for i := 0; i < 80 && d.Height != 1080; i++ {
		d = rc.Update(goodLink, now)
		now = now.Add(500 * time.Millisecond)
	}
	if d.Height != 1080 {
		t.Fatal("never reached 1080p")
	}
	in := goodLink
	in.BudgetKbps = 300
	d = rc.Update(in, now)
	if d.Restart || d.Height != 1080 || d.FPS != 10 {
		t.Fatalf("expected fps cut at the old size, got %+v", d)
	}
	// Once the demotion spacing has passed the resize happens.
	var restarted bool
	for i := 0; i < 22 && !restarted; i++ {
		now = now.Add(500 * time.Millisecond)
		d = rc.Update(in, now)
		restarted = d.Restart
	}
	if !restarted || d.Height != 360 {
		t.Fatalf("resize never applied: %+v", d)
	}
}

func TestNeverUpscalesSource(t *testing.T) {
	rc := New(PresetHigh, 1280, 720)
	now := t0
	d := drive(rc, &now, 80, goodLink)
	if d.Width != 1280 || d.Height != 720 || d.FPS != 30 {
		t.Fatalf("%+v", d)
	}
	small := New(PresetHigh, 800, 600)
	if c := small.Current(); c.Width != 800 || c.Height != 600 {
		t.Fatalf("%+v", c)
	}
}

func TestSourceChangeRestartsImmediately(t *testing.T) {
	rc := New(PresetHigh, 1920, 1080)
	now := t0
	d := rc.Update(goodLink, now)
	if d.Restart {
		t.Fatalf("%+v", d)
	}
	rc.SetSource(1000, 1000)
	now = now.Add(500 * time.Millisecond)
	d = rc.Update(goodLink, now)
	if !d.Restart || d.Width != 720 || d.Height != 720 {
		t.Fatalf("%+v", d)
	}
	if rc.Update(goodLink, now.Add(500*time.Millisecond)).Restart {
		t.Fatal("restart repeated")
	}
}

func TestDecisionEvenDimensions(t *testing.T) {
	for _, src := range [][2]int{{1366, 768}, {1441, 901}, {2561, 1081}, {17, 17}} {
		rc := New(PresetAuto, src[0], src[1])
		now := t0
		for i := 0; i < 60; i++ {
			in := goodLink
			in.BudgetKbps = 300 + (i%7)*600
			d := rc.Update(in, now)
			now = now.Add(500 * time.Millisecond)
			if d.Width%2 != 0 || d.Height%2 != 0 || d.Width < 16 || d.Height < 16 {
				t.Fatalf("source %v: %+v", src, d)
			}
		}
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
