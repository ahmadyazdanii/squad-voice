package ui

import (
	"image"
	"image/color"
	"math"
	"strings"
	"unicode/utf8"

	"gioui.org/f32"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

type btnKind int

const (
	btnPrimary btnKind = iota
	btnSecondary
	btnDanger
	btnGood
	btnGhost
	btnDeny // a red tint: refuse, remove
)

func (k btnKind) colors(hover bool) (bg, fg color.NRGBA) {
	switch k {
	case btnPrimary:
		bg, fg = colAccent, rgb(0xffffff)
	case btnDanger:
		bg, fg = colBad, rgb(0x1a0a0e)
	case btnGood:
		bg, fg = colGood, rgb(0x07140e)
	case btnDeny:
		bg, fg = mix(colPanel, colBad, 0.2), colBad
	case btnGhost:
		bg, fg = color.NRGBA{}, colSub
		if hover {
			bg, fg = colPanel2, colText
		}
		return
	default:
		bg, fg = colPanel2, colText
	}
	if hover {
		bg = lighten(bg, 0.12)
	}
	return
}

func lighten(c color.NRGBA, f float32) color.NRGBA {
	l := func(v uint8) uint8 { return uint8(float32(v) + (255-float32(v))*f) }
	return color.NRGBA{R: l(c.R), G: l(c.G), B: l(c.B), A: c.A}
}

func dim(c color.NRGBA) color.NRGBA { c.A = c.A / 3; return c }

// button is a text button. A nil click widget draws it disabled.
func (a *App) button(gtx C, click *widget.Clickable, txt string, kind btnKind, h unit.Dp) D {
	return a.buttonIcon(gtx, click, -1, txt, kind, h, true)
}

func (a *App) buttonIcon(gtx C, click *widget.Clickable, ic iconID, txt string, kind btnKind, h unit.Dp, enabled bool) D {
	hover := enabled && click != nil && click.Hovered()
	bg, fg := kind.colors(hover)
	if !enabled {
		bg, fg = dim(bg), dim(fg)
		if kind == btnSecondary || kind == btnGhost {
			fg = colDim
		}
	}
	content := func(gtx C) D {
		m := op.Record(gtx.Ops)
		dims := layout.Inset{Left: 14, Right: 14}.Layout(gtx, func(gtx C) D {
			gtx.Constraints.Min.Y = gtx.Dp(h)
			return layout.Center.Layout(gtx, func(gtx C) D {
				kids := []layout.FlexChild{}
				if ic >= 0 {
					kids = append(kids, layout.Rigid(func(gtx C) D { return a.icon(gtx, ic, 18, fg) }))
					if txt != "" {
						kids = append(kids, layout.Rigid(spx(6).Layout))
					}
				}
				if txt != "" {
					kids = append(kids, layout.Rigid(func(gtx C) D { return a.label(gtx, txt, 14, fg, bold, oneLine) }))
				}
				return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, kids...)
			})
		})
		call := m.Stop()
		if bg.A != 0 {
			rrect(gtx, dims.Size, gtx.Dp(10), bg)
		}
		call.Add(gtx.Ops)
		return dims
	}
	if !enabled || click == nil {
		return content(gtx)
	}
	return click.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		return content(gtx)
	})
}

// compactButton is a text button of equal share in a row of two or three: it
// fills the width it gets and keeps its text small.
func (a *App) compactButton(gtx C, click *widget.Clickable, txt string, kind btnKind) D {
	gtx.Constraints.Min.X = gtx.Constraints.Max.X
	bg, fg := kind.colors(click.Hovered())
	return click.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		m := op.Record(gtx.Ops)
		dims := layout.Inset{Left: 6, Right: 6}.Layout(gtx, func(gtx C) D {
			gtx.Constraints.Min.Y = gtx.Dp(38)
			return layout.Center.Layout(gtx, func(gtx C) D { return a.label(gtx, txt, 13.5, fg, bold, oneLine) })
		})
		call := m.Stop()
		rrect(gtx, dims.Size, gtx.Dp(10), bg)
		call.Add(gtx.Ops)
		return dims
	})
}

