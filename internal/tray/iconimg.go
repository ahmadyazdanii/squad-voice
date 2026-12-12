package tray

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"

	"squadvoice/assets/icon"
)

// IconSizes are the icon variants that are built, in pixels.
var IconSizes = []int{16, 20, 24, 32}

var (
	colOutline = color.NRGBA{0x0D, 0x0F, 0x14, 0xFF} // 1 px dark edge of every badge
	colRed     = color.NRGBA{0xE5, 0x48, 0x4D, 0xFF}
	colDarkRed = color.NRGBA{0xB0, 0x1E, 0x2C, 0xFF} // muted by the host
	colWhite   = color.NRGBA{0xFF, 0xFF, 0xFF, 0xFF}
	colGreen   = color.NRGBA{0x3D, 0xD6, 0x8C, 0xFF}
	colAmber   = color.NRGBA{0xFF, 0xB4, 0x20, 0xFF}
	colDisc    = color.NRGBA{0x1E, 0x22, 0x2B, 0xFF}
)

// baseIcon decodes the application icon of the given size from the embedded
// .ico (the hand-tuned small variants, not a downscaled big one).
func baseIcon(size int) (*image.NRGBA, error) {
	b := icon.ICO
	if len(b) < 6 || binary.LittleEndian.Uint16(b[2:]) != 1 {
		return nil, errors.New("tray: bad icon file")
	}
	n := int(binary.LittleEndian.Uint16(b[4:]))
	for i := 0; i < n && 6+16*(i+1) <= len(b); i++ {
		e := b[6+16*i:]
		w := int(e[0])
		if w == 0 {
			w = 256
		}
		if w != size {
			continue
		}
		sz := int(binary.LittleEndian.Uint32(e[8:]))
		off := int(binary.LittleEndian.Uint32(e[12:]))
		if off < 0 || sz < 0 || off+sz > len(b) {
			return nil, errors.New("tray: bad icon entry")
		}
		return decodeEntry(b[off:off+sz], size)
	}
	return nil, errors.New("tray: icon size not found")
}

func decodeEntry(d []byte, size int) (*image.NRGBA, error) {
	if bytes.HasPrefix(d, []byte("\x89PNG")) {
		im, err := png.Decode(bytes.NewReader(d))
		if err != nil {
			return nil, err
		}
		out := image.NewNRGBA(image.Rect(0, 0, size, size))
		draw.Draw(out, out.Bounds(), im, im.Bounds().Min, draw.Src)
		return out, nil
	}
	// BITMAPINFOHEADER, bottom-up 32-bit BGRA, then an AND mask (ignored: the
	// alpha channel is complete).
	if len(d) < 40 || binary.LittleEndian.Uint16(d[14:]) != 32 {
		return nil, errors.New("tray: unsupported icon format")
	}
	hdr := int(binary.LittleEndian.Uint32(d))
	if hdr < 40 || len(d) < hdr+size*size*4 {
		return nil, errors.New("tray: short icon data")
	}
	px := d[hdr:]
	out := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		src := px[(size-1-y)*size*4:]
		for x := 0; x < size; x++ {
			out.SetNRGBA(x, y, color.NRGBA{R: src[x*4+2], G: src[x*4+1], B: src[x*4], A: src[x*4+3]})
		}
	}
	return out, nil
}

// ComposeIcon draws the picture for ic at the given size (one of IconSizes):
// the application icon with the state badges on top.
func ComposeIcon(ic Icon, size int) (*image.NRGBA, error) {
	base, err := baseIcon(size)
	if err != nil {
		return nil, err
	}
	if ic.Kind == IconHome {
		return base, nil
	}
	ov := renderOverlay(ic, size)
	draw.Draw(base, base.Bounds(), ov, image.Point{}, draw.Over)
	return base, nil
}

type pt struct{ x, y float64 }

// painter returns the colour at a point in pixel coordinates, A == 0 for
// "nothing here". Layers are applied by the caller in order.
type painter func(p pt) color.NRGBA

