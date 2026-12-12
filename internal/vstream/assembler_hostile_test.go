package vstream

import (
	"bytes"
	"math/rand"
	"testing"
	"time"
)

func basePkt() Packet {
	return Packet{Stream: 1, Seq: 10, Frame: 5, Frag: 0, Frags: 3, Flags: FlagKeyframe, TS: 77, Data: make([]byte, 100)}
}

func TestRejectsMalformedPackets(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(p *Packet)
	}{
		{"frags zero", func(p *Packet) { p.Frags = 0 }},
		{"frag equals frags", func(p *Packet) { p.Frag = p.Frags }},
		{"frag beyond frags", func(p *Packet) { p.Frag = 60000 }},
		{"frags above limit", func(p *Packet) { p.Frags = MaxFrags + 1 }},
		{"frags max uint16", func(p *Packet) { p.Frags, p.Frag = 65535, 65534 }},
		{"empty data", func(p *Packet) { p.Data = nil }},
		{"oversize data", func(p *Packet) { p.Data = make([]byte, MaxChunk+1) }},
		{"huge data", func(p *Packet) { p.Data = make([]byte, 1<<20) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := NewAssembler()
			p := basePkt()
			tt.mutate(&p)
			if got := a.Push(p, t0); len(got) != 0 {
				t.Fatal("delivered a frame")
			}
			st := a.Stats(t0)
			if st.Rejected != 1 || st.InFlight != 0 || st.Buffered != 0 || st.Missing != 0 {
				t.Fatalf("not rejected cleanly: %+v", st)
			}
		})
	}
}

func TestRejectsInconsistentFragments(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(p *Packet)
	}{
		{"frag count changes", func(p *Packet) { p.Frags = 4 }},
		{"keyframe flag changes", func(p *Packet) { p.Flags = 0 }},
		{"timestamp changes", func(p *Packet) { p.TS++ }},
		{"base seq inconsistent", func(p *Packet) { p.Seq += 5 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := NewAssembler()
			first := basePkt()
			a.Push(first, t0)
			second := basePkt()
			second.Frag, second.Seq = 1, 11
			tt.mutate(&second)
			a.Push(second, t0)
			st := a.Stats(t0)
			if st.Conflicts != 1 {
				t.Fatalf("conflict not detected: %+v", st)
			}
			// The legitimate rest of the frame still completes.
			second = basePkt()
			second.Frag, second.Seq = 1, 11
			a.Push(second, t0)
			last := basePkt()
			last.Frag, last.Seq = 2, 12
			got := a.Push(last, t0)
			if len(got) != 1 || len(got[0].Data) != 300 {
				t.Fatalf("frame did not complete after the conflicting packet: %d frames", len(got))
			}
		})
	}
}

func TestConflictingDuplicateFirstWins(t *testing.T) {
	a := NewAssembler()
	p := basePkt()
	p.Frags = 2
	p.Data = bytes.Repeat([]byte{1}, 50)
	a.Push(p, t0)
	evil := p
	evil.Data = bytes.Repeat([]byte{9}, 50)
	a.Push(evil, t0)
	p2 := p
	p2.Frag, p2.Seq = 1, 11
	got := a.Push(p2, t0)
	if len(got) != 1 || got[0].Data[0] != 1 {
		t.Fatal("first fragment must win")
	}
	if a.Stats(t0).Duplicates != 1 {
		t.Fatal("duplicate not counted")
	}
}

func TestMixedSizeFragmentsCompact(t *testing.T) {
	// Fragments shorter than MaxChunk in the middle are tolerated and compacted.
	a := NewAssembler()
	sizes := []int{10, MaxChunk, 1, 500}
	var want []byte
	var out []Frame
	for i, n := range sizes {
		d := bytes.Repeat([]byte{byte(i + 1)}, n)
		want = append(want, d...)
		out = a.Push(Packet{Stream: 1, Seq: uint16(i), Frame: 0, Frag: uint16(i), Frags: 4, Flags: FlagKeyframe, Data: d}, t0)
	}
	if len(out) != 1 {
		t.Fatal("not delivered")
	}
	sameBytes(t, out[0].Data, want)
}

func TestHugeSequenceJumpResyncs(t *testing.T) {
	a := NewAssembler()
	p := NewPacketizer(1)
	for _, q := range sendFrame(t, p, 2000, true, 0) {
		a.Push(q, t0)
	}
	jump := Packet{Stream: 1, Seq: 30000, Frame: 9, Frag: 0, Frags: 1, Data: []byte{1}}
	a.Push(jump, t0.Add(ms(10)))
	st := a.Stats(t0.Add(ms(10)))
	if st.Missing != 0 || !st.WaitingForKey || st.ChainBreaks != 1 {
		t.Fatalf("expected resync: %+v", st)
	}
	// Normal operation continues afterwards.
	var out []Frame
	out = a.Push(Packet{Stream: 1, Seq: 30001, Frame: 10, Frags: 1, Flags: FlagKeyframe, Data: []byte{2}}, t0.Add(ms(20)))
	if len(out) != 1 || out[0].Num != 10 {
		t.Fatalf("no delivery after resync: %v", out)
	}
}

