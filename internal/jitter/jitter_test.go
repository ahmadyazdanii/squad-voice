package jitter

import (
	"math/rand"
	"sort"
	"testing"
	"time"

	"squadvoice/internal/codec"
)

var t0 = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

type fakeDec struct {
	fec  bool
	fail bool
}

func seqOf(p []byte) uint16 { return uint16(p[0])<<8 | uint16(p[1]) }

func (f *fakeDec) fill(pcm []float32, v float32) {
	for i := range pcm {
		pcm[i] = v
	}
}
func (f *fakeDec) Decode(p []byte, pcm []float32) error {
	if f.fail {
		return codec.ErrDecoder
	}
	f.fill(pcm, float32(seqOf(p)))
	return nil
}
func (f *fakeDec) DecodeFEC(p []byte, pcm []float32) error {
	f.fill(pcm, float32(seqOf(p)-1)+0.5)
	return nil
}
func (f *fakeDec) PLC(pcm []float32) error { f.fill(pcm, -1); return nil }
func (f *fakeDec) HasFEC([]byte) bool      { return f.fec }

type pkt struct {
	seq    uint16
	flags  byte
	arrive time.Duration
	data   []byte
}

func mk(seq uint16, flags byte, arrive time.Duration) pkt {
	return pkt{seq: seq, flags: flags, arrive: arrive, data: []byte{byte(seq >> 8), byte(seq), 0}}
}

type out struct {
	st  Status
	val float32
}

// run delivers packets (sorted by arrival) on a 20 ms audio clock starting at
// tickStart and pops once per tick.
func run(b *Buffer, ps []pkt, tickStart time.Duration, ticks int) []out {
	sort.SliceStable(ps, func(i, j int) bool { return ps[i].arrive < ps[j].arrive })
	pcm := make([]float32, FrameSamples)
	res := make([]out, 0, ticks)
	pi := 0
	for k := 0; k < ticks; k++ {
		now := tickStart + time.Duration(k)*20*time.Millisecond
		for pi < len(ps) && ps[pi].arrive <= now {
			b.Push(ps[pi].seq, ps[pi].flags, ps[pi].data, t0.Add(ps[pi].arrive))
			pi++
		}
		st := b.Pop(pcm)
		res = append(res, out{st, pcm[0]})
	}
	return res
}

func stream(base uint16, n int, delay func(i int) time.Duration, lost func(i int) bool, period time.Duration, last bool) []pkt {
	var ps []pkt
	for i := 0; i < n; i++ {
		if lost != nil && lost(i) {
			continue
		}
		var f byte
		if last && i == n-1 {
			f = FlagLast
		}
		ps = append(ps, mk(base+uint16(i), f, time.Duration(i)*period+delay(i)))
	}
	return ps
}

func zero(int) time.Duration { return 0 }

func count(rs []out, s Status) (n int) {
	for _, r := range rs {
		if r.st == s {
			n++
		}
	}
	return
}

func TestInOrderPlaysEverythingOnce(t *testing.T) {
	b := New(&fakeDec{})
	rs := run(b, stream(100, 50, zero, nil, 20*time.Millisecond, true), 0, 80)
	var got []float32
	for _, r := range rs {
		if r.st == Played {
			got = append(got, r.val)
		} else if r.st != Silence {
			t.Fatalf("unexpected status %v", r.st)
		}
	}
	if len(got) != 50 {
		t.Fatalf("played %d", len(got))
	}
	for i, v := range got {
		if v != float32(100+i) {
			t.Fatalf("frame %d = %v", i, v)
		}
	}
	// Silence after the talkspurt, and nothing concealed.
	if rs[79].st != Silence || b.Stats().Concealed != 0 {
		t.Fatal("tail")
	}
	// Startup latency: first frame is played once target depth (2 frames) is there.
	first := -1
	for i, r := range rs {
		if r.st == Played {
			first = i
			break
		}
	}
	if first > 2 {
		t.Errorf("first playout at tick %d", first)
	}
}

