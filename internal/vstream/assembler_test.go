package vstream

import (
	"bytes"
	"reflect"
	"testing"
	"time"
)

// got is a delivered frame with its own copy of the data.
type got struct {
	num  uint16
	key  bool
	data []byte
}

func collect(dst []got, frames []Frame) []got {
	for _, f := range frames {
		dst = append(dst, got{f.Num, f.Key, bytes.Clone(f.Data)})
	}
	return dst
}

func nums(g []got) []uint16 {
	var n []uint16
	for _, f := range g {
		n = append(n, f.num)
	}
	return n
}

func TestAssembleBasic(t *testing.T) {
	tests := []struct {
		name  string
		sizes []int
		order func(n int) []int // permutation of packet indexes
		dup   bool
	}{
		{"single packets", []int{10, 20, 30}, identity, false},
		{"multi fragment", []int{5000, 3000, 1100, 1101}, identity, false},
		{"reversed", []int{5000, 3000}, reverse, false},
		{"duplicates", []int{5000, 2200}, identity, true},
		{"large keyframe", []int{MaxFrameBytes, 100}, identity, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, a := NewPacketizer(1), NewAssembler()
			var pkts []Packet
			var want [][]byte
			for i, sz := range tt.sizes {
				pk := sendFrame(t, p, sz, i == 0, uint32(i))
				want = append(want, payload(i, sz))
				pkts = append(pkts, pk...)
			}
			var out []got
			now := t0
			for _, i := range tt.order(len(pkts)) {
				out = collect(out, a.Push(pkts[i], now))
				if tt.dup {
					out = collect(out, a.Push(pkts[i], now))
				}
				now = now.Add(time.Millisecond)
			}
			if tt.name == "reversed" {
				// A reversed stream is only usable if the first frame is complete
				// before its successors; without NACK repair nothing may come out
				// out of order.
				for i := 1; i < len(out); i++ {
					if out[i].num != out[i-1].num+1 {
						t.Fatalf("out of order delivery: %v", nums(out))
					}
				}
				return
			}
			if len(out) != len(tt.sizes) {
				t.Fatalf("delivered %d frames, want %d", len(out), len(tt.sizes))
			}
			for i, f := range out {
				if int(f.num) != i || f.key != (i == 0) {
					t.Fatalf("frame %d: num %d key %v", i, f.num, f.key)
				}
				sameBytes(t, f.data, want[i])
			}
		})
	}
}

func identity(n int) []int {
	s := make([]int, n)
	for i := range s {
		s[i] = i
	}
	return s
}

func reverse(n int) []int {
	s := identity(n)
	for i, j := 0, n-1; i < j; i, j = i+1, j-1 {
		s[i], s[j] = s[j], s[i]
	}
	return s
}

func TestFrameDataValidUntilNextCall(t *testing.T) {
	p, a := NewPacketizer(0), NewAssembler()
	var frames []Frame
	for i := 0; i < 3; i++ {
		for _, q := range sendFrame(t, p, 4000, i == 0, 0) {
			frames = append(frames[:0], a.Push(q, t0)...)
		}
	}
	if len(frames) != 1 || len(frames[0].Data) != 4000 {
		t.Fatal("last frame not delivered")
	}
}

func TestWrapAround(t *testing.T) {
	tests := []struct {
		name       string
		seq, frame uint16
	}{
		{"seq wraps", 65520, 100},
		{"frame wraps", 100, 65530},
		{"both wrap", 65530, 65534},
		{"at zero", 0, 0},
		{"at max", 65535, 65535},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, a := NewPacketizer(4), NewAssembler()
			p.seq, p.frame = tt.seq, tt.frame
			var out []got
			now := t0
			for i := 0; i < 40; i++ {
				for _, q := range sendFrame(t, p, 1500+i*50, i%10 == 0, uint32(i)) {
					out = collect(out, a.Push(q, now))
					now = now.Add(time.Millisecond)
				}
			}
			if len(out) != 40 {
				t.Fatalf("delivered %d of 40 frames", len(out))
			}
			for i, f := range out {
				if f.num != tt.frame+uint16(i) {
					t.Fatalf("frame %d has number %d", i, f.num)
				}
			}
			if s := a.Stats(now); s.PacketsLost != 0 || s.Missing != 0 {
				t.Fatalf("unexpected loss tracking: %+v", s)
			}
		})
	}
}

