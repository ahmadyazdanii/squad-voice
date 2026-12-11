//go:build ignore

// Command gen draws the SquadVoice application icon and writes
//
//	assets/icon/icon.ico                    (multi-size, 32-bit alpha)
//	assets/icon/icon.png                    (256 px)
//	cmd/squadvoice/rsrc_windows_amd64.syso  (COFF resource object, group icon ID 1)
//
// Run from the repository root:
//
//	go run ./assets/icon/gen.go [-sheet contact-sheet.png]
//
// Everything is drawn with the standard library only: shapes are analytic
// (distance functions) and anti-aliased by supersampling. Small sizes use a
// simplified design with thicker strokes and no microphone.
package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
)

var sizes = []int{16, 20, 24, 32, 40, 48, 64, 128, 256}

var (
	colBG     = color.NRGBA{0x1A, 0x1D, 0x24, 0xFF}
	colBorder = color.NRGBA{0x2A, 0x2F, 0x3B, 0xFF}
	colBlue   = color.NRGBA{0x4D, 0x8D, 0xFF, 0xFF}
	colGreen  = color.NRGBA{0x3D, 0xD6, 0x8C, 0xFF}
)

type pt struct{ x, y float64 }

// segDist returns the distance from p to the segment a-b.
func segDist(p, a, b pt) float64 {
	dx, dy := b.x-a.x, b.y-a.y
	t := ((p.x-a.x)*dx + (p.y-a.y)*dy) / (dx*dx + dy*dy)
	t = math.Max(0, math.Min(1, t))
	return math.Hypot(p.x-(a.x+t*dx), p.y-(a.y+t*dy))
}

func capsule(p, a, b pt, r float64) bool { return segDist(p, a, b) <= r }

// roundRect reports whether p lies in the rounded rectangle [x0,x1]x[y0,y1].
func roundRect(p pt, x0, y0, x1, y1, r float64) bool {
	cx := math.Max(x0+r, math.Min(x1-r, p.x))
	cy := math.Max(y0+r, math.Min(y1-r, p.y))
	return math.Hypot(p.x-cx, p.y-cy) <= r
}

// design holds the geometry (unit square coordinates) for one size class.
type design struct {
	band, bandT float64 // headband centre radius and thickness
	cupHW       float64 // ear cup half width
	cupLen      float64 // ear cup length below the band centre line
	barW        float64 // sound bar width
	barDX       float64 // horizontal offset of the outer bars
	barH        [3]float64
	mic         bool
	border      bool
}

func designFor(size int) design {
	switch {
	case size <= 24:
		return design{band: 0.295, bandT: 0.135, cupHW: 0.125, cupLen: 0.30,
			barW: 0.12, barDX: 0, barH: [3]float64{0, 0.36, 0}}
	case size <= 48:
		return design{band: 0.30, bandT: 0.105, cupHW: 0.10, cupLen: 0.30,
			barW: 0.08, barDX: 0.12, barH: [3]float64{0.16, 0.34, 0.22}}
	default:
		return design{band: 0.30, bandT: 0.085, cupHW: 0.08, cupLen: 0.28,
			barW: 0.068, barDX: 0.11, barH: [3]float64{0.15, 0.32, 0.21},
			mic: true, border: size >= 64}
	}
}

const bandCY = 0.50 // vertical centre of the headband arc