func TestHugeFrameJumpResyncs(t *testing.T) {
	a := NewAssembler()
	a.Push(Packet{Stream: 1, Seq: 1, Frame: 1, Frags: 1, Flags: FlagKeyframe, Data: []byte{1}}, t0)
	a.Push(Packet{Stream: 1, Seq: 2, Frame: 20000, Frags: 2, Flags: 0, Data: []byte{1}}, t0)
	st := a.Stats(t0)
	if !st.WaitingForKey || st.InFlight != 0 || st.Missing != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestStaleAndFarOldPacketsDropped(t *testing.T) {
	a := NewAssembler()
	a.Push(Packet{Stream: 1, Seq: 5000, Frame: 100, Frags: 1, Flags: FlagKeyframe, Data: []byte{1}}, t0)
	a.Push(Packet{Stream: 1, Seq: 100, Frame: 100, Frags: 1, Data: []byte{1}}, t0)  // very old seq
	a.Push(Packet{Stream: 1, Seq: 4999, Frame: 50, Frags: 1, Data: []byte{1}}, t0)  // frame behind the floor
	a.Push(Packet{Stream: 1, Seq: 5000, Frame: 100, Frags: 1, Data: []byte{1}}, t0) // replay of a delivered frame
	if st := a.Stats(t0); st.Stale != 3 || st.InFlight != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestFloodStaysWithinBounds(t *testing.T) {
	tests := []struct {
		name string
		gen  func(r *rand.Rand, i int) Packet
	}{
		{"huge frames", func(r *rand.Rand, i int) Packet {
			return Packet{Stream: 1, Seq: uint16(i), Frame: uint16(i), Frags: MaxFrags, Frag: 0, Data: make([]byte, 10)}
		}},
		{"many small frames", func(r *rand.Rand, i int) Packet {
			return Packet{Stream: 1, Seq: uint16(i), Frame: uint16(i), Frags: 2, Data: make([]byte, 10)}
		}},
		{"random", func(r *rand.Rand, i int) Packet {
			frags := uint16(r.Intn(MaxFrags) + 1)
			return Packet{Stream: uint8(r.Intn(3)), Seq: uint16(r.Intn(1 << 16)), Frame: uint16(r.Intn(200)),
				Frags: frags, Frag: uint16(r.Intn(int(frags))), Flags: uint8(r.Intn(4)), TS: uint32(r.Intn(3)),
				Data: make([]byte, 1+r.Intn(MaxChunk))}
		}},
		{"sparse seq", func(r *rand.Rand, i int) Packet {
			return Packet{Stream: 1, Seq: uint16(i * 700), Frame: uint16(i), Frags: 5, Frag: 2, Data: make([]byte, 1)}
		}},
		{"far future frames", func(r *rand.Rand, i int) Packet {
			return Packet{Stream: 1, Seq: uint16(i), Frame: uint16(i * 3000), Frags: 900, Frag: 899, Data: make([]byte, 1)}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := NewAssembler()
			r := rand.New(rand.NewSource(1))
			now := t0
			for i := 0; i < 20000; i++ {
				a.Push(tt.gen(r, i), now)
				if i%50 == 0 {
					a.Poll(now)
				}
				now = now.Add(100 * time.Microsecond)
				if i%500 == 0 {
					st := a.Stats(now)
					if st.InFlight > MaxFramesInFlight || st.Buffered > MaxBuffered || st.Missing > maxMissing {
						t.Fatalf("bounds exceeded at %d: %+v", i, st)
					}
					if len(a.freeBufs) > MaxFramesInFlight || a.freeBytes > MaxBuffered {
						t.Fatalf("free list unbounded: %d bufs, %d bytes", len(a.freeBufs), a.freeBytes)
					}
				}
			}
		})
	}
}

func TestMissingSetIsBounded(t *testing.T) {
	a := NewAssembler()
	seq := uint16(0)
	for i := 0; i < 50; i++ {
		seq += 900 // a gap of ~900 each time, below the resync limit
		a.Push(Packet{Stream: 1, Seq: seq, Frame: uint16(i), Frags: 1, Data: []byte{1}}, t0)
		if m := a.Stats(t0).Missing; m > maxMissing {
			t.Fatalf("missing set grew to %d", m)
		}
	}
}

func TestOnlyKeyframeAfterIncompleteGiveUp(t *testing.T) {
	// A hostile sender never completes its frames: everything is abandoned in
	// bounded time and nothing is delivered.
	a := NewAssembler()
	now := t0
	for i := 0; i < 500; i++ {
		a.Push(Packet{Stream: 1, Seq: uint16(2 * i), Frame: uint16(i), Frags: 2, Flags: uint8(i % 2), Data: []byte{1}}, now)
		now = now.Add(10 * time.Millisecond)
		a.Poll(now)
	}
	now = now.Add(2 * time.Second)
	a.Poll(now)
	if st := a.Stats(now); st.InFlight != 0 || st.FramesOut != 0 {
		t.Fatalf("%+v", st)
	}
}