func TestWrapAroundWithLossAndRepair(t *testing.T) {
	p, a := NewPacketizer(4), NewAssembler()
	p.seq, p.frame = 65530, 65533
	now := t0
	var out []got
	var lost []Packet
	for i := 0; i < 10; i++ {
		for j, q := range sendFrame(t, p, 3000, i == 0, uint32(i*33)) {
			if i == 3 && j == 1 { // drop one packet right around the wrap
				lost = append(lost, q)
				continue
			}
			out = collect(out, a.Push(q, now))
			now = now.Add(time.Millisecond)
		}
	}
	fb := a.Poll(now.Add(10 * time.Millisecond))
	if len(fb.Nacks) != 1 || fb.Nacks[0] != lost[0].Seq {
		t.Fatalf("nacks %v, want [%d]", fb.Nacks, lost[0].Seq)
	}
	retr := p.Retransmit(nil, fb.Nacks)
	out = collect(out, a.Push(retr[0], now.Add(20*time.Millisecond)))
	if len(out) != 10 {
		t.Fatalf("delivered %d frames after repair, want 10: %v", len(out), nums(out))
	}
}

func TestNackSchedule(t *testing.T) {
	tests := []struct {
		name         string
		rtt          time.Duration
		renackAt     time.Duration // after the first NACK
		giveUpAt     time.Duration // after the gap was noticed
		firstNackAt  time.Duration
		wantKeyAfter bool
	}{
		{"default floor", 20 * time.Millisecond, 40 * time.Millisecond, 150 * time.Millisecond, NackGrace, true},
		{"rtt 50", 50 * time.Millisecond, 75 * time.Millisecond, 150 * time.Millisecond, NackGrace, true},
		{"rtt 100", 100 * time.Millisecond, 150 * time.Millisecond, 300 * time.Millisecond, NackGrace, true},
		{"rtt 300", 300 * time.Millisecond, 450 * time.Millisecond, 900 * time.Millisecond, NackGrace, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, a := NewPacketizer(0), NewAssembler()
			a.SetRTT(tt.rtt)
			ts := uint32(t0.UnixMilli())
			pk := sendFrame(t, p, 1, true, ts)
			pk2 := sendFrame(t, p, MaxChunk*3, false, ts) // seqs 1..3, drop seq 2
			a.Push(pk[0], t0)
			a.Push(pk2[0], t0)
			a.Push(pk2[2], t0)
			if fb := a.Poll(t0); len(fb.Nacks) != 0 {
				t.Fatal("NACK inside the reorder grace period")
			}
			if fb := a.Poll(t0.Add(NackGrace - time.Microsecond)); len(fb.Nacks) != 0 {
				t.Fatal("NACK before grace expiry")
			}
			fb := a.Poll(t0.Add(tt.firstNackAt))
			if !reflect.DeepEqual(fb.Nacks, []uint16{2}) {
				t.Fatalf("first NACK %v", fb.Nacks)
			}
			first := t0.Add(tt.firstNackAt)
			if fb := a.Poll(first.Add(tt.renackAt - time.Millisecond)); len(fb.Nacks) != 0 {
				t.Fatalf("early re-NACK %v", fb.Nacks)
			}
			fb = a.Poll(first.Add(tt.renackAt))
			if !reflect.DeepEqual(fb.Nacks, []uint16{2}) {
				t.Fatalf("re-NACK %v", fb.Nacks)
			}
			if fb := a.Poll(first.Add(tt.renackAt + time.Millisecond)); len(fb.Nacks) != 0 {
				t.Fatal("third NACK")
			}
			if fb := a.Poll(t0.Add(tt.giveUpAt - time.Millisecond)); len(fb.GaveUp) != 0 || a.Stats(t0).PacketsLost != 0 {
				t.Fatal("gave up too early")
			}
			fb = a.Poll(t0.Add(tt.giveUpAt))
			st := a.Stats(t0.Add(tt.giveUpAt))
			if st.PacketsLost != 1 || st.Missing != 0 || !st.WaitingForKey {
				t.Fatalf("not given up: %+v", st)
			}
			if !reflect.DeepEqual(fb.GaveUp, []uint16{1}) {
				t.Fatalf("GaveUp %v, want frame 1", fb.GaveUp)
			}
			if !fb.KeyframeRequest {
				t.Fatal("keyframe request missing after give up")
			}
		})
	}
}

