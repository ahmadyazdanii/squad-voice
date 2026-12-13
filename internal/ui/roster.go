package ui

import (
	"image"
	"strings"
	"time"

	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/widget"

	"squadvoice/internal/engine"
)

// The member list of the room: plain rows, one per person. Clicking another
// person's row opens their sheet (usersheet.go).

const (
	rowH      = 50 // dp, the height of a row
	rowAvatar = 34 // dp
	rowBleed  = 8  // dp, how far the hover tint reaches past the text edge
)

// userRow is the state of the widgets that belong to one person.
type userRow struct {
	click widget.Clickable // the roster row
	watch widget.Clickable // the LIVE / PAUSED chip of the row
	vol   widget.Float     // the volume slider of the sheet
	acts  [numUserActs]widget.Clickable

	confirm      bool
	confirmUntil time.Time
}

// userRowOf returns the widgets of a person, created on first use.
func (r *roomState) userRowOf(id uint8) *userRow {
	row := r.users[id]
	if row == nil {
		row = &userRow{}
		r.users[id] = row
	}
	return row
}

// rosterRows returns the rows of the member list, and handles their clicks.
func (a *App) rosterRows(gtx C, snap engine.Snapshot) []W {
	r := &a.room
	var items []W
	for _, u := range snap.Users {
		u := u
		row := r.userRowOf(u.ID)
		if u.Self {
			// Your own roster flags can lag behind the share itself.
			u.Sharing = u.Sharing || snap.MyShare.Active
			u.SharePaused = snap.MyShare.Active && snap.MyShare.Paused || (!snap.MyShare.Active && u.SharePaused)
		} else {
			if row.watch.Clicked(gtx) && u.Sharing {
				a.toggleWatch(u.ID, u.Name, u.Viewing)
			}
			if row.click.Clicked(gtx) {
				a.openUserSheet(u.ID)
			}
		}
		items = append(items, func(gtx C) D { return a.rosterRow(gtx, snap, u, row) })
	}
	if len(snap.Users) == 1 && snap.Hosting {
		items = append(items, func(gtx C) D {
			return layout.Inset{Top: 18, Left: 10, Right: 10}.Layout(gtx, func(gtx C) D {
				return a.label(gtx, "You are the only one here. Tap the crown above and create an invite to bring a friend in.", 13.5, colSub, center)
			})
		})
	}
	return items
}

// rosterRow is one person: avatar, name and what they do, and the signs on the right.
func (a *App) rosterRow(gtx C, snap engine.Snapshot, u engine.UserView, row *userRow) D {
	// The hover tint reaches a little past the text column on both sides, so that
	// the avatars line up with the title of the header.
	bleed := gtx.Dp(rowBleed)
	gtx.Constraints.Max.X += 2 * bleed
	defer op.Offset(image.Pt(-bleed, 0)).Push(gtx.Ops).Pop()
	content := func(gtx C) D {
		hover := !u.Self && row.click.Hovered()
		bg := colBg
		if hover {
			bg = colPanel
		}
		m := op.Record(gtx.Ops)
		dims := layout.Inset{Left: rowBleed, Right: rowBleed, Top: (rowH - rowAvatar) / 2, Bottom: (rowH - rowAvatar) / 2}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.avatarOn(gtx, u.Name, rowAvatar, u.Speaking && !u.LocalMuted, bg) }),
				layout.Rigid(spx(12).Layout),
				layout.Flexed(1, func(gtx C) D { return a.rosterText(gtx, snap, u) }),
				layout.Rigid(func(gtx C) D { return a.rosterSigns(gtx, u, row) }),
			)
		})
		call := m.Stop()
		if hover {
			rrect(gtx, dims.Size, gtx.Dp(10), colPanel)
		}
		call.Add(gtx.Ops)
		return dims
	}
	if u.Self {
		return content(gtx)
	}
	return row.click.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		return content(gtx)
	})
}