func TestWraparound(t *testing.T) {
	b := New(&fakeDec{fec: true})
	ps := stream(65500, 100, zero, func(i int) bool { return i%7 == 3 }, 20*time.Millisecond, true)
	rs := run(b, ps, 0, 130)
	st := b.Stats()
	if st.Concealed != 0 || st.Played+st.Recovered != 100 {
		t.Fatalf("%+v", st)
	}
	// values must progress modulo 65536 without jumps
	prev := -1.0
	for _, r := range rs {
		if r.st == Silence {
			continue
		}
		v := float64(int(r.val)) // FEC marker .5 truncates to seq-1... use floor
		if r.st == Recovered {
			v = float64(int(r.val))
		}
		if prev >= 0 {
			d := int(v) - int(prev)
			if d < 0 {
				d += 65536
			}
			if d != 1 {
				t.Fatalf("value step %d (prev %v cur %v)", d, prev, v)
			}
		}
		prev = v
	}
}

func TestDuplicateAndLate(t *testing.T) {
	b := New(&fakeDec{})
	ps := stream(0, 20, zero, nil, 20*time.Millisecond, true)
	ps = append(ps, mk(5, 0, 130*time.Millisecond)) // duplicate of a packet still queued or already played
	ps = append(ps, mk(2, 0, 300*time.Millisecond)) // very late
	rs := run(b, ps, 0, 40)
	if n := count(rs, Played); n != 20 {
		t.Fatalf("played %d", n)
	}
	st := b.Stats()
	if st.Late+st.Duplicate < 2 {
		t.Fatalf("late/dup not counted: %+v", st)
	}
}

func TestSingleLossesRecoveredByFEC(t *testing.T) {
	b := New(&fakeDec{fec: true})
	ps := stream(0, 200, zero, func(i int) bool { return i%10 == 5 }, 20*time.Millisecond, true)
	rs := run(b, ps, 0, 230)
	st := b.Stats()
	if st.Recovered != 20 || st.Concealed != 0 || st.Played != 180 {
		t.Fatalf("%+v", st)
	}
	// Sequence output has no gaps.
	n := 0
	for _, r := range rs {
		if r.st != Silence {
			n++
		}
	}
	if n != 200 {
		t.Fatalf("output frames %d", n)
	}
}

func TestLossWithoutFECUsesPLC(t *testing.T) {
	b := New(&fakeDec{fec: false})
	ps := stream(0, 100, zero, func(i int) bool { return i%10 == 5 }, 20*time.Millisecond, true)
	rs := run(b, ps, 0, 130)
	st := b.Stats()
	if st.Concealed != 10 || st.Recovered != 0 {
		t.Fatalf("%+v", st)
	}
	for _, r := range rs {
		if r.st == Concealed && r.val >= 0 {
			t.Fatal("PLC frame not marked")
		}
	}
}

func TestBurstLossRunsOutToSilenceThenResumes(t *testing.T) {
	b := New(&fakeDec{fec: true})
	// 10 frames lost in the middle. Later packets are not there yet at playout
	// time, so PLC runs out after 5 frames and the talkspurt restarts.
	ps := stream(0, 100, zero, func(i int) bool { return i >= 40 && i < 50 }, 20*time.Millisecond, true)
	rs := run(b, ps, 0, 130)
	st := b.Stats()
	_ = rs
	if st.Concealed != 5 || st.RunOuts != 1 || st.Played != 90 {
		t.Fatalf("%+v", st)
	}
}

func TestReorderingWithinDepth(t *testing.T) {
	b := New(&fakeDec{})
	// Swap arrival order of neighbouring pairs by 25 ms.
	ps := stream(0, 100, func(i int) time.Duration {
		if i%4 == 1 {
			return 25 * time.Millisecond
		}
		return 0
	}, nil, 20*time.Millisecond, true)
	rs := run(b, ps, 0, 130)
	st := b.Stats()
	t.Logf("%+v", st)
	// Target depth adapts upward after the first reorders; only a couple of
	// early concealments are tolerable.
	if st.Played < 95 || st.Late > 5 {
		t.Fatalf("%+v", st)
	}
	_ = rs
}