// roundButton is a circular icon button used in the bottom bar.
func (a *App) roundButton(gtx C, click *widget.Clickable, ic iconID, bg, fg color.NRGBA, size unit.Dp, strike bool) D {
	px := gtx.Dp(size)
	hover := click.Hovered()
	if hover {
		bg = lighten(bg, 0.1)
	}
	return click.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		sz := image.Pt(px, px)
		circle(gtx, px, bg)
		in := px * 11 / 25
		off := (px - in) / 2
		st := op.Offset(image.Pt(off, off)).Push(gtx.Ops)
		a.icon(gtx, ic, unit.Dp(float32(in)/gtx.Metric.PxPerDp), fg)
		if strike {
			slash(gtx, in, fg, float32(gtx.Dp(2)))
		}
		st.Pop()
		return D{Size: sz}
	})
}

// iconButton is a small square icon-only button.
func (a *App) iconButton(gtx C, click *widget.Clickable, ic iconID, col color.NRGBA, size unit.Dp) D {
	hover := click.Hovered()
	return click.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		px := gtx.Dp(size)
		if hover {
			rrect(gtx, image.Pt(px, px), gtx.Dp(8), colPanel2)
			col = colText
		}
		in := px * 5 / 9
		off := (px - in) / 2
		st := op.Offset(image.Pt(off, off)).Push(gtx.Ops)
		a.icon(gtx, ic, unit.Dp(float32(in)/gtx.Metric.PxPerDp), col)
		st.Pop()
		return D{Size: image.Pt(px, px)}
	})
}

// toggle is an on/off switch bound to b.
func (a *App) toggle(gtx C, b *widget.Bool) D { return a.toggleState(gtx, b, true) }

// toggleState is toggle that is drawn dimmed when it cannot be used.
func (a *App) toggleState(gtx C, b *widget.Bool, enabled bool) D {
	w, h := gtx.Dp(40), gtx.Dp(22)
	return b.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		track := colPanel2
		knob := colSub
		if b.Value {
			track, knob = colAccent, rgb(0xffffff)
		}
		if !enabled {
			track, knob = mix(colPanel, track, 0.5), mix(colPanel, knob, 0.35)
		}
		rrect(gtx, image.Pt(w, h), h/2, track)
		d := h - gtx.Dp(6)
		x := gtx.Dp(3)
		if b.Value {
			x = w - d - gtx.Dp(3)
		}
		st := op.Offset(image.Pt(x, gtx.Dp(3))).Push(gtx.Ops)
		circle(gtx, d, knob)
		st.Pop()
		return D{Size: image.Pt(w, h)}
	})
}

// slider draws a horizontal slider for f (0..1), filling the available width.
func (a *App) slider(gtx C, f *widget.Float, col color.NRGBA) D {
	h := gtx.Dp(26)
	gtx.Constraints.Min.X = gtx.Constraints.Max.X
	gtx.Constraints.Min.Y = h
	w := gtx.Constraints.Max.X
	f.Layout(gtx, layout.Horizontal, 8)
	pointer.CursorPointer.Add(gtx.Ops)
	th := gtx.Dp(4)
	ty := (h - th) / 2
	rrect2(gtx, image.Rect(0, ty, w, ty+th), th/2, colPanel2)
	kd := gtx.Dp(16)
	kx := int(f.Value * float32(w-kd))
	rrect2(gtx, image.Rect(0, ty, kx+kd/2, ty+th), th/2, col)
	st := op.Offset(image.Pt(kx, (h-kd)/2)).Push(gtx.Ops)
	circle(gtx, kd, rgb(0xffffff))
	st.Pop()
	return D{Size: image.Pt(w, h)}
}

func rrect2(gtx C, r image.Rectangle, radius int, col color.NRGBA) {
	paint.FillShape(gtx.Ops, col, clip.UniformRRect(r, radius).Op(gtx.Ops))
}

// meterPos maps a dBFS level to 0..1 on the meter (-80..0 dB).
func meterPos(db float64) float32 {
	return float32(math.Min(1, math.Max(0, (db+80)/80)))
}

