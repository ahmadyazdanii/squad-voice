package ui

import (
	"image"
	"image/color"
	"math"
	"time"

	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"

	"squadvoice/internal/engine"
)

// The share control of the room header: a small icon button, which turns into
// a LIVE or Paused pill while you share.

const (
	morphDur  = 180 * time.Millisecond
	breathDur = 1600 * time.Millisecond
	ctlSize   = 40 // dp, the icon button, like the settings gear
	pillH     = 30 // dp
)

// morph animates a value between 0 and 1 with ease-out.
type morph struct {
	cur, from, to float32
	t0            time.Time
	init          bool
}

func easeOut(t float32) float32 { u := 1 - t; return 1 - u*u*u }

// step moves to target at now and returns the value and whether it still
// moves (the caller asks for another frame).
func (m *morph) step(now time.Time, target float32) (float32, bool) {
	if !m.init {
		m.cur, m.from, m.to, m.init = target, target, target, true
	}
	if target != m.to {
		m.from, m.to, m.t0 = m.cur, target, now
	}
	if m.cur == m.to {
		return m.cur, false
	}
	t := float32(now.Sub(m.t0)) / float32(morphDur)
	if t >= 1 {
		m.cur = m.to
		return m.cur, false
	}
	m.cur = m.from + (m.to-m.from)*easeOut(max(t, 0))
	return m.cur, true
}

// breath is the 0..1 phase of the slow LIVE dot animation at now.
func breath(now time.Time) float32 {
	ph := float64(now.UnixNano()%int64(breathDur)) / float64(breathDur)
	return float32(0.5 - 0.5*math.Cos(2*math.Pi*ph))
}

// pillMemo remembers what the pill showed while sharing, so that it keeps its
// look while it fades out after the share ended.
type pillMemo struct {
	paused  bool
	viewers int
}

// fade scales the opacity of c by f (0..1), quantized so that the icon cache
// stays small.
func fade(c color.NRGBA, f float32) color.NRGBA {
	f = float32(math.Round(float64(min(max(f, 0), 1))*8) / 8)
	c.A = uint8(float32(c.A) * f)
	return c
}

// pillCompact reports whether the pill must drop its text: its full width does
// not fit in the room the header leaves (budget, 0 meaning no limit).
func pillCompact(fullW, budget int) bool { return budget > 0 && fullW > budget }

// shareBudget is what remains of the header's width for the share control once
// the title keeps titleMin, and the tabs, the gap and the gear take their share.
func shareBudget(avail, titleMin, tabs, gap, gear int) int {
	return avail - titleMin - tabs - gap - gear
}

// pillWidth is the width of the whole pill (content and padding) at text
// visibility tf (1 with its LIVE/Paused text, 0 compact).
func (a *App) pillWidth(gtx C, m pillMemo, tf float32) int {
	gtx.Constraints = layout.Constraints{Max: image.Pt(gtx.Dp(300), gtx.Dp(ctlSize))}
	rec := op.Record(gtx.Ops)
	w := a.pillContent(gtx, m, 1, tf).Size.X + 2*gtx.Dp(11)
	rec.Stop()
	return w
}

// pillContent lays out the inside of the pill (without its background) at
// opacity f. The LIVE dot breathes. tf (0..1) is how much of the LIVE/Paused
// text is shown: the text shrinks and fades away when the header is tight,
// leaving the dot (or pause glyph) and the viewer count.
func (a *App) pillContent(gtx C, m pillMemo, f, tf float32) D {
	fg := colBad
	if m.paused {
		fg = colWarn
	}
	fgf := fade(fg, f)
	b := breath(gtx.Now)
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			if m.paused {
				return a.icon(gtx, icPause, 15, fgf)
			}
			d := gtx.Dp(8)
			cx := float32(d) / 2
			// Soft halo that swells and fades with the breath, then the dot.
			rh := float32(gtx.Dp(4)) + float32(gtx.Dp(3.5))*b
			halo := fade(fg, f*(0.10+0.30*(1-b)))
			e := clip.Ellipse{Min: image.Pt(int(cx-rh), int(cx-rh)), Max: image.Pt(int(cx+rh), int(cx+rh))}
			paint.FillShape(gtx.Ops, halo, e.Op(gtx.Ops))
			circle(gtx, d, fade(fg, f*(0.72+0.28*b)))
			return D{Size: image.Pt(d, d)}
		}),
		layout.Rigid(func(gtx C) D {
			if tf <= 0 {
				return D{}
			}
			rec := op.Record(gtx.Ops)
			d := layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(spx(6).Layout),
				layout.Rigid(func(gtx C) D {
					txt := "LIVE"
					if m.paused {
						txt = "Paused"
					}
					return a.label(gtx, txt, 12, fade(fg, f*tf*tf), bold, oneLine)
				}),
			)
			call := rec.Stop()
			size := image.Pt(int(float32(d.Size.X)*tf), d.Size.Y)
			defer clip.Rect{Max: size}.Push(gtx.Ops).Pop()
			call.Add(gtx.Ops)
			return D{Size: size}
		}),
		layout.Rigid(func(gtx C) D {
			if m.paused || m.viewers <= 0 {
				return D{}
			}
			return layout.Inset{Left: 9}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.icon(gtx, icEye, 15, fgf) }),
					layout.Rigid(spx(3).Layout),
					layout.Rigid(func(gtx C) D { return a.label(gtx, strconvI(m.viewers), 12, fgf, bold, oneLine) }),
				)
			})
		}),
	)
}

