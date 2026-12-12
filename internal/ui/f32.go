package ui

import (
	"image"
	"image/color"
	"strconv"

	"gioui.org/f32"
)

func f32pt(x, y float32) f32.Point { return f32.Point{X: x, Y: y} }

type colorNRGBA = color.NRGBA

func strconvI(n int) string { return strconv.Itoa(n) }

// f32Scale scales by (sx, sy) and moves the origin to at: the transform that
// draws a picture of its own size into a rectangle starting at at.
func f32Scale(sx, sy float32, at image.Point) f32.Affine2D {
	return f32.Affine2D{}.Scale(f32.Point{}, f32.Pt(sx, sy)).Offset(f32.Pt(float32(at.X), float32(at.Y)))
}