// meter draws the mic level bar. If thr is non-nil it is a draggable
// threshold marker drawn over the bar, with its value in dBFS.
func (a *App) meter(gtx C, levelDB, peakDB float64, thr *widget.Float, h unit.Dp, active bool) D {
	height := gtx.Dp(h)
	gtx.Constraints.Min.X = gtx.Constraints.Max.X
	gtx.Constraints.Min.Y = height
	w := gtx.Constraints.Max.X
	if thr != nil {
		thr.Layout(gtx, layout.Horizontal, 6)
		pointer.CursorColResize.Add(gtx.Ops)
	}
	rrect(gtx, image.Pt(w, height), gtx.Dp(6), colPanel2)
	if active {
		lv := meterPos(levelDB)
		fw := int(lv * float32(w))
		col := colGood
		if levelDB > -6 {
			col = colBad
		} else if levelDB > -18 {
			col = colWarn
		}
		if fw > 0 {
			rrect2(gtx, image.Rect(0, 0, max(fw, gtx.Dp(6)), height), gtx.Dp(6), col)
		}
		if pk := int(meterPos(peakDB) * float32(w)); pk > gtx.Dp(8) {
			rrect2(gtx, image.Rect(pk-gtx.Dp(2), 2, pk, height-2), 1, withAlpha(colText, 0xaa))
		}
	}
	if thr != nil {
		x := int(thr.Value * float32(w))
		rrect2(gtx, image.Rect(x-gtx.Dp(1), -gtx.Dp(3), x+gtx.Dp(2), height+gtx.Dp(3)), 2, colAccent)
		kd := gtx.Dp(12)
		st := op.Offset(image.Pt(x-kd/2, height/2-kd/2)).Push(gtx.Ops)
		circle(gtx, kd, colAccent)
		st.Pop()
	}
	return D{Size: image.Pt(w, height)}
}

// field draws a text input on a rounded background.
func (a *App) field(gtx C, ed *widget.Editor, hint string) D {
	focused := gtx.Focused(ed)
	border := colLine
	if focused {
		border = colAccent
	}
	return outlined(gtx, colPanel2, border, 10, 0, func(gtx C) D {
		return layout.Inset{Left: 12, Right: 12, Top: 10, Bottom: 10}.Layout(gtx, func(gtx C) D { return a.fieldText(gtx, ed, hint) })
	})
}

// fieldText is the text of a field.
func (a *App) fieldText(gtx C, ed *widget.Editor, hint string) D {
	e := material.Editor(a.th, ed, hint)
	e.Color = colText
	e.HintColor = colDim
	e.SelectionColor = withAlpha(colAccent, 0x60)
	e.TextSize = 14.5
	return e.Layout(gtx)
}

var avatarColors = []uint32{0x5b8def, 0x8e6bf0, 0xe0678a, 0xe58a4b, 0x3fb8a4, 0x6aa84f, 0xc2a23c}

func avatarColor(name string) color.NRGBA {
	var h uint32 = 2166136261
	for i := 0; i < len(name); i++ {
		h = (h ^ uint32(name[i])) * 16777619
	}
	return rgb(avatarColors[h%uint32(len(avatarColors))])
}

func initial(name string) string {
	r, _ := utf8.DecodeRuneInString(name)
	if r == utf8.RuneError {
		return "?"
	}
	return string(r)
}

// tile is the letter badge of a room: the colours of an avatar, as a rounded
// square.
func (a *App) tile(gtx C, name string, size unit.Dp) D {
	px := gtx.Dp(size)
	rrect(gtx, image.Pt(px, px), gtx.Dp(10), avatarColor(name))
	gtx.Constraints = layout.Exact(image.Pt(px, px))
	return layout.Center.Layout(gtx, func(gtx C) D {
		return a.label(gtx, initial(strings.TrimPrefix(name, "\u200e")), unit.Sp(float32(size)*0.44), rgb(0xffffff), bold, oneLine)
	})
}

// iconBadge is tile with an icon instead of a letter.
func (a *App) iconBadge(gtx C, ic iconID, size unit.Dp) D {
	px := gtx.Dp(size)
	rrect(gtx, image.Pt(px, px), gtx.Dp(10), colPanel2)
	gtx.Constraints = layout.Exact(image.Pt(px, px))
	return layout.Center.Layout(gtx, func(gtx C) D { return a.icon(gtx, ic, size*5/9, colSub) })
}

// avatar draws a round initial badge with an optional speaking ring, on the
// panel color.
func (a *App) avatar(gtx C, name string, size unit.Dp, speaking bool) D {
	return a.avatarOn(gtx, name, size, speaking, colPanel)
}

