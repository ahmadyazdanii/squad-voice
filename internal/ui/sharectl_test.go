package ui

import (
	"image"
	"testing"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

func TestPillCompact(t *testing.T) {
	for _, c := range []struct {
		full, budget int
		want         bool
	}{
		{120, 0, false},   // no limit (guest header)
		{120, 200, false}, // fits
		{120, 120, false}, // exactly fits
		{120, 119, true},  // one px short
		{120, 40, true},
	} {
		if got := pillCompact(c.full, c.budget); got != c.want {
			t.Errorf("pillCompact(%d,%d)=%v, want %v", c.full, c.budget, got, c.want)
		}
	}
	if b := shareBudget(300, 80, 6, 160); b != 54 {
		t.Errorf("shareBudget=%d, want 54", b)
	}
}

// At the narrowest window the host's pill must leave the title 8 characters.
func TestHeaderNarrowHostKeepsTitle(t *testing.T) {
	a := newShotApp(&fakeBackend{snap: sharingSnap(true, false)})
	a.share.ctl = morph{init: true, cur: 1, from: 1, to: 1}
	var ops op.Ops
	gtx := layout.Context{
		Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1.5, PxPerSp: 1.5},
		Constraints: layout.Exact(image.Pt(340*3/2, 560*3/2)),
	}
	a.Layout(gtx)
	if a.share.budget <= 0 {
		t.Fatalf("budget not set: %d", a.share.budget)
	}
	if a.share.txt.cur != 0 {
		t.Errorf("pill should be compact at 340dp with the host's four buttons, txt=%v", a.share.txt.cur)
	}
}
