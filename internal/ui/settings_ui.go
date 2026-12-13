package ui

import (
	"image"
	"image/color"
	"strings"
	"time"

	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

// The building blocks of the settings screen: a muted caption over a rounded
// card of rows, as in the member list of the room. A row is a label on the left
// and a control on the right (or under the label when the window is narrow).

const (
	rowPadX = 14 // dp, left and right padding of a row
	rowPadY = 10 // dp, top and bottom padding of a row

	// highlightFor is how long the row a search result points at stays tinted.
	highlightFor = 1200 * time.Millisecond
)

// setRow is one row of a group. keys name the settings in it (see
// settingsIndex): a search result highlights the row that has its key.
type setRow struct {
	keys  []string
	click *widget.Clickable // makes the whole row a button
	bare  bool              // w draws its own padding
	w     W
}

func row(w W, keys ...string) setRow { return setRow{keys: keys, w: w} }

// pageItem is one entry of the scrolling list of a page.
type pageItem struct {
	w    W
	keys []string
}

func plain(w W) pageItem { return pageItem{w: w} }

// caption is the small muted heading of a group.
func (a *App) caption(gtx C, txt string) D {
	return layout.Inset{Left: 4, Bottom: 6}.Layout(gtx, func(gtx C) D {
		return a.label(gtx, strings.ToUpper(txt), 11.5, colDim, bold, oneLine)
	})
}

// group is a caption over a card of rows.
func (a *App) group(caption string, rows ...setRow) pageItem {
	return a.groupNote(caption, "", nil, rows...)
}

// groupNote is group with one muted line under the card. noteKeys are the
// settings that line speaks of, for search.
func (a *App) groupNote(caption, note string, noteKeys []string, rows ...setRow) pageItem {
	keys := append([]string(nil), noteKeys...)
	for _, r := range rows {
		keys = append(keys, r.keys...)
	}
	return pageItem{keys: keys, w: func(gtx C) D {
		return layout.Inset{Bottom: 18}.Layout(gtx, func(gtx C) D {
			kids := []layout.FlexChild{}
			if caption != "" {
				kids = append(kids, layout.Rigid(func(gtx C) D { return a.caption(gtx, caption) }))
			}
			kids = append(kids, layout.Rigid(func(gtx C) D { return a.card(gtx, rows) }))
			if note != "" {
				kids = append(kids, layout.Rigid(func(gtx C) D {
					return layout.Inset{Left: 4, Right: 4, Top: 7}.Layout(gtx, func(gtx C) D { return a.sub(gtx, note) })
				}))
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
		})
	}}
}

// card is the rounded panel of a group. Its rows are clipped to the corners, so
// that their hover and highlight tints follow them.
func (a *App) card(gtx C, rows []setRow) D {
	gtx.Constraints.Min.X = gtx.Constraints.Max.X
	m := op.Record(gtx.Ops)
	var kids []layout.FlexChild
	for i, r := range rows {
		i, r := i, r
		kids = append(kids, layout.Rigid(func(gtx C) D {
			if i == 0 {
				return a.rowBody(gtx, r)
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					return layout.Inset{Left: rowPadX}.Layout(gtx, func(gtx C) D { return hline(gtx, colLine) })
				}),
				layout.Rigid(func(gtx C) D { return a.rowBody(gtx, r) }),
			)
		}))
	}
	dims := layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	call := m.Stop()
	r := gtx.Dp(12)
	rrect(gtx, dims.Size, r, colPanel)
	defer clip.UniformRRect(image.Rectangle{Max: dims.Size}, r).Push(gtx.Ops).Pop()
	call.Add(gtx.Ops)
	return dims
}

