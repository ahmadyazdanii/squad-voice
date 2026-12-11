package jitter

import (
	"math/rand"
	"sort"
	"testing"
	"time"
)

// wifiStream builds talkspurts of speechFrames frames (with a 1 s pause
// between) on a link whose base delay is baseMs, where each packet has
// probability spikeP of being held up spikeLo..spikeHi ms. Wi-Fi retries keep
// packets in order, so a delayed packet holds up those behind it, which then
// arrive in a burst just after it.
func wifiStream(rng *rand.Rand, total time.Duration, speechFrames int, baseMs, spikeP float64, spikeLo, spikeHi int, inOrder bool) []pkt {
	var ps []pkt
	var prevArr time.Duration
	seq := uint16(1000)
	var at time.Duration // send time of the next frame
	for at < total {
		for i := 0; i < speechFrames && at < total; i++ {
			d := baseMs + rng.Float64()*2 // 4..6 ms
			if rng.Float64() < spikeP {
				d += float64(spikeLo + rng.Intn(spikeHi-spikeLo+1))
			}
			arr := at + time.Duration(d*float64(time.Millisecond))
			if inOrder && arr <= prevArr {
				arr = prevArr + time.Millisecond
			}
			prevArr = arr
			var f byte
			if i == speechFrames-1 {
				f = FlagLast
			}
			ps = append(ps, mk(seq, f, arr))
			seq++
			at += 20 * time.Millisecond
		}
		at += time.Second
	}
	sort.SliceStable(ps, func(i, j int) bool { return ps[i].arrive < ps[j].arrive })
	return ps
}

type wifiResult struct {
	late, concealed, played uint64
	finalTarget, maxBump    int
	avgTarget               float64
}

func runWifi(t *testing.T, seed int64, adapt bool, spikeP float64, minutes int, inOrder bool) wifiResult {
	rng := rand.New(rand.NewSource(seed))
	total := time.Duration(minutes) * time.Minute
	ps := wifiStream(rng, total, 150, 4, spikeP, 40, 75, inOrder) // 3 s talkspurts
	b := New(&fakeDec{})
	b.noAdapt = !adapt
	ticks := int(total/(20*time.Millisecond)) + 200
	// run() would collect every result; step by hand to sample the target.
	pcm := make([]float32, FrameSamples)
	pi := 0
	var res wifiResult
	sum, n := 0, 0
	for k := 0; k < ticks; k++ {
		now := time.Duration(k) * 20 * time.Millisecond
		for pi < len(ps) && ps[pi].arrive <= now {
			b.Push(ps[pi].seq, ps[pi].flags, ps[pi].data, t0.Add(ps[pi].arrive))
			pi++
		}
		if st := b.Pop(pcm); st != Silence {
			sum += b.target
			n++
		}
		if s := b.bump; s > res.maxBump {
			res.maxBump = s
		}
	}
	st := b.Stats()
	res.late, res.concealed, res.played = st.Late, st.Concealed, st.Played
	res.finalTarget = st.TargetFrames
	if n > 0 {
		res.avgTarget = float64(sum) / float64(n)
	}
	return res
}

// Spikes of 40..75 ms on a 4 ms link: the RFC 3550 estimate alone leaves a
// stream of frames that are not there in time and are concealed (heard as
// gaps, never shown as loss); the adaptive target removes most of them. Late
// counts packets that arrive after their frame was already given up. Both
// kinds of Wi-Fi are covered: retries that keep order (a spike holds up the
// packets behind it) and spikes that reorder.
func TestWifiSpikesAdaptiveTargetCutsLateFrames(t *testing.T) {
	const minutes = 10
	for _, inOrder := range []bool{true, false} {
		var before, after wifiResult
		for seed := int64(1); seed <= 5; seed++ {
			b := runWifi(t, seed, false, 0.03, minutes, inOrder)
			a := runWifi(t, seed, true, 0.03, minutes, inOrder)
			before.late += b.late
			before.concealed += b.concealed
			before.played += b.played
			before.avgTarget += b.avgTarget / 5
			after.late += a.late
			after.concealed += a.concealed
			after.played += a.played
			after.avgTarget += a.avgTarget / 5
			after.maxBump = max(after.maxBump, a.maxBump)
		}
		t.Logf("spiky Wi-Fi (in order: %v), 5 runs of %d min, 3%% of packets held 40-75 ms:", inOrder, minutes)
		t.Logf("  estimate only  : late %d, concealed %d, played %d, mean target %.1f frames (%.0f ms)",
			before.late, before.concealed, before.played, before.avgTarget, before.avgTarget*20)
		t.Logf("  with adaptation: late %d, concealed %d, played %d, mean target %.1f frames (%.0f ms), max bump %d",
			after.late, after.concealed, after.played, after.avgTarget, after.avgTarget*20, after.maxBump)
		if before.concealed == 0 {
			t.Fatal("the scenario no longer produces concealed frames without adaptation")
		}
		if (after.late+after.concealed)*3 > before.late+before.concealed {
			t.Fatalf("adaptation did not cut late/concealed frames enough")
		}
		if after.avgTarget > 8 || after.maxBump > maxTargetFrames-minTargetFrames {
			t.Fatalf("target out of bounds: %+v", after)
		}
	}
}

// A clean link never leaves the 40 ms floor, so adaptation costs nothing there.
func TestWifiCleanLinkStaysAtFortyMs(t *testing.T) {
	for seed := int64(1); seed <= 3; seed++ {
		r := runWifi(t, seed, true, 0, 5, true)
		if r.late != 0 || r.concealed != 0 || r.maxBump != 0 || r.finalTarget != minTargetFrames || r.avgTarget != float64(minTargetFrames) {
			t.Fatalf("clean link: %+v", r)
		}
	}
}

// The extra target is released again after 30 s without trouble, a frame at a
// time, and the total never passes 160 ms.
func TestBumpDecaysAndIsBounded(t *testing.T) {
	b := New(&fakeDec{})
	for i := 0; i < 20; i++ {
		b.ticks += bumpCooldown
		b.hurt()
	}
	if b.bump != maxTargetFrames-minTargetFrames {
		t.Fatalf("bump %d", b.bump)
	}
	b.jit = 100 // the estimate alone would ask for 17 frames
	if got := b.computeTarget(); got != maxTargetFrames {
		t.Fatalf("target %d", got)
	}
	b.jit = 0
	if got := b.computeTarget(); got != maxTargetFrames {
		t.Fatalf("bumped target %d", got)
	}
	// repeated trouble inside the cooldown counts once
	c := New(&fakeDec{})
	c.hurt()
	c.ticks += 10
	c.hurt()
	if c.bump != 1 {
		t.Fatalf("cooldown ignored: bump %d", c.bump)
	}
	// one frame per 30 s of quiet
	for want := b.bump - 1; want >= 0; want-- {
		b.ticks += decayFrames - 1
		b.relax()
		if b.bump != want+1 {
			t.Fatalf("decayed early to %d", b.bump)
		}
		b.ticks++
		b.relax()
		if b.bump != want {
			t.Fatalf("bump %d, want %d", b.bump, want)
		}
	}
	if got := b.computeTarget(); got != minTargetFrames {
		t.Fatalf("target after decay %d", got)
	}
}