// renderOverlay draws the badges alone, anti-aliased by 8x8 supersampling.
func renderOverlay(ic Icon, size int) *image.NRGBA {
	paint := overlayPainter(ic, float64(size))
	const ss = 8
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var r, g, b, a float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					c := paint(pt{float64(x) + (float64(sx)+0.5)/ss, float64(y) + (float64(sy)+0.5)/ss})
					if c.A == 0 {
						continue
					}
					r += float64(c.R)
					g += float64(c.G)
					b += float64(c.B)
					a++
				}
			}
			if a == 0 {
				continue
			}
			img.SetNRGBA(x, y, color.NRGBA{uint8(r/a + 0.5), uint8(g/a + 0.5), uint8(b/a + 0.5), uint8(255*a/(ss*ss) + 0.5)})
		}
	}
	return img
}

// over returns the painter that draws top over bottom.
func over(layers ...painter) painter {
	return func(p pt) color.NRGBA {
		var out color.NRGBA
		for _, l := range layers {
			if c := l(p); c.A != 0 {
				out = c
			}
		}
		return out
	}
}

func overlayPainter(ic Icon, s float64) painter {
	var layers []painter
	if ic.Kind == IconTalking {
		layers = append(layers, talkRing(s))
	}
	if ic.Sharing {
		r := 0.21 * s
		layers = append(layers, dotBadge(pt{r, r}, r, outlineW(s), colRed))
	}
	R := 0.33 * s
	c := pt{s - R, s - R}
	ow := outlineW(s)
	switch ic.Kind {
	case IconConnecting:
		layers = append(layers, spinnerBadge(c, R, ow))
	case IconServerMuted:
		layers = append(layers, octBadge(c, R, ow, colDarkRed, micGlyph(c, R-ow, colDarkRed, s)))
	case IconDeafened:
		layers = append(layers, discBadge(c, R, ow, colRed, headphonesGlyph(c, R-ow, colRed, s)))
	case IconMuted:
		layers = append(layers, discBadge(c, R, ow, colRed, micGlyph(c, R-ow, colRed, s)))
	case IconTalking, IconIdle:
		r := 0.22 * s
		layers = append(layers, dotBadge(pt{s - r, s - r}, r, ow, colGreen))
	}
	return over(layers...)
}

func outlineW(s float64) float64 {
	if s >= 32 {
		return 1.25
	}
	return 1
}

// roundRect reports whether p is in the rounded rectangle [x0,x1]x[y0,y1].
func roundRect(p pt, x0, y0, x1, y1, r float64) bool {
	cx := math.Max(x0+r, math.Min(x1-r, p.x))
	cy := math.Max(y0+r, math.Min(y1-r, p.y))
	return math.Hypot(p.x-cx, p.y-cy) <= r
}

func segDist(p, a, b pt) float64 {
	dx, dy := b.x-a.x, b.y-a.y
	t := ((p.x-a.x)*dx + (p.y-a.y)*dy) / (dx*dx + dy*dy)
	t = math.Max(0, math.Min(1, t))
	return math.Hypot(p.x-(a.x+t*dx), p.y-(a.y+t*dy))
}

func dist(p, c pt) float64 { return math.Hypot(p.x-c.x, p.y-c.y) }

// talkRing is a green outline just inside the edge of the icon tile (the
// tile geometry is the one assets/icon/gen.go draws).
func talkRing(s float64) painter {
	m, rad := 0.02*s, 0.22*s
	w := math.Max(1.2, 0.085*s)
	return func(p pt) color.NRGBA {
		if roundRect(p, m, m, s-m, s-m, rad) && !roundRect(p, m+w, m+w, s-m-w, s-m-w, math.Max(rad-w, 0)) {
			return colGreen
		}
		return color.NRGBA{}
	}
}

func dotBadge(c pt, r, ow float64, fill color.NRGBA) painter {
	return func(p pt) color.NRGBA {
		switch d := dist(p, c); {
		case d <= r-ow:
			return fill
		case d <= r:
			return colOutline
		}
		return color.NRGBA{}
	}
}

func discBadge(c pt, r, ow float64, fill color.NRGBA, glyph painter) painter {
	return func(p pt) color.NRGBA {
		d := dist(p, c)
		if d > r {
			return color.NRGBA{}
		}
		if d > r-ow {
			return colOutline
		}
		if g := glyph(p); g.A != 0 {
			return g
		}
		return fill
	}
}