// avatarOn is avatar on a background of color bg (the ring leaves a gap of it).
// The disc has the same size with or without the ring, so nothing jumps when
// someone starts to speak.
func (a *App) avatarOn(gtx C, name string, size unit.Dp, speaking bool, bg color.NRGBA) D {
	px := gtx.Dp(size)
	ring := gtx.Dp(2)
	if speaking {
		circle(gtx, px, colGood)
		st := op.Offset(image.Pt(ring, ring)).Push(gtx.Ops)
		circle(gtx, px-2*ring, bg)
		st.Pop()
	}
	in := px - 2*gtx.Dp(3)
	st := op.Offset(image.Pt((px-in)/2, (px-in)/2)).Push(gtx.Ops)
	circle(gtx, in, avatarColor(name))
	gtx2 := gtx
	gtx2.Constraints = layout.Exact(image.Pt(in, in))
	layout.Center.Layout(gtx2, func(gtx C) D {
		return a.label(gtx, initial(name), unit.Sp(float32(size)*0.4), rgb(0xffffff), bold, oneLine)
	})
	st.Pop()
	return D{Size: image.Pt(px, px)}
}

// dot draws a small status dot.
func dot(gtx C, d unit.Dp, col color.NRGBA) D {
	px := gtx.Dp(d)
	circle(gtx, px, col)
	return D{Size: image.Pt(px, px)}
}

// chip draws small rounded text.
func (a *App) chip(gtx C, txt string, fg, bg color.NRGBA) D {
	return panel(gtx, bg, 8, 0, func(gtx C) D {
		return layout.Inset{Left: 8, Right: 8, Top: 3, Bottom: 3}.Layout(gtx, func(gtx C) D {
			return a.label(gtx, txt, 11.5, fg, bold, oneLine)
		})
	})
}

// banner draws a full-width message with an icon.
func (a *App) banner(gtx C, ic iconID, col color.NRGBA, msg string) D {
	return outlined(gtx, mix(colPanel, col, 0.14), mix(colPanel, col, 0.5), 10, 10, func(gtx C) D {
		return layout.Flex{Alignment: layout.Start}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return a.icon(gtx, ic, 20, col) }),
			layout.Rigid(spx(10).Layout),
			layout.Flexed(1, func(gtx C) D { return a.label(gtx, msg, 13, colText) }),
		)
	})
}

// notice is the compact message of the room list: a tinted line with an icon,
// the text and, when trailing is not nil, a control at the right (dismiss).
func (a *App) notice(gtx C, ic iconID, col color.NRGBA, msg string, trailing W) D {
	return outlined(gtx, mix(colPanel, col, 0.12), mix(colPanel, col, 0.42), 10, 0, func(gtx C) D {
		return layout.Inset{Left: 11, Right: 6, Top: 8, Bottom: 8}.Layout(gtx, func(gtx C) D {
			kids := []layout.FlexChild{
				layout.Rigid(func(gtx C) D { return a.icon(gtx, ic, 18, col) }),
				layout.Rigid(spx(9).Layout),
				layout.Flexed(1, func(gtx C) D { return a.label(gtx, msg, 12.5, colText) }),
			}
			if trailing == nil {
				kids = append(kids, layout.Rigid(spx(5).Layout))
			} else {
				kids = append(kids, layout.Rigid(spx(4).Layout), layout.Rigid(trailing))
			}
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, kids...)
		})
	})
}

// textThen lays out a one-line text and then w, which is extra px wide, right
// behind it. The text gives way (ellipsis) when both do not fit.
func textThen(gtx C, text, w W, extra int) D {
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			gtx.Constraints.Max.X = max(0, gtx.Constraints.Max.X-extra)
			return text(gtx)
		}),
		layout.Rigid(w),
	)
}

var _ = f32.Point{}

// mix blends b over a by t (0..1), giving an opaque color.
func mix(a, b color.NRGBA, t float32) color.NRGBA {
	m := func(x, y uint8) uint8 { return uint8(float32(x)*(1-t) + float32(y)*t) }
	return color.NRGBA{R: m(a.R, b.R), G: m(a.G, b.G), B: m(a.B, b.B), A: 0xff}
}
