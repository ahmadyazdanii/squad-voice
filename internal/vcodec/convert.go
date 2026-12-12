package vcodec

import (
	"image"
	"runtime"
	"sync"
)

// NV12ToRGBA converts a decoded picture to RGBA and scales it to the size of
// dst (bilinear for luma, nearest for chroma), using fixed-point BT.709
// limited-range math and all CPU cores for large images. dst's rectangle gives
// the output size; its alpha is set to 255.
func NV12ToRGBA(dst *image.RGBA, src Frame) {
	dw, dh := dst.Rect.Dx(), dst.Rect.Dy()
	sw, sh := src.Width&^1, src.Height&^1
	src.Width, src.Height = sw, sh
	if dw <= 0 || dh <= 0 || sw < 2 || sh < 2 ||
		src.YStride < sw || src.UVStride < sw&^1 ||
		len(src.Y) < src.YStride*(sh-1)+sw || len(src.UV) < src.UVStride*((sh+1)/2-1)+(sw&^1) {
		return
	}
	cols := columnTable(sw, dw)
	defer putColumns(cols)

	workers := runtime.GOMAXPROCS(0)
	if workers > 8 {
		workers = 8
	}
	if dw*dh < 64*1024 || workers < 2 {
		convertRows(dst, src, cols, 0, dh)
		return
	}
	band := (dh + workers - 1) / workers
	var wg sync.WaitGroup
	for y0 := 0; y0 < dh; y0 += band {
		y1 := y0 + band
		if y1 > dh {
			y1 = dh
		}
		wg.Add(1)
		go func(y0, y1 int) {
			defer wg.Done()
			convertRows(dst, src, cols, y0, y1)
		}(y0, y1)
	}
	wg.Wait()
}

// columns maps destination columns to source columns.
type columns struct {
	i0, i1 []int32 // source luma columns to blend
	frac   []int32 // weight of i1 in 1/256
	chroma []int32 // byte offset of the chroma pair (U) in a UV row
}

var columnPool sync.Pool

func columnTable(sw, dw int) *columns {
	c, _ := columnPool.Get().(*columns)
	if c == nil || cap(c.i0) < dw {
		c = &columns{i0: make([]int32, dw), i1: make([]int32, dw), frac: make([]int32, dw), chroma: make([]int32, dw)}
	}
	c.i0, c.i1, c.frac, c.chroma = c.i0[:dw], c.i1[:dw], c.frac[:dw], c.chroma[:dw]
	for x := 0; x < dw; x++ {
		i0, i1, f := axis(x, sw, dw)
		c.i0[x], c.i1[x], c.frac[x] = i0, i1, f
		near := i0
		if f >= 128 {
			near = i1
		}
		c.chroma[x] = (near >> 1) << 1
	}
	return c
}

func putColumns(c *columns) { columnPool.Put(c) }

// axis maps destination index d (of dn) to two source indices and a weight.
func axis(d, sn, dn int) (i0, i1, frac int32) {
	if sn == dn {
		return int32(d), int32(d), 0
	}
	pos := ((2*d+1)*sn*256)/(2*dn) - 128
	if pos < 0 {
		pos = 0
	}
	a := pos >> 8
	b := a + 1
	if b > sn-1 {
		b = sn - 1
	}
	if a > sn-1 {
		a = sn - 1
	}
	return int32(a), int32(b), int32(pos & 255)
}

func clamp8(v int32) uint8 {
	if uint32(v) > 255 {
		if v < 0 {
			return 0
		}
		return 255
	}
	return uint8(v)
}

func convertRows(dst *image.RGBA, src Frame, cols *columns, y0, y1 int) {
	sw, sh := src.Width, src.Height
	dw, dh := dst.Rect.Dx(), dst.Rect.Dy()
	for y := y0; y < y1; y++ {
		j0, j1, fy := axis(y, sh, dh)
		row0 := src.Y[int(j0)*src.YStride : int(j0)*src.YStride+sw]
		row1 := src.Y[int(j1)*src.YStride : int(j1)*src.YStride+sw]
		nearY := j0
		if fy >= 128 {
			nearY = j1
		}
		uv := src.UV[int(nearY>>1)*src.UVStride:]
		off := dst.PixOffset(dst.Rect.Min.X, dst.Rect.Min.Y+y)
		out := dst.Pix[off : off+dw*4]
		for x := 0; x < dw; x++ {
			a, b := cols.i0[x], cols.i1[x]
			fx := cols.frac[x]
			t0 := (int32(row0[a])*(256-fx) + int32(row0[b])*fx) >> 8
			t1 := (int32(row1[a])*(256-fx) + int32(row1[b])*fx) >> 8
			yy := ((t0*(256-fy) + t1*fy) >> 8) - 16
			ci := cols.chroma[x]
			u := int32(uv[ci]) - 128
			v := int32(uv[ci+1]) - 128
			c := 1192 * yy
			o := out[x*4 : x*4+4 : x*4+4]
			o[0] = clamp8((c + 1836*v) >> 10)
			o[1] = clamp8((c - 218*u - 546*v) >> 10)
			o[2] = clamp8((c + 2163*u) >> 10)
			o[3] = 255
		}
	}
}