// rowBody lays out one row with its padding, the hover tint of a button row and
// the fading highlight of a search target.
func (a *App) rowBody(gtx C, r setRow) D {
	gtx.Constraints.Min.X = gtx.Constraints.Max.X
	content := func(gtx C) D {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		m := op.Record(gtx.Ops)
		var dims D
		if r.bare {
			dims = r.w(gtx)
		} else {
			dims = layout.Inset{Left: rowPadX, Right: rowPadX, Top: rowPadY, Bottom: rowPadY}.Layout(gtx, r.w)
		}
		call := m.Stop()
		if r.click != nil {
			switch {
			case r.click.Pressed():
				paint.FillShape(gtx.Ops, withAlpha(colPanel2, 0xff), clip.Rect{Max: dims.Size}.Op())
			case r.click.Hovered():
				paint.FillShape(gtx.Ops, withAlpha(colPanel2, 0x99), clip.Rect{Max: dims.Size}.Op())
			}
		}
		if f := a.highlight(gtx, r.keys); f > 0 {
			paint.FillShape(gtx.Ops, withAlpha(colAccent, uint8(float32(0x55)*f)), clip.Rect{Max: dims.Size}.Op())
		}
		call.Add(gtx.Ops)
		return dims
	}
	if r.click == nil {
		return content(gtx)
	}
	return r.click.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		return content(gtx)
	})
}

// highlight is how strongly a row with one of keys is tinted now, 1 down to 0.
func (a *App) highlight(gtx C, keys []string) float32 {
	st := &a.settings
	if st.hlKey == "" {
		return 0
	}
	hit := false
	for _, k := range keys {
		if k == st.hlKey {
			hit = true
		}
	}
	if !hit {
		return 0
	}
	f := 1 - float32(gtx.Now.Sub(st.hlStart))/float32(highlightFor)
	if f <= 0 {
		return 0
	}
	gtx.Execute(op.InvalidateCmd{})
	return min(f, 1)
}

// textWidth is the width in pixels of a one-line text.
func (a *App) textWidth(gtx C, txt string, size unit.Sp, opts ...labelOpt) int {
	m := op.Record(gtx.Ops)
	gtx.Constraints = layout.Constraints{Max: image.Pt(1<<20, 1<<20)}
	d := a.label(gtx, txt, size, colText, append([]labelOpt{oneLine}, opts...)...)
	m.Stop()
	return d.Size.X
}

// titleLine is the label of a row.
func (a *App) titleLine(gtx C, txt string) D { return a.label(gtx, txt, 14, colText) }

// noteLine is a muted line inside a row.
func (a *App) noteLine(txt string) W {
	return func(gtx C) D {
		if txt == "" {
			return D{}
		}
		return layout.Inset{Top: 6}.Layout(gtx, func(gtx C) D { return a.sub(gtx, txt) })
	}
}

// valueRow is a label at the left and a control at the right.
func (a *App) valueRow(title string, control W) W {
	return func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, func(gtx C) D { return a.label(gtx, title, 14, colText, oneLine) }),
			layout.Rigid(spx(10).Layout),
			layout.Rigid(control),
		)
	}
}

// stackedRow is a label with a full-width control under it.
func (a *App) stackedRow(title string, control W) W {
	return func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return a.titleLine(gtx, title) }),
			layout.Rigid(sp(8).Layout),
			layout.Rigid(control),
		)
	}
}

// toggleLine is a switch row: the label (and a muted line) at the left, the
// switch at the right. A disabled row is dimmed and shows desc, its reason.
func (a *App) toggleLine(title, desc string, b *widget.Bool, enabled bool) W {
	return a.toggleRowIf(title, desc, b, enabled)
}