// shareControl is the icon button left of the settings gear. Idle it is a
// muted icon (dimmer when sharing is not possible, a click then says why);
// while sharing it is the pill, and a click opens the status sheet.
func (a *App) shareControl(gtx C, snap engine.Snapshot) D {
	sh := &a.share
	if sh.btn.Clicked(gtx) {
		a.shareButtonClicked(snap)
	}
	my := snap.MyShare
	target := float32(0)
	if my.Active {
		target = 1
		sh.pill = pillMemo{paused: my.Paused, viewers: my.Viewers}
	}
	p, moving := sh.ctl.step(gtx.Now, target)
	if moving {
		gtx.Execute(op.InvalidateCmd{})
	}
	h := gtx.Dp(ctlSize)
	hover := sh.btn.Hovered()
	enabled := my.Active || (snap.ShareCaps.Supported && snap.ShareCaps.MayShare)

	// The pill's natural width, measured off screen. It drops its text when
	// the full pill does not fit in the room the header leaves for it.
	pillW := 0
	tf := float32(1)
	if p > 0 {
		if pillCompact(a.pillWidth(gtx, sh.pill, 1), sh.budget) {
			tf = 0
		}
	}
	tf, tmoving := sh.txt.step(gtx.Now, tf)
	if tmoving {
		gtx.Execute(op.InvalidateCmd{})
	}
	if p > 0 {
		pillW = a.pillWidth(gtx, sh.pill, tf)
	}
	w := h + int(float32(pillW-h)*p)
	if p == 0 {
		w = h
	}
	size := image.Pt(w, h)
	return sh.btn.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		gtx.Constraints = layout.Exact(size)
		defer clip.Rect{Max: size}.Push(gtx.Ops).Pop()

		// The icon button, fading out towards the right edge.
		if p < 1 {
			f := 1 - p*1.6
			if f > 0 {
				col := colSub
				if !enabled {
					col = colDim
				}
				if hover {
					rrect2(gtx, image.Rect(w-h, 0, w, h), gtx.Dp(8), fade(colPanel2, f))
					if enabled {
						col = colText
					}
				}
				in := h * 5 / 9
				st := op.Offset(image.Pt(w-h+(h-in)/2, (h-in)/2)).Push(gtx.Ops)
				a.icon(gtx, icScreen, unit.Dp(float32(in)/gtx.Metric.PxPerDp), fade(col, f))
				st.Pop()
			}
		}
		// The pill, fading in.
		if p > 0 {
			f := max(0, (p-0.25)/0.75)
			col := colBad
			if sh.pill.paused {
				col = colWarn
			}
			mixT := float32(0.22)
			if hover {
				mixT = 0.32
			}
			ph := gtx.Dp(pillH)
			top := (h - ph) / 2
			bgR := image.Rect(0, top, w, top+ph)
			rrect2(gtx, bgR, gtx.Dp(10), fade(mix(colPanel, col, mixT), min(1, p*1.5)))
			pg := gtx
			pg.Constraints = layout.Constraints{Max: image.Pt(max(0, pillW), ph)}
			// Centre the content vertically: record it to learn its height.
			rec := op.Record(gtx.Ops)
			d := a.pillContent(pg, sh.pill, f, tf)
			call := rec.Stop()
			st := op.Offset(image.Pt(gtx.Dp(11), top+(ph-d.Size.Y)/2)).Push(gtx.Ops)
			call.Add(gtx.Ops)
			st.Pop()
		}
		return D{Size: size}
	})
}
