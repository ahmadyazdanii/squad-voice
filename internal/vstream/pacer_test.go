package vstream

import (
	"bytes"
	"testing"
	"time"
)

func packets(n, size int) [][]byte {
	out := make([][]byte, n)
	for i := range out {
		out[i] = bytes.Repeat([]byte{byte(i)}, size)
	}
	return out
}

// drain runs the pacer to completion and returns the send times and payloads.
func drain(p *Pacer, now time.Time) (times []time.Time, sent [][]byte) {
	for guard := 0; guard < 1_000_000; guard++ {
		var out [][]byte
		var next time.Time
		out, next = p.Next(now, nil)
		for _, b := range out {
			times = append(times, now)
			sent = append(sent, b)
		}
		if next.IsZero() {
			return
		}
		if !next.After(now) {
			panic("pacer returned a next time that is not in the future")
		}
		now = next
	}
	panic("pacer did not drain")
}

func TestPacerRate(t *testing.T) {
	tests := []struct {
		name       string
		targetKbps int
		wantKbps   float64
	}{
		{"1.5x of 1000", 1000, 1500},
		{"1.5x of 4000", 4000, 6000},
		{"floor 500", 100, 500},
		{"floor 500 at zero", 0, 500},
		{"just above floor", 400, 600},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := NewPacer(tt.targetKbps)
			const n, size = 200, 1200
			p.Push(t0, packets(n, size)...)
			times, sent := drain(p, t0)
			if len(sent) != n {
				t.Fatalf("sent %d of %d", len(sent), n)
			}
			total := float64(n*size) * 8 / 1000 // kbit
			elapsed := times[n-1].Sub(t0).Seconds()
			ideal := total / tt.wantKbps
			// The initial burst and the last packet's debt allow a little slack.
			if elapsed < ideal*0.93 || elapsed > ideal*1.02 {
				t.Fatalf("drained in %.3fs, ideal %.3fs", elapsed, ideal)
			}
			// Never ahead of the rate: cumulative bytes <= burst + rate*t.
			rate := tt.wantKbps * 1000 / 8
			for i, ts := range times {
				allowed := p.burst() + float64(size) + rate*ts.Sub(t0).Seconds()
				if float64((i+1)*size) > allowed+1 {
					t.Fatalf("packet %d sent too early", i)
				}
			}
		})
	}
}

func TestPacerFIFOAndIntegrity(t *testing.T) {
	p := NewPacer(1000)
	in := packets(50, 700)
	p.Push(t0, in[:20]...)
	p.Push(t0.Add(ms(3)), in[20:]...)
	_, sent := drain(p, t0.Add(ms(3)))
	if len(sent) != 50 {
		t.Fatalf("sent %d", len(sent))
	}
	for i := range sent {
		if !bytes.Equal(sent[i], in[i]) {
			t.Fatalf("payload %d out of order", i)
		}
	}
}

func TestPacerEmpty(t *testing.T) {
	p := NewPacer(1000)
	out, next := p.Next(t0, nil)
	if len(out) != 0 || !next.IsZero() {
		t.Fatalf("%v %v", out, next)
	}
	if p.Len() != 0 || p.QueueDelayMs(t0) != 0 || p.QueuedBytes() != 0 {
		t.Fatal("not empty")
	}
}

func TestPacerBurstIsBounded(t *testing.T) {
	p := NewPacer(1000)
	p.Next(t0, nil)
	now := t0.Add(time.Hour) // a long idle period must not build a big bucket
	p.Push(now, packets(100, 1200)...)
	out, next := p.Next(now, nil)
	maxBytes := int(p.burst()) + 1200
	if len(out)*1200 > maxBytes || len(out) < 1 {
		t.Fatalf("burst of %d packets, limit %d bytes", len(out), maxBytes)
	}
	if !next.After(now) || next.Sub(now) > 20*time.Millisecond {
		t.Fatalf("next send in %v", next.Sub(now))
	}
}

