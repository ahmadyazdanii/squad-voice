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
// [lead] gap [text, flexible] gap [action] gap [trail]
const (
	homeMaxWidth unit.Dp = 560 // of the content; it is centred in a wider window

	cardPadX unit.Dp = 12
	cardPadY unit.Dp = 4
	rowMinH  unit.Dp = 52
	gridPadY unit.Dp = 8

	colLead   unit.Dp = 36 // tile, icon or status dot
	gapLead   unit.Dp = 10
	gapAction unit.Dp = 8
	colAction unit.Dp = 68 // the same for every word
	gapTrail  unit.Dp = 8  // keeps the hover boxes of the two buttons apart
	colTrail  unit.Dp = 32 // dots or close

	cardGap    unit.Dp = 10
	sectionGap unit.Dp = 20
	headingGap unit.Dp = 8

	fieldH  unit.Dp = 44
	joinW   unit.Dp = 76
	actionH unit.Dp = 32       // as high as the trailing button
	linkPad unit.Dp = cardPadX // its text ends where the rows of the cards end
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
		kids = append(kids, layout.Rigid(action), layout.Rigid(layout.Spacer{Width: gapTrail}.Layout))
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

// quietButton draws w, actionH high, with room beside it. Its box shows only
// under the mouse and is no larger than what it holds: nothing else lights up,
// and it stays inside the page. Without enabled there is no click area.
func quietButton(gtx C, click *widget.Clickable, hover, enabled bool, padL, padR unit.Dp, w W) D {
	gtx.Constraints.Min = image.Point{} // its own size, not the row's
	draw := func(gtx C) D {
		m := op.Record(gtx.Ops)
		d := layout.Inset{Left: padL, Right: padR}.Layout(gtx, w)
		call := m.Stop()
		size := image.Pt(d.Size.X, max(gtx.Dp(actionH), d.Size.Y))
		if hover && enabled && click.Hovered() {
			rrect(gtx, size, gtx.Dp(8), colPanel2)
		}
		defer op.Offset(image.Pt(0, (size.Y-d.Size.Y)/2)).Push(gtx.Ops).Pop()
		call.Add(gtx.Ops)
		return D{Size: size}
	}
	if !enabled {
		return draw(gtx)
	}
	return click.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		return draw(gtx)
	})
}

func quietColor(enabled bool) color.NRGBA {
	if enabled {
		return colAccent
	}
	return colDim
}

// rowAction is the button of a row; all of them are equally wide, so that they
// line up.
func (a *App) rowAction(gtx C, click *widget.Clickable, txt string, enabled bool) D {
	return measured(gtx, "action", func(gtx C) D {
		return quietButton(gtx, click, true, enabled, 0, 0, func(gtx C) D {
			gtx.Constraints.Min.X, gtx.Constraints.Max.X = gtx.Dp(colAction), gtx.Dp(colAction)
			return a.label(gtx, txt, 14, quietColor(enabled), bold, center, oneLine)
		})
	})
}

// link is a quiet button: an icon and a word. Without hover it gets no box under
// the mouse.
func (a *App) link(gtx C, click *widget.Clickable, ic iconID, txt, id string, hover, enabled bool) D {
	return measured(gtx, id, func(gtx C) D {
		return quietButton(gtx, click, hover, enabled, linkPad, linkPad, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.icon(gtx, ic, 18, quietColor(enabled)) }),
				layout.Rigid(spx(6).Layout),
				layout.Rigid(func(gtx C) D { return a.label(gtx, txt, 14, quietColor(enabled), bold, oneLine) }),
			)
		})
	})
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
