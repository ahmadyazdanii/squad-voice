package ui

import (
	"image"

	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"squadvoice/internal/engine"
)

// The header of the room: the title and who is here on the left, and four
// icon buttons on the right: share, music, the host panel (the crown, host
// only) and settings.

// roomTitle is the room's name, or without one "Your room" or the host's name.
func roomTitle(snap engine.Snapshot) string {
	if snap.RoomName != "" {
		return ltr(snap.RoomName)
	}
	if snap.Hosting {
		return "Your room"
	}
	for _, u := range snap.Users {
		if u.Host {
			return ltr(u.Name) + "'s room"
		}
	}
	return "Voice room"
}

// roomStatus is the line under the title: "6 here", "6 here · hosting", or
// the reconnecting text.
func roomStatus(snap engine.Snapshot) (string, colorNRGBA) {
	if snap.Phase == engine.PhaseReconnecting {
		return "Reconnecting…", colWarn
	}
	s := strconvI(len(snap.Users)) + " here"
	switch {
	case snap.Hosting && snap.Host != nil && snap.Host.Relay != nil && snap.Host.Relay.Label != "":
		s += " · hosting on " + ltr(snap.Host.Relay.Label)
	case snap.Hosting:
		s += " · hosting"
	}
	return s, colSub
}

// hostBadge is the number on the crown: people who wait to be let in. It is 0
// for a guest.
func hostBadge(snap engine.Snapshot) int {
	if !snap.Hosting || snap.Host == nil {
		return 0
	}
	return len(snap.Host.Pending)
}

// badgeText is the badge's number; a long queue reads "9+".
func badgeText(n int) string {
	if n > 9 {
		return "9+"
	}
	return strconvI(n)
}

func (a *App) roomHeader(gtx C, snap engine.Snapshot) D {
	r := &a.room
	title := roomTitle(snap)
	status, statusCol := roomStatus(snap)
	// The glyph of an icon button sits 9 dp inside its box; the right inset puts
	// the gear's glyph on the edge of the page.
	return layout.Inset{Left: pagePad, Right: pagePad - 8, Top: 12, Bottom: 6}.Layout(gtx, func(gtx C) D {
		icons := 2*gtx.Dp(ctlSize) + gtx.Dp(4) // music and settings, and the gap after the share control
		if snap.Hosting {
			icons += gtx.Dp(ctlSize) // the crown
		}
		a.share.budget = 0
		if snap.MyShare.Active || a.share.ctl.cur > 0 || a.share.ctl.to > 0 {
			// Keep about 8 characters of the title visible: the share control gets
			// what is left, and drops its text when its full pill does not fit.
			tp := []rune(title)
			if len(tp) > 8 {
				tp = append(tp[:8], '…')
			}
			mg := gtx
			mg.Constraints = layout.Constraints{Max: image.Pt(gtx.Constraints.Max.X, gtx.Dp(60))}
			rec := op.Record(gtx.Ops)
			titleMin := a.label(mg, string(tp), 18, colText, bold, oneLine).Size.X + gtx.Dp(6) // slack for the ellipsis fit
			rec.Stop()
			a.share.budget = shareBudget(gtx.Constraints.Max.X, titleMin, gtx.Dp(6), icons)
		}
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.label(gtx, title, 18, colText, bold, oneLine) }),
					layout.Rigid(func(gtx C) D { return a.label(gtx, status, 12.5, statusCol, oneLine) }),
				)
			}),
			layout.Rigid(spx(6).Layout),
			layout.Rigid(func(gtx C) D { return a.shareControl(gtx, snap) }),
			layout.Rigid(spx(4).Layout),
			layout.Rigid(func(gtx C) D { return a.musicControl(gtx, snap) }),
			layout.Rigid(func(gtx C) D {
				if !snap.Hosting {
					return D{}
				}
				return a.hostControl(gtx, snap)
			}),
			layout.Rigid(func(gtx C) D {
				return a.withUpdateDot(gtx, ctlSize, a.updateReady(), func(gtx C) D { return a.iconButton(gtx, &r.set, icSettings, colSub, ctlSize) })
			}),
		)
	})
}

// hostControl is the crown button that opens the host panel. An amber badge
// counts the people who wait to be let in.
func (a *App) hostControl(gtx C, snap engine.Snapshot) D {
	r := &a.room
	size := gtx.Dp(ctlSize)
	pend := a.badge(snap)
	hover := r.crown.Hovered()
	return r.crown.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		col := colSub
		if hover {
			col = colText
			rrect2(gtx, image.Rect(0, 0, size, size), gtx.Dp(8), colPanel2)
		}
		in := size * 5 / 9
		st := op.Offset(image.Pt((size-in)/2, (size-in)/2)).Push(gtx.Ops)
		a.icon(gtx, icCrown, unit.Dp(float32(in)/gtx.Metric.PxPerDp), col)
		st.Pop()
		if pend > 0 {
			a.countBadge(gtx, size, pend)
		}
		return D{Size: image.Pt(size, size)}
	})
}

// countBadge draws the amber count at the top right of a size x size button.
func (a *App) countBadge(gtx C, size, n int) {
	h := gtx.Dp(16)
	rec := op.Record(gtx.Ops)
	d := layout.Inset{Left: 4, Right: 4}.Layout(gtx, func(gtx C) D {
		return a.label(gtx, badgeText(n), 10.5, rgb(0x1a1204), bold, oneLine)
	})
	call := rec.Stop()
	w := max(h, d.Size.X)
	x, y := size-w-gtx.Dp(1), gtx.Dp(1)
	ring := gtx.Dp(2)
	st := op.Offset(image.Pt(x-ring, y-ring)).Push(gtx.Ops)
	rrect(gtx, image.Pt(w+2*ring, h+2*ring), (h+2*ring)/2, colBg)
	st.Pop()
	st = op.Offset(image.Pt(x, y)).Push(gtx.Ops)
	rrect(gtx, image.Pt(w, h), h/2, colWarn)
	st2 := op.Offset(image.Pt((w-d.Size.X)/2, (h-d.Size.Y)/2)).Push(gtx.Ops)
	call.Add(gtx.Ops)
	st2.Pop()
	st.Pop()
}