func TestRepairBeforeDeadline(t *testing.T) {
	p, a := NewPacketizer(0), NewAssembler()
	a.SetRTT(40 * time.Millisecond)
	ts := uint32(t0.UnixMilli())
	pk := sendFrame(t, p, 1, true, ts)
	pk2 := sendFrame(t, p, MaxChunk*3, false, ts)
	var out []got
	out = collect(out, a.Push(pk[0], t0))
	out = collect(out, a.Push(pk2[0], t0))
	out = collect(out, a.Push(pk2[2], t0))
	fb := a.Poll(t0.Add(ms(6)))
	if len(fb.Nacks) != 1 {
		t.Fatalf("nacks %v", fb.Nacks)
	}
	r := p.Retransmit(nil, fb.Nacks)
	out = collect(out, a.Push(r[0], t0.Add(ms(40))))
	if !reflect.DeepEqual(nums(out), []uint16{0, 1}) {
		t.Fatalf("delivered %v", nums(out))
	}
	sameBytes(t, out[1].data, payload(1, MaxChunk*3))
	if st := a.Stats(t0.Add(ms(40))); st.Repaired != 1 || st.PacketsLost != 0 || st.WaitingForKey {
		t.Fatalf("%+v", st)
	}
	if fb := a.Poll(t0.Add(ms(500))); len(fb.Nacks) != 0 || fb.KeyframeRequest || len(fb.GaveUp) != 0 {
		t.Fatalf("clean state expected, got %+v", fb)
	}
}