func TestJitterAdaptsTarget(t *testing.T) {
	b := New(&fakeDec{fec: true})
	r := rand.New(rand.NewSource(1))
	n := 400
	ps := stream(0, n, func(i int) time.Duration {
		return time.Duration(r.Intn(40)) * time.Millisecond
	}, nil, 20*time.Millisecond, false)
	// Three talkspurts: mark ends and resend with gaps is complex; instead
	// check the estimate after one long spurt and the target at a new spurt.
	run(b, ps, 60*time.Millisecond, n+10)
	st := b.Stats()
	t.Logf("jitter %.1f ms target %d frames", st.JitterMs, st.TargetFrames)
	if st.JitterMs < 5 {
		t.Errorf("jitter estimate too low: %v", st.JitterMs)
	}
	// Start another spurt (after run-out) and observe the adapted target.
	ps2 := stream(uint16(n+50), 10, zero, nil, 20*time.Millisecond, true)
	for i := range ps2 {
		ps2[i].arrive += time.Duration(n+20) * 20 * time.Millisecond
	}
	run(b, ps2, time.Duration(n+20)*20*time.Millisecond, 20)
	if got := b.Stats().TargetFrames; got <= 2 {
		t.Errorf("target did not adapt: %d", got)
	}
}

func TestShortTalkspurts(t *testing.T) {
	// One-frame spurt with last flag plays immediately.
	b := New(&fakeDec{})
	rs := run(b, []pkt{mk(7, FlagLast, 0)}, 0, 6)
	if rs[0].st != Played {
		t.Errorf("single last frame: %v", rs[0].st)
	}
	// One frame without last flag (lost end) must play via timeout.
	b = New(&fakeDec{})
	rs = run(b, []pkt{mk(9, 0, 0)}, 0, 10)
	if count(rs, Played) != 1 {
		t.Errorf("timeout play: %+v", rs)
	}
	// Two short spurts back-to-back with continuing seq.
	b = New(&fakeDec{})
	ps := []pkt{mk(0, 0, 0), mk(1, FlagLast, 20*time.Millisecond), mk(2, 0, 400*time.Millisecond), mk(3, 0, 420*time.Millisecond), mk(4, FlagLast, 440*time.Millisecond)}
	rs = run(b, ps, 0, 40)
	if st := b.Stats(); st.Played != 5 || st.Concealed != 0 {
		t.Errorf("%+v", st)
	}
}

func TestStallBurstDoesNotLeavePermanentLatency(t *testing.T) {
	b := New(&fakeDec{fec: true})
	// Frames 0..99 on time; network stalls so that frames 100..139 (800 ms)
	// arrive together at 100*20+800; stream continues after.
	var ps []pkt
	for i := 0; i < 400; i++ {
		at := time.Duration(i) * 20 * time.Millisecond
		if i >= 100 && i < 140 {
			at = 140*20*time.Millisecond + 0
		}
		ps = append(ps, mk(uint16(i), 0, at))
	}
	rs := run(b, ps, 0, 410)
	// Latency of the final frames: tick index minus frame index.
	var lag int
	for k := len(rs) - 1; k >= 0; k-- {
		if rs[k].st == Played {
			lag = k - int(rs[k].val)
			break
		}
	}
	st := b.Stats()
	t.Logf("final lag %d frames, stats %+v", lag, st)
	if lag > st.TargetFrames+driftSlack+1 {
		t.Errorf("lag %d frames", lag)
	}
}

func TestShortStallDrainsViaDrift(t *testing.T) {
	b := New(&fakeDec{fec: true})
	var ps []pkt
	for i := 0; i < 600; i++ {
		at := time.Duration(i) * 20 * time.Millisecond
		if i >= 100 && i < 105 { // 5-frame stall: concealed, then burst
			at = 105 * 20 * time.Millisecond
		}
		ps = append(ps, mk(uint16(i), 0, at))
	}
	rs := run(b, ps, 0, 620)
	lag := 0
	for k := len(rs) - 1; k >= 0; k-- {
		if rs[k].st == Played {
			lag = k - int(rs[k].val)
			break
		}
	}
	st := b.Stats()
	t.Logf("lag %d, %+v", lag, st)
	if lag > st.TargetFrames+driftSlack {
		t.Errorf("lag %d not drained", lag)
	}
}

