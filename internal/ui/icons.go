package ui

import (
	"image"
	"image/color"

	"gioui.org/op/clip"
	"gioui.org/op/paint"
)

// Icons that the Material set lacks, drawn as vector shapes on the same 24 x 24
// grid and in the same filled, rounded style. draw gets the scale s (pixels per
// grid unit) and paints into the box from (0, 0).
var handIcons = map[iconID]func(gtx C, s float32, col color.NRGBA){
	icCrown: drawCrown,
	icMore:  drawMore,
}

// disc fills a circle of radius r around (cx, cy), in grid units.
func disc(gtx C, s, cx, cy, r float32, col color.NRGBA) {
	e := clip.Ellipse{Min: image.Pt(int((cx-r)*s+0.5), int((cy-r)*s+0.5)), Max: image.Pt(int((cx+r)*s+0.5), int((cy+r)*s+0.5))}
	paint.FillShape(gtx.Ops, col, e.Op(gtx.Ops))
}

// drawCrown is a three-point crown with round tips and a band.
func drawCrown(gtx C, s float32, col color.NRGBA) {
	var p clip.Path
	p.Begin(gtx.Ops)
	p.MoveTo(f32pt(3.6*s, 17*s))
	p.LineTo(f32pt(2.6*s, 8*s))
	p.LineTo(f32pt(7.7*s, 12.2*s))
	p.LineTo(f32pt(12*s, 5.2*s))
	p.LineTo(f32pt(16.3*s, 12.2*s))
	p.LineTo(f32pt(21.4*s, 8*s))
	p.LineTo(f32pt(20.4*s, 17*s))
	p.Close()
	paint.FillShape(gtx.Ops, col, clip.Outline{Path: p.End()}.Op())
	for _, t := range [][2]float32{{2.6, 7.6}, {12, 4.7}, {21.4, 7.6}} {
		disc(gtx, s, t[0], t[1], 1.9, col)
	}
	band := image.Rect(int(3.9*s+0.5), int(18.6*s+0.5), int(20.1*s+0.5), int(21*s+0.5))
	paint.FillShape(gtx.Ops, col, clip.UniformRRect(band, int(1.1*s+0.5)).Op(gtx.Ops))
}

// drawMore is the horizontal three-dot "more" glyph.
func drawMore(gtx C, s float32, col color.NRGBA) {
	for _, x := range []float32{5, 12, 19} {
		disc(gtx, s, x, 12, 2.1, col)
	}
}
