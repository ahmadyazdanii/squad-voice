package ui

import (
	"image"
	"image/color"

	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/unit"
	"gioui.org/widget"
)

// The measures of the home screen. Every row of a card has the same columns:
// [lead] gap [text, flexible] gap [action] [trail]
const (
	homeMaxWidth unit.Dp = 560 // of the content; it is centred in a wider window

	cardPadX unit.Dp = 12
	cardPadY unit.Dp = 4
	rowMinH  unit.Dp = 52
	gridPadY unit.Dp = 8

	colLead   unit.Dp = 36 // tile, icon or status dot
	gapLead   unit.Dp = 10
	gapAction unit.Dp = 8
	colAction unit.Dp = 76 // the same for every word
	colTrail  unit.Dp = 32 // dots or close

	cardGap    unit.Dp = 10
	sectionGap unit.Dp = 20
	headingGap unit.Dp = 8

	fieldH  unit.Dp = 44
	actionH unit.Dp = 36
	linkH   unit.Dp = 32 // a quiet text button
	linkPad unit.Dp = 8  // its click area beyond the text

	gearBox     unit.Dp = 40
	gearBearing unit.Dp = 2 // empty edge of the gear's picture
)

// measured names the room w took, so that the layout tests can find it.
func measured(gtx C, id string, w W) D {
	d := w(gtx)
	defer clip.Rect{Max: d.Size}.Push(gtx.Ops).Pop()
	semantic.DescriptionOp(id).Add(gtx.Ops)
	return d
}

// homeColumn lays w out in the middle column of the window.
func homeColumn(gtx C, w W) D {
	full := gtx.Constraints.Max.X
	width := max(0, min(full-2*gtx.Dp(pagePad), gtx.Dp(homeMaxWidth)))
	gtx.Constraints.Min.X, gtx.Constraints.Max.X = width, width
	defer op.Offset(image.Pt((full-width)/2, 0)).Push(gtx.Ops).Pop()
	d := w(gtx)
	d.Size.X = full // the list scrolls over the empty sides too
	return d
}

// spaced is w with room above and below.
func spaced(top, bottom unit.Dp, w W) W {
	return func(gtx C) D { return layout.Inset{Top: top, Bottom: bottom}.Layout(gtx, w) }
}

// homeCard is a card of the home screen.
func homeCard(gtx C, w W) D {
	return measured(gtx, "card", func(gtx C) D {
		return outlined(gtx, colPanel, colLine, 14, 0, func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			return layout.Inset{Left: cardPadX, Right: cardPadX, Top: cardPadY, Bottom: cardPadY}.Layout(gtx, w)
		})
	})
}