func TestClockDrift(t *testing.T) {
	for _, tc := range []struct {
		name   string
		period time.Duration
	}{
		{"sender faster", 19980 * time.Microsecond},
		{"sender slower", 20020 * time.Microsecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := New(&fakeDec{fec: true})
			n := 6000 // 2 minutes
			r := rand.New(rand.NewSource(2))
			ps := stream(0, n, func(int) time.Duration { return time.Duration(r.Intn(6)) * time.Millisecond }, nil, tc.period, false)
			rs := run(b, ps, 40*time.Millisecond, n+20)
			st := b.Stats()
			t.Logf("%s: %+v", tc.name, st)
			lag := 0
			for k := len(rs) - 1; k >= 0; k-- {
				if rs[k].st == Played {
					lag = k - int(rs[k].val)
					break
				}
			}
			if lag > st.TargetFrames+driftSlack+2 {
				t.Errorf("lag %d", lag)
			}
			if st.Concealed > uint64(n/50) {
				t.Errorf("too much concealment: %d", st.Concealed)
			}
		})
	}
}

// TestEndToEndRealCodecTenPercentLoss sends speech through the real encoder at
// every quality, with FEC on as the adaptive controller sets it under loss,
// drops 10% of the packets at random, and checks that the jitter buffer
// rebuilds the lost frames from the following packet's in-band FEC.
func TestEndToEndRealCodecTenPercentLoss(t *testing.T) {
	type level struct {
		name string
		set  codec.Settings
	}
	levels := []level{
		{"low", codec.QualityLow.Settings(true, 10)},
		{"medium", codec.QualityMedium.Settings(true, 10)},
		{"high", codec.QualityHigh.Settings(true, 10)},
		{"low, hint 5", codec.QualityLow.Settings(true, 5)},
		{"medium, hint 5", codec.QualityMedium.Settings(true, 5)},
		{"v1.0.0 sender", codec.Settings{Bitrate: codec.LegacyBitrate, FEC: true, LossPct: 10, Complexity: 5}},
	}
	for _, lv := range levels {
		t.Run(lv.name, func(t *testing.T) {
			enc, err := codec.NewEncoder()
			if err != nil {
				t.Fatal(err)
			}
			if err := enc.Apply(lv.set); err != nil {
				t.Fatal(err)
			}
			dec, _ := codec.NewDecoder()
			b := New(dec)
			const n = 1000
			r := rand.New(rand.NewSource(3))
			sig := speechLike(n*FrameSamples, 5)
			pcm := make([]float32, FrameSamples)
			buf := make([]byte, codec.MaxPacketBytes)
			var ps []pkt
			dropped := make([]bool, n)
			withLBRR, lost, recoverable := 0, 0, 0
			for i := 0; i < n; i++ {
				copy(pcm, sig[i*FrameSamples:(i+1)*FrameSamples])
				m, err := enc.Encode(pcm, buf)
				if err != nil {
					t.Fatal(err)
				}
				if m != codec.PacketSize(lv.set.Bitrate) {
					t.Fatalf("packet %d is %d bytes", i, m)
				}
				if codec.HasFEC(buf[:m]) {
					withLBRR++
				}
				if r.Intn(10) == 0 && i > 2 && i < n-1 {
					dropped[i] = true
					lost++
					continue
				}
				var f byte
				if i == n-1 {
					f = FlagLast
				}
				ps = append(ps, pkt{seq: uint16(i), flags: f, arrive: time.Duration(i)*20*time.Millisecond + time.Duration(r.Intn(10))*time.Millisecond, data: append([]byte(nil), buf[:m]...)})
			}
			for i := 1; i < n-1; i++ {
				if dropped[i] && !dropped[i+1] {
					recoverable++ // the next packet is there to carry its FEC
				}
			}
			rs := run(b, ps, 60*time.Millisecond, n+30)
			st := b.Stats()
			t.Logf("%d bit/s: LBRR in %d/%d packets; lost %d (%d recoverable): recovered %d, concealed %d", lv.set.Bitrate, withLBRR, n, lost, recoverable, st.Recovered, st.Concealed)
			if st.DecodeErrors != 0 {
				t.Errorf("decode errors %d", st.DecodeErrors)
			}
			if int(st.Played+st.Recovered+st.Concealed) < n-5 {
				t.Errorf("output frames %d of %d", st.Played+st.Recovered+st.Concealed, n)
			}
			if st.Recovered < uint64(recoverable)*9/10 {
				t.Errorf("FEC recovered only %d of %d recoverable losses", st.Recovered, recoverable)
			}
			var e float64
			for _, o := range rs {
				e += float64(o.val * o.val)
			}
			if e == 0 {
				t.Error("silent output")
			}
		})
	}
}