// sample returns the colour of the icon at unit-square point p (alpha 0 or 255).
func (d design) sample(p pt) color.NRGBA {
	const m, rad = 0.02, 0.22 // margin and corner radius of the tile
	if !roundRect(p, m, m, 1-m, 1-m, rad) {
		return color.NRGBA{}
	}
	c := colBG
	if d.border {
		const bw = 0.012
		if !roundRect(p, m+bw, m+bw, 1-m-bw, 1-m-bw, rad-bw) {
			c = colBorder
		}
	}
	// Headband: upper half ring plus the ear cups.
	dist := math.Hypot(p.x-0.5, p.y-bandCY)
	if p.y <= bandCY && math.Abs(dist-d.band) <= d.bandT/2 {
		c = colBlue
	}
	for _, s := range []float64{-1, 1} {
		cx := 0.5 + s*d.band
		if capsule(p, pt{cx, bandCY}, pt{cx, bandCY + d.cupLen - d.cupHW}, d.cupHW) {
			c = colBlue
		}
	}
	if d.mic {
		r := 0.022
		a, b, e := pt{0.5 + d.band, bandCY + d.cupLen - d.cupHW}, pt{0.5 + d.band - 0.03, 0.855}, pt{0.60, 0.875}
		if capsule(p, a, b, r) || capsule(p, b, e, r) || math.Hypot(p.x-e.x, p.y-e.y) <= 0.04 {
			c = colBlue
		}
	}
	// Sound bars, vertically centred between the cups.
	for i, h := range d.barH {
		if h == 0 {
			continue
		}
		cx := 0.5 + float64(i-1)*d.barDX
		cy := bandCY + 0.08
		if roundRect(p, cx-d.barW/2, cy-h/2, cx+d.barW/2, cy+h/2, d.barW/2) {
			c = colGreen
		}
	}
	return c
}

// render draws the icon at the given pixel size with supersampling.
func render(size int) *image.NRGBA {
	d := designFor(size)
	ss := 8
	if size >= 128 {
		ss = 4
	}
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var r, g, b, a float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					p := pt{(float64(x) + (float64(sx)+0.5)/float64(ss)) / float64(size),
						(float64(y) + (float64(sy)+0.5)/float64(ss)) / float64(size)}
					c := d.sample(p)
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
			n := float64(ss * ss)
			img.SetNRGBA(x, y, color.NRGBA{uint8(r/a + 0.5), uint8(g/a + 0.5), uint8(b/a + 0.5), uint8(255*a/n + 0.5)})
		}
	}
	return img
}

