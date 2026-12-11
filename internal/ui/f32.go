package ui

import (
	"image/color"
	"strconv"

	"gioui.org/f32"
)

func f32pt(x, y float32) f32.Point { return f32.Point{X: x, Y: y} }

type colorNRGBA = color.NRGBA

func strconvI(n int) string { return strconv.Itoa(n) }