func TestPacerNextTimeIsAccurate(t *testing.T) {
	p := NewPacer(1000) // 187.5 kB/s
	p.Push(t0, packets(40, 1000)...)
	out, next := p.Next(t0, nil)
	if len(out) == 0 {
		t.Fatal("nothing sent")
	}
	if more, _ := p.Next(next.Add(-time.Microsecond), nil); len(more) != 0 {
		t.Fatal("sent before the announced time")
	}
	if more, _ := p.Next(next, nil); len(more) == 0 {
		t.Fatal("nothing at the announced time")
	}
}

func TestPacerQueueDelay(t *testing.T) {
	p := NewPacer(1000) // 1500 kbps = 187500 B/s
	p.Push(t0, packets(100, 1875)...)
	if got := p.QueueDelayMs(t0); got < 990 || got > 1010 {
		t.Fatalf("delay %d ms, want ~1000", got)
	}
	for d := ms(10); d <= 500*time.Millisecond; d += ms(10) {
		p.Next(t0.Add(d), nil)
	}
	if got := p.QueueDelayMs(t0.Add(500 * time.Millisecond)); got < 480 || got > 520 {
		t.Fatalf("delay %d ms after half the time, want ~500", got)
	}
	drain(p, t0.Add(500*time.Millisecond))
	if p.QueueDelayMs(t0.Add(5*time.Second)) != 0 {
		t.Fatal("delay of an empty queue")
	}
}

func TestPacerFlushWhenOver500ms(t *testing.T) {
	p := NewPacer(1000) // 187500 B/s: 100 KB = 533 ms
	if f := p.Push(t0, packets(100, 1000)...); f != 0 {
		t.Fatal("empty queue cannot flush")
	}
	if p.TakeNeedKeyframe() {
		t.Fatal("no flush yet")
	}
	later := t0.Add(ms(10))
	flushed := p.Push(later, packets(5, 1000)...)
	if flushed < 90 || flushed > 100 {
		t.Fatalf("flushed %d payloads", flushed)
	}
	if p.Len() != 5 {
		t.Fatalf("queue holds %d, want only the new group", p.Len())
	}
	if !p.TakeNeedKeyframe() || p.TakeNeedKeyframe() {
		t.Fatal("keyframe flag must be set once and cleared by Take")
	}
	if p.Flushed() != uint64(flushed) {
		t.Fatal("counter")
	}
}

func TestPacerNoFlushBelow500ms(t *testing.T) {
	p := NewPacer(1000)
	p.Push(t0, packets(80, 1000)...) // 80 KB = 427 ms
	if f := p.Push(t0, packets(5, 1000)...); f != 0 {
		t.Fatalf("flushed %d below the limit", f)
	}
	if p.TakeNeedKeyframe() {
		t.Fatal("keyframe flag raised")
	}
}

func TestPacerKeepsOversizedGroupWhole(t *testing.T) {
	p := NewPacer(250) // 62.5 kB/s
	p.Push(t0, packets(150, 1000)...)
	if p.Len() != 150 || p.TakeNeedKeyframe() {
		t.Fatal("the new group must be kept even when it alone exceeds 500 ms")
	}
	_, sent := drain(p, t0)
	if len(sent) != 150 {
		t.Fatalf("sent %d", len(sent))
	}
}

func TestPacerSetTarget(t *testing.T) {
	p := NewPacer(500)
	p.Push(t0, packets(100, 1000)...)
	p.Next(t0, nil)
	p.SetTarget(2000, t0)
	times, sent := drain(p, t0)
	elapsed := times[len(times)-1].Sub(t0).Seconds()
	want := float64(len(sent)*1000) * 8 / 3_000_000
	if elapsed > want*1.1+0.01 {
		t.Fatalf("new rate not used: %.3fs vs %.3fs", elapsed, want)
	}
}

func TestPacerQueueCompaction(t *testing.T) {
	p := NewPacer(4000)
	now := t0
	for round := 0; round < 200; round++ {
		p.Push(now, packets(10, 100)...)
		now = now.Add(20 * time.Millisecond)
		p.Next(now, nil)
	}
	if cap(p.q) > 4096 {
		t.Fatalf("queue backing array grew to %d", cap(p.q))
	}
}