// octBadge is the stop-sign shape of "muted by the host".
func octBadge(c pt, r, ow float64, fill color.NRGBA, glyph painter) painter {
	oct := func(p pt) float64 { // 0 at the centre, 1 at the edge of an octagon of apothem r
		x, y := math.Abs(p.x-c.x), math.Abs(p.y-c.y)
		return math.Max(math.Max(x, y), (x+y)/math.Sqrt2)
	}
	return func(p pt) color.NRGBA {
		m := oct(p)
		if m > r {
			return color.NRGBA{}
		}
		if m > r-ow {
			return colOutline
		}
		if g := glyph(p); g.A != 0 {
			return g
		}
		return fill
	}
}

// spinnerBadge is a dark disc with an amber ring that is open at the top
// right, like a progress spinner.
func spinnerBadge(c pt, r, ow float64) painter {
	f := r - ow
	ringR, ringW := 0.58*f, 0.34*f
	gap := math.Pi / 4 // half-width of the opening, centred on -45 degrees
	return func(p pt) color.NRGBA {
		d := dist(p, c)
		if d > r {
			return color.NRGBA{}
		}
		if d > f {
			return colOutline
		}
		if math.Abs(d-ringR) <= ringW/2 {
			a := math.Atan2(p.y-c.y, p.x-c.x)
			da := math.Abs(math.Remainder(a-(-math.Pi/4), 2*math.Pi))
			if da > gap {
				return colAmber
			}
		}
		return colDisc
	}
}

// slash is the diagonal bar of a "muted" glyph. It leaves a gap in the fill
// colour on both sides so it reads on top of the glyph.
func slash(c pt, f float64, fill color.NRGBA, s float64) painter {
	a, b := pt{c.x - 0.85*f, c.y - 0.85*f}, pt{c.x + 0.85*f, c.y + 0.85*f}
	half := math.Max(0.15*f, 0.7)
	dark := gapColor(fill)
	return func(p pt) color.NRGBA {
		if segDist(p, a, b) <= half {
			return dark
		}
		return color.NRGBA{}
	}
}

func micGlyph(c pt, f float64, fill color.NRGBA, s float64) painter {
	th := 0.30 * f
	if s >= 32 {
		th = 0.24 * f
	}
	body := func(p pt) bool {
		return segDist(p, pt{c.x, c.y - 0.40*f}, pt{c.x, c.y - 0.02*f}) <= 0.34*f
	}
	cradle := func(p pt) bool {
		return p.y >= c.y-0.02*f && math.Abs(dist(p, pt{c.x, c.y - 0.02*f})-0.60*f) <= th/2
	}
	stem := func(p pt) bool {
		return math.Abs(p.x-c.x) <= th/2 && p.y >= c.y+0.5*f && p.y <= c.y+0.85*f
	}
	sl := slash(c, f, fill, s)
	return func(p pt) color.NRGBA {
		if g := sl(p); g.A != 0 {
			return g
		}
		if body(p) || cradle(p) || stem(p) {
			return colWhite
		}
		return color.NRGBA{}
	}
}

func headphonesGlyph(c pt, f float64, fill color.NRGBA, s float64) painter {
	th := 0.30 * f
	cy := c.y + 0.12*f
	band := func(p pt) bool {
		return p.y <= cy && math.Abs(dist(p, pt{c.x, cy})-0.62*f) <= th/2
	}
	cup := func(p pt) bool {
		for _, sg := range []float64{-1, 1} {
			x := c.x + sg*0.62*f
			if roundRect(p, x-0.16*f, cy-0.02*f, x+0.16*f, cy+0.5*f, 0.12*f) {
				return true
			}
		}
		return false
	}
	sl := slash(c, f, fill, s)
	return func(p pt) color.NRGBA {
		if g := sl(p); g.A != 0 {
			return g
		}
		if band(p) || cup(p) {
			return colWhite
		}
		return color.NRGBA{}
	}
}

// gapColor is the darker shade of a badge colour used beside the slash.
func gapColor(c color.NRGBA) color.NRGBA {
	return color.NRGBA{c.R / 3, c.G / 3, c.B / 3, 0xFF}
}