func TestReorderWithinGraceNeedsNoNack(t *testing.T) {
	p, a := NewPacketizer(0), NewAssembler()
	pk := sendFrame(t, p, MaxChunk*4, true, 0)
	var out []got
	for _, i := range []int{0, 2, 1, 3} {
		out = collect(out, a.Push(pk[i], t0.Add(time.Duration(i)*time.Millisecond)))
	}
	if len(out) != 1 {
		t.Fatal("frame not delivered")
	}
	fb := a.Poll(t0.Add(ms(20)))
	if len(fb.Nacks) != 0 {
		t.Fatalf("spurious NACK %v", fb.Nacks)
	}
	if st := a.Stats(t0.Add(ms(20))); st.Repaired != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestNackLimit(t *testing.T) {
	p, a := NewPacketizer(0), NewAssembler()
	pk := sendFrame(t, p, 1, true, 0)
	a.Push(pk[0], t0)
	big := sendFrame(t, p, MaxChunk*200, false, 33)
	a.Push(big[199], t0) // 199 packets missing
	first := append([]uint16(nil), a.Poll(t0.Add(ms(10))).Nacks...)
	if len(first) != MaxNacks {
		t.Fatalf("got %d NACKs, want %d", len(first), MaxNacks)
	}
	fb2 := a.Poll(t0.Add(ms(11)))
	if len(fb2.Nacks) != MaxNacks || fb2.Nacks[0] != first[len(first)-1]+1 {
		t.Fatalf("next batch should continue with fresh seqs: %v", fb2.Nacks[:3])
	}
}

func TestChainCutUntilKeyframe(t *testing.T) {
	p, a := NewPacketizer(0), NewAssembler()
	now := t0
	var out []got
	push := func(pk []Packet, skip int) {
		for i, q := range pk {
			if i == skip {
				continue
			}
			out = collect(out, a.Push(q, now))
			now = now.Add(time.Millisecond)
		}
	}
	push(sendFrame(t, p, 3000, true, 0), -1)   // frame 0 key
	push(sendFrame(t, p, 3000, false, 33), -1) // frame 1
	push(sendFrame(t, p, 3000, false, 66), 1)  // frame 2 loses a packet
	push(sendFrame(t, p, 3000, false, 99), -1) // frame 3 complete but unusable
	push(sendFrame(t, p, 3000, false, 99), -1) // frame 4
	if !reflect.DeepEqual(nums(out), []uint16{0, 1}) {
		t.Fatalf("delivered %v before give up", nums(out))
	}
	fb := a.Poll(now.Add(a.giveUpDelay() + ms(1)))
	if !fb.KeyframeRequest {
		t.Fatal("no keyframe request")
	}
	if !reflect.DeepEqual(fb.GaveUp, []uint16{2}) {
		t.Fatalf("gave up %v", fb.GaveUp)
	}
	if st := a.Stats(now); st.InFlight != 0 {
		t.Fatalf("frames left in flight: %d", st.InFlight)
	}
	now = now.Add(time.Second)
	push(sendFrame(t, p, 3000, false, 132), -1) // frame 5 delta: dropped
	push(sendFrame(t, p, 3000, true, 165), -1)  // frame 6 key: delivered
	push(sendFrame(t, p, 3000, false, 198), -1) // frame 7 delta ok again
	if !reflect.DeepEqual(nums(out), []uint16{0, 1, 6, 7}) {
		t.Fatalf("delivered %v", nums(out))
	}
	if st := a.Stats(now); st.WaitingForKey || st.ChainBreaks != 1 {
		t.Fatalf("%+v", st)
	}
}

func TestKeyframeRequestRateLimit(t *testing.T) {
	a := NewAssembler()
	if !a.Poll(t0).KeyframeRequest {
		t.Fatal("a fresh assembler waits for a keyframe and must ask")
	}
	for _, d := range []time.Duration{ms(1), ms(250), ms(499)} {
		if a.Poll(t0.Add(d)).KeyframeRequest {
			t.Fatalf("request after %v violates the 500 ms limit", d)
		}
	}
	if !a.Poll(t0.Add(ms(500))).KeyframeRequest {
		t.Fatal("request after 500 ms expected")
	}
	if a.Poll(t0.Add(ms(900))).KeyframeRequest {
		t.Fatal("second request too early")
	}
	if !a.Poll(t0.Add(ms(1000))).KeyframeRequest {
		t.Fatal("third request missing")
	}
}

func TestNoKeyframeRequestWhileKeyframeArrives(t *testing.T) {
	p, a := NewPacketizer(0), NewAssembler()
	a.Poll(t0)
	pk := sendFrame(t, p, MaxChunk*30, true, 0)
	for _, q := range pk[:10] {
		a.Push(q, t0.Add(ms(400)))
	}
	if a.Poll(t0.Add(ms(600))).KeyframeRequest {
		t.Fatal("keyframe is on its way, no new request needed")
	}
	for _, q := range pk[10:] {
		a.Push(q, t0.Add(ms(650)))
	}
	if a.Stats(t0.Add(ms(650))).WaitingForKey {
		t.Fatal("keyframe should have been delivered")
	}
}

func TestStartMidStreamWaitsForKeyframe(t *testing.T) {
	p, a := NewPacketizer(0), NewAssembler()
	var out []got
	sendFrame(t, p, 100, true, 0)
	for i := 1; i < 5; i++ {
		for _, q := range sendFrame(t, p, 2500, false, uint32(i)) {
			out = collect(out, a.Push(q, t0))
		}
	}
	if len(out) != 0 {
		t.Fatalf("delta frames delivered without keyframe: %v", nums(out))
	}
	for _, q := range sendFrame(t, p, 2500, true, 5) {
		out = collect(out, a.Push(q, t0))
	}
	if !reflect.DeepEqual(nums(out), []uint16{5}) {
		t.Fatalf("delivered %v", nums(out))
	}
}

func TestEpochChange(t *testing.T) {
	a := NewAssembler()
	p1 := NewPacketizer(5)
	var out []got
	for _, q := range sendFrame(t, p1, 3000, true, 0) {
		out = collect(out, a.Push(q, t0))
	}
	// A gap leaves state behind.
	sendFrame(t, p1, 3000, false, 1)
	for _, q := range sendFrame(t, p1, 3000, false, 2)[1:] {
		a.Push(q, t0)
	}
	if a.Stats(t0).Missing == 0 {
		t.Fatal("test setup: expected missing packets")
	}
	p2 := NewPacketizer(6)
	p2.seq, p2.frame = 4000, 9000
	delta := sendFrame(t, p2, 2000, false, 10)
	for _, q := range delta {
		out = collect(out, a.Push(q, t0.Add(ms(50))))
	}
	st := a.Stats(t0.Add(ms(50)))
	if st.Epoch != 6 || st.Missing != 0 || !st.WaitingForKey {
		t.Fatalf("epoch change did not reset: %+v", st)
	}
	if len(out) != 1 {
		t.Fatalf("delta frame of the new epoch must not be delivered: %v", nums(out))
	}
	for _, q := range sendFrame(t, p2, 2000, true, 20) {
		out = collect(out, a.Push(q, t0.Add(ms(60))))
	}
	if len(out) != 2 || !out[1].key || out[1].num != 9001 {
		t.Fatalf("keyframe of new epoch not delivered: %v", nums(out))
	}
	// Late packets of the old epoch are ignored.
	p1.seq, p1.frame = 100, 100
	for _, q := range sendFrame(t, p1, 100, true, 0) {
		if len(a.Push(q, t0.Add(ms(70)))) != 0 {
			t.Fatal("old epoch packet accepted")
		}
	}
	if a.Epoch() != 6 {
		t.Fatal("epoch flipped back")
	}
}

func TestEpochSwitchAfterSilence(t *testing.T) {
	a := NewAssembler()
	for _, q := range sendFrame(t, NewPacketizer(100), 100, true, 0) {
		a.Push(q, t0)
	}
	// Epoch 20 is "behind" 100 but the sender has been silent: accept (restart).
	var out []got
	for _, q := range sendFrame(t, NewPacketizer(20), 100, true, 0) {
		out = collect(out, a.Push(q, t0.Add(4*time.Second)))
	}
	if len(out) != 1 || a.Epoch() != 20 {
		t.Fatal("restarted stream not accepted after silence")
	}
}

func TestStats(t *testing.T) {
	p, a := NewPacketizer(0), NewAssembler()
	now := t0
	// 3 s at 20 fps, 5 packets per frame, ~5500 B per frame, one lost packet per 10 frames.
	for i := 0; i < 60; i++ {
		for j, q := range sendFrame(t, p, 5500, i == 0, uint32(now.UnixMilli())) {
			if i%10 == 3 && j == 2 {
				continue
			}
			a.Push(q, now)
		}
		now = now.Add(50 * time.Millisecond)
		a.Poll(now)
	}
	st := a.Stats(now)
	// 6 lost of 300 -> 2%
	if st.LossPct != 2 {
		t.Errorf("loss %d%%, want 2%%", st.LossPct)
	}
	// 270 delivered... frames after a give-up are dropped until a keyframe, so only check bounds.
	wantKbps := (5500 * 8 * 20 / 1000)
	if st.RecvKbps < wantKbps*80/100 || st.RecvKbps > wantKbps*105/100 {
		t.Errorf("recv %d kbps, want ~%d", st.RecvKbps, wantKbps)
	}
	if st.JitterMs != 0 {
		t.Errorf("jitter %v on a perfectly regular stream", st.JitterMs)
	}
}

func TestStatsCleanStream(t *testing.T) {
	p, a := NewPacketizer(0), NewAssembler()
	now := t0
	for i := 0; i < 90; i++ {
		for _, q := range sendFrame(t, p, 5500, i%30 == 0, uint32(now.UnixMilli()-40)) {
			a.Push(q, now)
		}
		now = now.Add(time.Second / 30)
	}
	st := a.Stats(now)
	if st.LossPct != 0 {
		t.Errorf("loss %d", st.LossPct)
	}
	if st.FPS < 28 || st.FPS > 32 {
		t.Errorf("fps %.1f", st.FPS)
	}
	if st.LatencyMs != 0 {
		t.Errorf("latency %d on a constant delay stream", st.LatencyMs)
	}
	if st.FramesOut != 90 || st.Keyframes != 3 {
		t.Errorf("%+v", st)
	}
	// A delayed frame shows up in the latency estimate.
	for _, q := range sendFrame(t, p, 5500, false, uint32(now.UnixMilli()-40-120)) {
		a.Push(q, now)
	}
	if got := a.Stats(now).LatencyMs; got < 115 || got > 125 {
		t.Errorf("latency %d, want ~120", got)
	}
}

func TestLossUnknownWithFewPackets(t *testing.T) {
	a := NewAssembler()
	if a.Stats(t0).LossPct != LossUnknown {
		t.Fatal("loss must be unknown without samples")
	}
}

func TestResetKeepsWorking(t *testing.T) {
	p, a := NewPacketizer(0), NewAssembler()
	for _, q := range sendFrame(t, p, 3000, true, 0) {
		a.Push(q, t0)
	}
	a.Reset()
	if st := a.Stats(t0); !st.WaitingForKey || st.InFlight != 0 || st.Buffered != 0 {
		t.Fatalf("%+v", st)
	}
	var out []got
	for _, q := range sendFrame(t, p, 3000, true, 0) {
		out = collect(out, a.Push(q, t0))
	}
	if len(out) != 1 {
		t.Fatal("no delivery after Reset")
	}
}
