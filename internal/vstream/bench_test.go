package vstream

import (
	"testing"
	"time"
)

func BenchmarkPacketize(b *testing.B) {
	p := NewPacketizer(1)
	au := payload(1, 20000)
	dst := make([]Packet, 0, 32)
	b.SetBytes(int64(len(au)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		dst, _ = p.Packetize(dst[:0], au, i%60 == 0, uint32(i))
	}
}

func BenchmarkRetransmit(b *testing.B) {
	p := NewPacketizer(1)
	for i := 0; i < 100; i++ {
		p.Packetize(nil, payload(i, 5000), false, 0)
	}
	seqs := []uint16{10, 20, 30, 40}
	var dst []Packet
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		dst = p.Retransmit(dst[:0], seqs)
	}
}

// BenchmarkAssembler replays pre-built 19 packet frames with rewritten
// sequence and frame numbers; one iteration is one delivered frame.
func BenchmarkAssembler(b *testing.B) {
	p := NewPacketizer(1)
	var pkts []Packet
	const frames = 64
	for i := 0; i < frames; i++ {
		pk, _ := p.Packetize(nil, payload(i, 20000), i == 0, 0)
		pkts = append(pkts, pk...)
	}
	a := NewAssembler()
	now := t0
	var bytes int64
	for _, q := range pkts {
		bytes += int64(len(q.Data))
	}
	b.SetBytes(bytes / frames)
	b.ReportAllocs()
	b.ResetTimer()
	var seq, frame uint16
	for i := 0; i < b.N; i++ { // one iteration is one frame of 19 packets
		for j := 0; j < 19 && j < len(pkts); j++ {
			q := pkts[(i%frames)*19+j]
			q.Seq, q.Frame = seq, frame
			q.Flags = 0
			if i == 0 {
				q.Flags = FlagKeyframe
			}
			a.Push(q, now)
			seq++
		}
		frame++
		now = now.Add(33 * time.Millisecond)
	}
}

func BenchmarkAssemblerReordered(b *testing.B) {
	p := NewPacketizer(1)
	pk, _ := p.Packetize(nil, payload(1, 20000), true, 0)
	a := NewAssembler()
	order := []int{1, 0, 3, 2, 5, 4, 7, 6, 9, 8, 11, 10, 13, 12, 15, 14, 17, 16, 18}
	now := t0
	b.ReportAllocs()
	var seq, frame uint16
	for i := 0; i < b.N; i++ {
		for _, j := range order {
			q := pk[j]
			q.Seq, q.Frame = seq+uint16(j), frame
			a.Push(q, now)
		}
		seq += uint16(len(pk))
		frame++
		now = now.Add(33 * time.Millisecond)
		a.Poll(now)
	}
}

func BenchmarkPacer(b *testing.B) {
	p := NewPacer(4000)
	payloads := packets(19, 1100)
	var dst [][]byte
	now := t0
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		p.Push(now, payloads...)
		now = now.Add(33 * time.Millisecond)
		dst, _ = p.Next(now, dst[:0])
	}
}

func BenchmarkRateControllerUpdate(b *testing.B) {
	rc := New(PresetAuto, 1920, 1080)
	now := t0
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		rc.Update(goodLink, now)
		now = now.Add(500 * time.Millisecond)
	}
}

func TestSteadyStateAllocations(t *testing.T) {
	p := NewPacketizer(1)
	au := payload(1, 20000)
	dst := make([]Packet, 0, 32)
	for i := 0; i < 2000; i++ { // warm the history buffers
		dst, _ = p.Packetize(dst[:0], au, false, 0)
	}
	if n := testing.AllocsPerRun(100, func() { dst, _ = p.Packetize(dst[:0], au, false, 0) }); n != 0 {
		t.Errorf("Packetize allocates %.0f per frame", n)
	}

	a := NewAssembler()
	pk, _ := NewPacketizer(1).Packetize(nil, au, true, 0)
	var seq, frame uint16
	now := t0
	run := func() {
		for _, q := range pk {
			q.Seq, q.Frame = seq+q.Seq, frame
			if frame != 0 {
				q.Flags = 0
			}
			a.Push(q, now)
		}
		seq += uint16(len(pk))
		frame++
		now = now.Add(33 * time.Millisecond)
		a.Poll(now)
	}
	for i := 0; i < 50; i++ {
		run()
	}
	if n := testing.AllocsPerRun(100, run); n != 0 {
		t.Errorf("Assembler allocates %.0f per frame", n)
	}
	if st := a.Stats(now); st.FramesOut < 100 {
		t.Fatalf("steady state test did not deliver frames: %+v", st)
	}

	pc := NewPacer(4000)
	payloads := packets(19, 1100)
	var out [][]byte
	pnow := t0
	step := func() {
		pc.Push(pnow, payloads...)
		pnow = pnow.Add(33 * time.Millisecond)
		out, _ = pc.Next(pnow, out[:0])
	}
	for i := 0; i < 50; i++ {
		step()
	}
	if n := testing.AllocsPerRun(100, step); n != 0 {
		t.Errorf("Pacer allocates %.0f per frame", n)
	}
}