// Without FEC (no loss reported) nothing is recovered, and the buffer conceals.
func TestRealCodecWithoutFECConceals(t *testing.T) {
	enc, _ := codec.NewEncoder() // default: medium, FEC off
	dec, _ := codec.NewDecoder()
	b := New(dec)
	const n = 400
	sig := speechLike(n*FrameSamples, 6)
	buf := make([]byte, codec.MaxPacketBytes)
	var ps []pkt
	lost := 0
	for i := 0; i < n; i++ {
		m, _ := enc.Encode(sig[i*FrameSamples:(i+1)*FrameSamples], buf)
		if i%10 == 5 {
			lost++
			continue
		}
		var f byte
		if i == n-1 {
			f = FlagLast
		}
		ps = append(ps, pkt{seq: uint16(i), flags: f, arrive: time.Duration(i) * 20 * time.Millisecond, data: append([]byte(nil), buf[:m]...)})
	}
	run(b, ps, 60*time.Millisecond, n+30)
	st := b.Stats()
	if st.Recovered != 0 || st.Concealed < uint64(lost)-2 || st.DecodeErrors != 0 {
		t.Fatalf("lost %d: %+v", lost, st)
	}
}

func TestDecodeErrorCounted(t *testing.T) {
	f := &fakeDec{fail: true}
	b := New(f)
	rs := run(b, stream(0, 10, zero, nil, 20*time.Millisecond, true), 0, 20)
	if b.Stats().DecodeErrors == 0 {
		t.Fatal("no decode errors counted")
	}
	for _, r := range rs {
		if r.st == Played {
			t.Fatal("failed decode reported as Played")
		}
	}
}

func TestFarAheadReanchors(t *testing.T) {
	b := New(&fakeDec{})
	pcm := make([]float32, FrameSamples)
	for i := 0; i < 5; i++ {
		b.Push(uint16(i), 0, []byte{0, byte(i), 0}, t0.Add(time.Duration(i)*20*time.Millisecond))
		b.Pop(pcm)
	}
	b.Push(30000, 0, []byte{0x75, 0x30, 0}, t0.Add(time.Second))
	if b.Stats().Overflows != 1 {
		t.Fatal("no overflow")
	}
}

func TestOversizedAndEmptyRejected(t *testing.T) {
	b := New(&fakeDec{})
	b.Push(0, 0, nil, t0)
	b.Push(0, 0, make([]byte, 1000), t0)
	if b.Stats().Rejected != 2 {
		t.Fatal("not rejected")
	}
}

func TestNoAllocs(t *testing.T) {
	b := New(&fakeDec{fec: true})
	pcm := make([]float32, FrameSamples)
	data := []byte{0, 0, 0}
	var seq uint16
	a := testing.AllocsPerRun(1000, func() {
		data[0], data[1] = byte(seq>>8), byte(seq)
		b.Push(seq, 0, data, t0.Add(time.Duration(seq)*20*time.Millisecond))
		seq++
		b.Pop(pcm)
	})
	if a != 0 {
		t.Fatalf("allocs/op = %v", a)
	}
}

func TestConcurrentPushPop(t *testing.T) {
	b := New(&fakeDec{fec: true})
	done := make(chan struct{})
	go func() {
		defer close(done)
		data := []byte{0, 0, 0}
		for i := 0; i < 20000; i++ {
			data[0], data[1] = byte(i>>8), byte(i)
			b.Push(uint16(i), 0, data, t0.Add(time.Duration(i)*time.Millisecond))
		}
	}()
	pcm := make([]float32, FrameSamples)
	for i := 0; i < 20000; i++ {
		b.Pop(pcm)
		_ = b.Stats()
	}
	<-done
}

func BenchmarkPushPop(b *testing.B) {
	jb := New(&fakeDec{fec: true})
	pcm := make([]float32, FrameSamples)
	data := []byte{0, 0, 0}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		data[0], data[1] = byte(i>>8), byte(i)
		jb.Push(uint16(i), 0, data, t0.Add(time.Duration(i)*20*time.Millisecond))
		jb.Pop(pcm)
	}
}