// rosterText is the name (with the host's star) and the line under it.
func (a *App) rosterText(gtx C, snap engine.Snapshot, u engine.UserView) D {
	line, col := rosterLine(snap, u)
	star := gtx.Dp(22)
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			name := func(gtx C) D { return a.label(gtx, ltr(u.Name), 15, colText, bold, oneLine) }
			if !u.Host {
				return name(gtx)
			}
			return textThen(gtx, name, func(gtx C) D {
				return layout.Inset{Left: 6}.Layout(gtx, func(gtx C) D { return a.icon(gtx, icStar, 15, colWarn) })
			}, star)
		}),
		layout.Rigid(func(gtx C) D { return a.label(gtx, line, 12, col, oneLine) }),
	)
}

// rosterLine is the second line of a row and its color.
func rosterLine(snap engine.Snapshot, u engine.UserView) (string, colorNRGBA) {
	switch {
	case u.Deafened:
		return "Deafened", colSub
	case u.ServerMuted:
		if snap.Hosting && !u.Self {
			return "Muted by you", colWarn
		}
		return "Muted by host", colWarn
	case u.Muted:
		return "Muted", colSub
	case u.LocalMuted:
		return "Muted for you", colSub
	case u.Speaking:
		return "Speaking", colGood
	case u.Self:
		return selfLine(u), colSub
	case u.Sharing:
		return "Sharing screen", colSub
	}
	if u.PingMs > 0 {
		return strconvI(u.PingMs) + " ms", colSub
	}
	return "Connected", colSub
}

// selfLine is the line of your own row: "You", and your link when it is known
// (not for the host's own loopback connection), for example
// "You · 23 ms · loss 0% up, 2% down".
func selfLine(u engine.UserView) string {
	s := "You"
	if !u.Self || !u.LinkKnown {
		return s
	}
	var loss []string
	if u.UpLossPct >= 0 {
		loss = append(loss, strconvI(u.UpLossPct)+"% up")
	}
	if u.DownLossPct >= 0 {
		loss = append(loss, strconvI(u.DownLossPct)+"% down")
	}
	if u.PingMs > 0 {
		s += " · " + strconvI(u.PingMs) + " ms"
	}
	if len(loss) > 0 {
		s += " · loss " + strings.Join(loss, ", ")
	}
	return s
}

// rosterSigns is the right side of a row.
func (a *App) rosterSigns(gtx C, u engine.UserView, row *userRow) D {
	var kids []layout.FlexChild
	gap := func(dp float32) { kids = append(kids, layout.Rigid(spx(dp).Layout)) }
	icon := func(ic iconID, col colorNRGBA, strike bool) {
		gap(8)
		kids = append(kids, layout.Rigid(func(gtx C) D {
			d := a.icon(gtx, ic, 18, col)
			if strike {
				slash(gtx, d.Size.X, col, float32(gtx.Dp(2)))
			}
			return d
		}))
	}
	if u.Self {
		kids = append(kids, layout.Rigid(func(gtx C) D { return a.chip(gtx, "YOU", colSub, colPanel2) }))
	}
	if u.Sharing {
		gap(6)
		kids = append(kids, layout.Rigid(func(gtx C) D { return a.shareChip(gtx, u, &row.watch) }))
		if u.ShareAudio {
			icon(icVolumeUp, colSub, false) // the share has sound
		}
	}
	if u.Watching {
		icon(icEye, colSub, false)
	}
	if u.ServerMuted {
		icon(icBlock, colWarn, false)
	}
	if u.Deafened {
		icon(icHeadset, colBad, true)
	} else if u.Muted {
		icon(icMicOff, colBad, false)
	}
	if u.LocalMuted {
		icon(icVolumeOff, colWarn, false)
	}
	if u.LossPct >= 5 {
		gap(8)
		kids = append(kids, layout.Rigid(func(gtx C) D { return a.chip(gtx, strconvI(u.LossPct)+"%", rgb(0x1a1204), colWarn) }))
	}
	if !u.Self {
		gap(4)
		kids = append(kids, layout.Rigid(func(gtx C) D { return a.icon(gtx, icMore, 20, colDim) }))
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx, kids...)
}
