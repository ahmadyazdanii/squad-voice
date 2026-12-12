package music

import (
	"slices"
	"testing"
	"time"
)

func ms(n int) int64 { return int64(time.Duration(n) * time.Millisecond) }

func TestGapsAskTwiceThenGiveUp(t *testing.T) {
	var g gaps
	g.see(10, 0)
	g.see(11, ms(20))
	g.see(14, ms(40)) // 12 and 13 are missing
	buf := make([]uint16, 0, 8)
	if got := g.due(buf, ms(41)); len(got) != 0 {
		t.Fatalf("asked before the reorder grace: %v", got)
	}
	got := slices.Clone(g.due(buf[:0], ms(60)))
	slices.Sort(got)
	if !slices.Equal(got, []uint16{12, 13}) {
		t.Fatalf("first ask %v", got)
	}
	if got := g.due(buf[:0], ms(100)); len(got) != 0 {
		t.Fatalf("asked again too soon: %v", got)
	}
	g.see(12, ms(110)) // repaired
	got = g.due(buf[:0], ms(160))
	if !slices.Equal(got, []uint16{13}) {
		t.Fatalf("second ask %v", got)
	}
	if got := g.due(buf[:0], ms(400)); len(got) != 0 || g.pending() != 0 {
		t.Fatalf("asked a third time: %v pending %d", got, g.pending())
	}
}

func TestGapsRestartIsNotLoss(t *testing.T) {
	var g gaps
	g.see(5, 0)
	g.see(5+maxGap+10, ms(10)) // the sequence restarted
	if g.pending() != 0 {
		t.Fatal("a restart was treated as loss")
	}
	g.see(5+maxGap+10, ms(20)) // a duplicate changes nothing
	g.see(uint16(5+maxGap+9), ms(30))
	if g.pending() != 0 {
		t.Fatal("pending")
	}
	// Wrap-around of the 16-bit sequence.
	g = gaps{}
	g.see(65534, 0)
	g.see(2, ms(5)) // 65535, 0, 1 missing
	if got := g.due(make([]uint16, 0, 8), ms(30)); len(got) != 3 {
		t.Fatalf("wrap: %v", got)
	}
}

func TestGapsBoundedAndNoAlloc(t *testing.T) {
	var g gaps
	g.see(0, 0)
	g.see(maxGap, ms(1))
	g.see(2*maxGap, ms(2))
	if g.pending() > maxMissing {
		t.Fatal("unbounded")
	}
	buf := make([]uint16, 0, 4)
	if got := g.due(buf, ms(100)); len(got) != 4 {
		t.Fatalf("cap not respected: %d", len(got))
	}
	if a := testing.AllocsPerRun(50, func() { g.due(buf[:0], ms(200)) }); a != 0 {
		t.Fatalf("%v allocs", a)
	}
}