func encodePNG(img image.Image) []byte {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// encodeDIB returns an ICO-style BMP payload (BITMAPINFOHEADER, bottom-up BGRA, AND mask).
func encodeDIB(img *image.NRGBA) []byte {
	n := img.Bounds().Dx()
	var buf bytes.Buffer
	le := func(v any) { binary.Write(&buf, binary.LittleEndian, v) }
	le(uint32(40))
	le(int32(n))
	le(int32(2 * n))
	le(uint16(1))
	le(uint16(32))
	le(uint32(0))
	le(uint32(0))
	le(int32(0))
	le(int32(0))
	le(uint32(0))
	le(uint32(0))
	for y := n - 1; y >= 0; y-- {
		for x := 0; x < n; x++ {
			c := img.NRGBAAt(x, y)
			buf.Write([]byte{c.B, c.G, c.R, c.A})
		}
	}
	buf.Write(make([]byte, ((n+31)/32*4)*n)) // AND mask, all opaque (alpha rules)
	return buf.Bytes()
}

type entry struct {
	size int
	data []byte
}

func buildEntries() []entry {
	var es []entry
	for _, s := range sizes {
		img := render(s)
		if s >= 64 {
			es = append(es, entry{s, encodePNG(img)})
		} else {
			es = append(es, entry{s, encodeDIB(img)})
		}
	}
	return es
}

func dim(s int) byte {
	if s >= 256 {
		return 0
	}
	return byte(s)
}

// buildICO writes a standard .ico file.
func buildICO(es []entry) []byte {
	var buf bytes.Buffer
	le := func(v any) { binary.Write(&buf, binary.LittleEndian, v) }
	le(uint16(0))
	le(uint16(1))
	le(uint16(len(es)))
	off := 6 + 16*len(es)
	for _, e := range es {
		buf.Write([]byte{dim(e.size), dim(e.size), 0, 0})
		le(uint16(1))
		le(uint16(32))
		le(uint32(len(e.data)))
		le(uint32(off))
		off += len(e.data)
	}
	for _, e := range es {
		buf.Write(e.data)
	}
	return buf.Bytes()
}

// buildGroup builds the RT_GROUP_ICON payload; icon i has resource ID i+1.
func buildGroup(es []entry) []byte {
	var buf bytes.Buffer
	le := func(v any) { binary.Write(&buf, binary.LittleEndian, v) }
	le(uint16(0))
	le(uint16(1))
	le(uint16(len(es)))
	for i, e := range es {
		buf.Write([]byte{dim(e.size), dim(e.size), 0, 0})
		le(uint16(1))
		le(uint16(32))
		le(uint32(len(e.data)))
		le(uint16(i + 1))
	}
	return buf.Bytes()
}

// buildSyso produces an amd64 COFF object with a .rsrc section holding the
// icons (RT_ICON, IDs 1..N) and one RT_GROUP_ICON with resource ID 1, which is
// the ID Gio loads for the window class icon (app/os_windows.go: iconID = 1).
func buildSyso(es []entry) []byte {
	const (
		rtIcon      = 3
		rtGroupIcon = 14
		lang        = 0x0409
	)
	type res struct {
		typ, id uint32
		data    []byte
	}
	var rs []res
	for i, e := range es {
		rs = append(rs, res{rtIcon, uint32(i + 1), e.data})
	}
	rs = append(rs, res{rtGroupIcon, 1, buildGroup(es)})

	nIcons := len(es)
	// Layout: root dir | type dirs | name dirs | data entries | data.
	const dirSz, entSz, dataEntSz = 16, 8, 16
	rootOff := 0
	iconTypeOff := rootOff + dirSz + 2*entSz
	groupTypeOff := iconTypeOff + dirSz + nIcons*entSz
	// Name dirs: the group's first, then one per icon.
	groupNameOff := groupTypeOff + dirSz + entSz
	iconNameBase := groupNameOff + dirSz + entSz
	// name dir for icon i, lang dir for each resource follows all name dirs
	nameOff := func(i int) int {
		if i == nIcons {
			return groupNameOff
		}
		return iconNameBase + i*(dirSz+entSz)
	}
	dataEntBase := iconNameBase + nIcons*(dirSz+entSz)
	dataEntOff := func(i int) int { return dataEntBase + i*dataEntSz }
	dataBase := dataEntBase + len(rs)*dataEntSz

	sec := make([]byte, dataBase)
	put32 := func(off int, v uint32) { binary.LittleEndian.PutUint32(sec[off:], v) }
	put16 := func(off int, v uint16) { binary.LittleEndian.PutUint16(sec[off:], v) }
	dir := func(off, nID int) { put16(off+14, uint16(nID)) }
	ent := func(off int, id uint32, target int, sub bool) {
		put32(off, id)
		v := uint32(target)
		if sub {
			v |= 0x80000000
		}
		put32(off+4, v)
	}

	dir(rootOff, 2)
	ent(rootOff+dirSz, rtIcon, iconTypeOff, true)
	ent(rootOff+dirSz+entSz, rtGroupIcon, groupTypeOff, true)
	dir(iconTypeOff, nIcons)
	for i := 0; i < nIcons; i++ {
		ent(iconTypeOff+dirSz+i*entSz, rs[i].id, nameOff(i), true)
	}
	dir(groupTypeOff, 1)
	ent(groupTypeOff+dirSz, rs[nIcons].id, nameOff(nIcons), true)

	var relocs []uint32
	var blob []byte
	for i := range rs {
		dir(nameOff(i), 1)
		ent(nameOff(i)+dirSz, lang, dataEntOff(i), false)
	}
	for i, r := range rs {
		for len(blob)%4 != 0 {
			blob = append(blob, 0)
		}
		off := dataBase + len(blob)
		de := dataEntOff(i)
		put32(de, uint32(off)) // RVA, relocated against the section symbol
		put32(de+4, uint32(len(r.data)))
		put32(de+8, 1252)
		relocs = append(relocs, uint32(de))
		blob = append(blob, r.data...)
	}
	sec = append(sec, blob...)
	for len(sec)%4 != 0 {
		sec = append(sec, 0)
	}

	var out bytes.Buffer
	le := func(v any) { binary.Write(&out, binary.LittleEndian, v) }
	const hdrSz, secHdrSz = 20, 40
	rawPtr := hdrSz + secHdrSz
	relocPtr := rawPtr + len(sec)
	symPtr := relocPtr + 10*len(relocs)
	le(uint16(0x8664))
	le(uint16(1))
	le(uint32(0))
	le(uint32(symPtr))
	le(uint32(2)) // section symbol + aux record
	le(uint16(0))
	le(uint16(0))
	out.Write([]byte{'.', 'r', 's', 'r', 'c', 0, 0, 0})
	le(uint32(0))
	le(uint32(0))
	le(uint32(len(sec)))
	le(uint32(rawPtr))
	le(uint32(relocPtr))
	le(uint32(0))
	le(uint16(len(relocs)))
	le(uint16(0))
	le(uint32(0x40000040)) // initialized data, readable
	out.Write(sec)
	for _, r := range relocs {
		le(r)
		le(uint32(0)) // symbol index 0 = .rsrc
		le(uint16(3)) // IMAGE_REL_AMD64_ADDR32NB
	}
	out.Write([]byte{'.', 'r', 's', 'r', 'c', 0, 0, 0})
	le(uint32(0))
	le(uint16(1))
	le(uint16(0))
	out.WriteByte(3) // IMAGE_SYM_CLASS_STATIC
	out.WriteByte(1) // one aux record
	le(uint32(len(sec)))
	le(uint16(len(relocs)))
	le(uint16(0))
	le(uint32(0))
	le(uint16(0))
	out.Write([]byte{0, 0, 0, 0})
	le(uint32(4)) // empty string table
	return out.Bytes()
}

// contactSheet shows each size at 1:1 and enlarged (nearest neighbour) on dark and light backgrounds.
func contactSheet(path string) error {
	const pad = 16
	scale := func(s int) int {
		if s >= 128 {
			return 1
		}
		return 128 / s
	}
	colW := make([]int, len(sizes))
	total := pad
	for i, s := range sizes {
		colW[i] = max(s, s*scale(s))
		total += colW[i] + pad
	}
	panelH := pad + 256 + pad + 256 + pad
	img := image.NewNRGBA(image.Rect(0, 0, total, 2*panelH))
	bgs := []color.NRGBA{{0x0E, 0x10, 0x14, 255}, {0xF2, 0xF3, 0xF5, 255}}
	for p, bg := range bgs {
		top := p * panelH
		draw.Draw(img, image.Rect(0, top, total, top+panelH), &image.Uniform{bg}, image.Point{}, draw.Src)
		x := pad
		for i, s := range sizes {
			src := render(s)
			// 1:1 row
			draw.Draw(img, image.Rect(x, top+pad, x+s, top+pad+s), src, image.Point{}, draw.Over)
			// enlarged row (nearest neighbour)
			k := scale(s)
			y0 := top + pad + 256 + pad
			for yy := 0; yy < s*k; yy++ {
				for xx := 0; xx < s*k; xx++ {
					c := src.NRGBAAt(xx/k, yy/k)
					if c.A == 0 {
						continue
					}
					dst := image.Rect(x+xx, y0+yy, x+xx+1, y0+yy+1)
					draw.Draw(img, dst, &image.Uniform{c}, image.Point{}, draw.Over)
				}
			}
			x += colW[i] + pad
		}
	}
	return os.WriteFile(path, encodePNG(img), 0o644)
}

func main() {
	sheet := flag.String("sheet", "", "optional path for a contact sheet PNG")
	flag.Parse()
	es := buildEntries()
	write := func(path string, data []byte) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			panic(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			panic(err)
		}
		fmt.Println("wrote", path, len(data), "bytes")
	}
	write("assets/icon/icon.ico", buildICO(es))
	write("assets/icon/icon.png", encodePNG(render(256)))
	write("cmd/squadvoice/rsrc_windows_amd64.syso", buildSyso(es))
	if *sheet != "" {
		if err := contactSheet(*sheet); err != nil {
			panic(err)
		}
		fmt.Println("wrote", *sheet)
	}
}