// segRow is a label and a segmented control, with an optional muted line under
// both. The control sits at the right when it fits next to the label; on a
// narrow window it drops below the label and fills the width.
func (a *App) segRow(title, note string, btns []*widget.Clickable, labels []string, sel int) W {
	return func(gtx C) D {
		natural := a.segWidth(gtx, labels)
		fits := a.textWidth(gtx, title, 14)+gtx.Dp(14)+natural <= gtx.Constraints.Max.X
		var head W
		if fits {
			head = func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, func(gtx C) D { return a.label(gtx, title, 14, colText, oneLine) }),
					layout.Rigid(spx(10).Layout),
					layout.Rigid(func(gtx C) D { return a.segControl(gtx, btns, labels, sel, false) }),
				)
			}
		} else {
			head = func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.titleLine(gtx, title) }),
					layout.Rigid(sp(8).Layout),
					layout.Rigid(func(gtx C) D { return a.segControl(gtx, btns, labels, sel, true) }),
				)
			}
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(head),
			layout.Rigid(a.noteLine(note)),
		)
	}
}

const (
	segH   = 30 // dp, height of a segmented control
	segPad = 2  // dp, between the track and its buttons
)

// segWidth is the width of the control with its natural button widths.
func (a *App) segWidth(gtx C, labels []string) int {
	w := 2 * gtx.Dp(segPad)
	for _, l := range labels {
		w += a.textWidth(gtx, l, 13, bold) + 2*gtx.Dp(12)
	}
	return w
}

// segControl is a row of choices in one rounded track, the chosen one filled.
// With fill the choices share the width equally.
func (a *App) segControl(gtx C, btns []*widget.Clickable, labels []string, sel int, fill bool) D {
	if fill {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
	}
	m := op.Record(gtx.Ops)
	dims := layout.UniformInset(segPad).Layout(gtx, func(gtx C) D {
		var kids []layout.FlexChild
		for i := range btns {
			i := i
			w := func(gtx C) D { return a.segCell(gtx, btns[i], labels[i], i == sel, fill) }
			if fill {
				kids = append(kids, layout.Flexed(1, w))
			} else {
				kids = append(kids, layout.Rigid(w))
			}
		}
		return layout.Flex{}.Layout(gtx, kids...)
	})
	call := m.Stop()
	rrect(gtx, dims.Size, gtx.Dp(9), colBg)
	call.Add(gtx.Ops)
	return dims
}

func (a *App) segCell(gtx C, click *widget.Clickable, txt string, on, fill bool) D {
	if fill {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
	}
	return click.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		m := op.Record(gtx.Ops)
		fg := colSub
		if on {
			fg = rgb(0xffffff)
		} else if click.Hovered() {
			fg = colText
		}
		dims := layout.Inset{Left: 12, Right: 12}.Layout(gtx, func(gtx C) D {
			gtx.Constraints.Min.Y = gtx.Dp(segH - 2*segPad)
			return layout.Center.Layout(gtx, func(gtx C) D { return a.label(gtx, txt, 13, fg, bold, oneLine, center) })
		})
		call := m.Stop()
		switch {
		case on:
			rrect(gtx, dims.Size, gtx.Dp(7), colAccent)
		case click.Hovered():
			rrect(gtx, dims.Size, gtx.Dp(7), colPanel2)
		}
		call.Add(gtx.Ops)
		return dims
	})
}

// iconTile is the rounded square with a topic's icon in its colour.
func (a *App) iconTile(gtx C, ic iconID, tint color.NRGBA) D {
	px := gtx.Dp(26)
	rrect(gtx, image.Pt(px, px), gtx.Dp(7), mix(colPanel, tint, 0.2))
	in := gtx.Dp(16)
	off := (px - in) / 2
	st := op.Offset(image.Pt(off, off)).Push(gtx.Ops)
	a.icon(gtx, ic, unit.Dp(float32(in)/gtx.Metric.PxPerDp), tint)
	st.Pop()
	return D{Size: image.Pt(px, px)}
}

// editor is a borderless text input, for a field that draws its own frame.
func (a *App) editor(gtx C, ed *widget.Editor, hint string) D {
	e := material.Editor(a.th, ed, hint)
	e.Color = colText
	e.HintColor = colDim
	e.SelectionColor = withAlpha(colAccent, 0x60)
	e.TextSize = 14.5
	return e.Layout(gtx)
}