// cardRows is a card with a line between its rows.
func cardRows(gtx C, rows []W) D {
	return homeCard(gtx, func(gtx C) D {
		var kids []layout.FlexChild
		for i, w := range rows {
			if i > 0 {
				kids = append(kids, layout.Rigid(func(gtx C) D { return hline(gtx, colLine) }))
			}
			kids = append(kids, layout.Rigid(w))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}

// lead centres w in the leading column.
func lead(gtx C, w W) D {
	px := gtx.Dp(colLead)
	gtx.Constraints = layout.Exact(image.Pt(px, px))
	return layout.Center.Layout(gtx, w)
}

// gridRow is one row of a card, its parts centred on one line. Without an action
// the text takes its column too; without a trail that column stays empty.
func gridRow(gtx C, first, text, action, trail W) D {
	kids := []layout.FlexChild{
		layout.Rigid(func(gtx C) D { return lead(gtx, first) }),
		layout.Rigid(layout.Spacer{Width: gapLead}.Layout),
		layout.Flexed(1, func(gtx C) D {
			gtx.Constraints.Min.Y = 0
			return text(gtx)
		}),
		layout.Rigid(layout.Spacer{Width: gapAction}.Layout),
	}
	if action != nil {
		kids = append(kids, layout.Rigid(action))
	}
	if trail == nil {
		trail = layout.Spacer{Width: colTrail}.Layout
	}
	kids = append(kids, layout.Rigid(trail))

	gtx.Constraints.Min.Y = 0
	m := op.Record(gtx.Ops)
	d := layout.Flex{Alignment: layout.Middle}.Layout(gtx, kids...)
	call := m.Stop()
	h := max(d.Size.Y+2*gtx.Dp(gridPadY), gtx.Dp(rowMinH))
	defer op.Offset(image.Pt(0, (h-d.Size.Y)/2)).Push(gtx.Ops).Pop()
	call.Add(gtx.Ops)
	return D{Size: image.Pt(d.Size.X, h)}
}

// trailButton is the small button in the trailing column.
func (a *App) trailButton(gtx C, click *widget.Clickable, ic iconID) D {
	return measured(gtx, "trail", func(gtx C) D { return a.iconButton(gtx, click, ic, colSub, colTrail) })
}

// padded draws w, h high, and takes only its width, so that it lines up with
// other things. The background and the click area reach padX further on each
// side. Without enabled there is no click area.
func padded(gtx C, click *widget.Clickable, enabled bool, padX, h unit.Dp, bg func(hover bool) (fill, line color.NRGBA), w W) D {
	px := gtx.Dp(padX)
	gtx.Constraints.Min.Y = 0
	m := op.Record(gtx.Ops)
	d := w(gtx)
	call := m.Stop()
	height := max(gtx.Dp(h), d.Size.Y)
	area := image.Pt(d.Size.X+2*px, height)
	draw := func(gtx C) D {
		fill, line := bg(enabled && click.Hovered())
		switch {
		case line.A != 0:
			outlined(gtx, fill, line, 10, 0, func(C) D { return D{Size: area} })
		case fill.A != 0:
			rrect(gtx, area, gtx.Dp(10), fill)
		}
		defer op.Offset(image.Pt(px, (height-d.Size.Y)/2)).Push(gtx.Ops).Pop()
		call.Add(gtx.Ops)
		return D{Size: area}
	}
	defer op.Offset(image.Pt(-px, 0)).Push(gtx.Ops).Pop()
	if enabled {
		click.Layout(gtx, func(gtx C) D {
			pointer.CursorPointer.Add(gtx.Ops)
			return draw(gtx)
		})
	} else {
		draw(gtx)
	}
	return D{Size: image.Pt(d.Size.X, height)}
}

func hoverFill(hover bool) (fill, line color.NRGBA) {
	if hover {
		fill = colPanel2
	}
	return
}

// rowAction is the button of a row; all of them are equally wide, so that they
// line up. Only the primary one has a filled box.
func (a *App) rowAction(gtx C, click *widget.Clickable, txt string, primary, enabled bool) D {
	fg, bg := colAccent, hoverFill
	if primary {
		fg = rgb(0xffffff)
		bg = func(hover bool) (color.NRGBA, color.NRGBA) {
			c, _ := btnPrimary.colors(hover)
			if !enabled {
				c = dim(c)
			}
			return c, color.NRGBA{}
		}
	}
	if !enabled {
		if primary {
			fg = dim(fg)
		} else {
			fg = colDim
		}
	}
	return measured(gtx, "action", func(gtx C) D {
		return padded(gtx, click, enabled, 0, actionH, bg, func(gtx C) D {
			gtx.Constraints.Min.X, gtx.Constraints.Max.X = gtx.Dp(colAction), gtx.Dp(colAction)
			return a.label(gtx, txt, 14, fg, bold, center, oneLine)
		})
	})
}

// link is a quiet accent button: an icon and a word. It takes only their room.
func (a *App) link(gtx C, click *widget.Clickable, ic iconID, txt, id string, enabled bool) D {
	col := colAccent
	if !enabled {
		col = colDim
	}
	return padded(gtx, click, enabled, linkPad, linkH, hoverFill, func(gtx C) D {
		return measured(gtx, id, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.icon(gtx, ic, 18, col) }),
				layout.Rigid(spx(6).Layout),
				layout.Rigid(func(gtx C) D { return a.label(gtx, txt, 14, col, bold, oneLine) }),
			)
		})
	})
}

// gearButton is the settings button; only its picture takes room, so that the
// picture ends on the edge of the page.
func (a *App) gearButton(gtx C) D {
	box := gtx.Dp(gearBox)
	glyph := box * 5 / 9 // as iconButton draws it
	ink := glyph - 2*gtx.Dp(gearBearing)
	defer op.Offset(image.Pt(-(box-ink)/2, 0)).Push(gtx.Ops).Pop()
	a.withUpdateDot(gtx, int(gearBox), a.updateReady(), func(gtx C) D {
		return a.iconButton(gtx, &a.home.settings, icSettings, colSub, gearBox)
	})
	return D{Size: image.Pt(ink, box)}
}

// boxField is a text field exactly fieldH high; trail, if any, sits inside it at
// the right end.
func (a *App) boxField(gtx C, ed *widget.Editor, hint string, trail W) D {
	border := colLine
	if gtx.Focused(ed) {
		border = colAccent
	}
	return outlined(gtx, colPanel2, border, 10, 0, func(gtx C) D {
		right := unit.Dp(12)
		if trail != nil {
			right = 2
		}
		kids := []layout.FlexChild{
			layout.Rigid(layout.Spacer{Height: fieldH}.Layout),
			layout.Flexed(1, func(gtx C) D {
				return layout.Inset{Left: 12, Right: right}.Layout(gtx, func(gtx C) D { return a.fieldText(gtx, ed, hint) })
			}),
		}
		if trail != nil {
			kids = append(kids, layout.Rigid(trail), layout.Rigid(spx(4).Layout))
		}
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx, kids...)
	})
}
