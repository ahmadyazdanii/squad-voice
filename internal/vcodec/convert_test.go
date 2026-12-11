package vcodec

import (
	"image"
	"testing"
)

func solidNV12(w, h int, y, u, v byte) Frame {
	f := Frame{Width: w, Height: h, YStride: w, UVStride: w, Y: make([]byte, w*h), UV: make([]byte, w*h/2)}
	for i := range f.Y {
		f.Y[i] = y
	}
	for i := 0; i < len(f.UV); i += 2 {
		f.UV[i], f.UV[i+1] = u, v
	}
	return f
}

func TestNV12ToRGBAColors(t *testing.T) {
	cases := []struct {
		name    string
		y, u, v byte
		r, g, b int
	}{
		{"black", 16, 128, 128, 0, 0, 0},
		{"white", 235, 128, 128, 255, 255, 255},
		{"red", 63, 102, 240, 255, 0, 0},
		{"green", 173, 42, 26, 0, 255, 0},
		{"blue", 32, 240, 118, 0, 0, 255},
	}
	for _, tc := range cases {
		dst := image.NewRGBA(image.Rect(0, 0, 32, 32))
		NV12ToRGBA(dst, solidNV12(32, 32, tc.y, tc.u, tc.v))
		p := dst.Pix[(16*32+16)*4:]
		near := func(a uint8, b int) bool { d := int(a) - b; return d >= -3 && d <= 3 }
		if !near(p[0], tc.r) || !near(p[1], tc.g) || !near(p[2], tc.b) || p[3] != 255 {
			t.Errorf("%s: got %v want (%d,%d,%d,255)", tc.name, p[:4], tc.r, tc.g, tc.b)
		}
	}
}

func TestNV12ToRGBAScaleAndStride(t *testing.T) {
	// Padded strides must be honoured and scaling must keep the colour.
	src := solidNV12(64, 48, 235, 128, 128)
	padded := Frame{Width: 64, Height: 48, YStride: 96, UVStride: 96, Y: make([]byte, 96*48), UV: make([]byte, 96*24)}
	for y := 0; y < 48; y++ {
		copy(padded.Y[y*96:], src.Y[y*64:(y+1)*64])
	}
	for y := 0; y < 24; y++ {
		copy(padded.UV[y*96:], src.UV[y*64:(y+1)*64])
	}
	for _, sz := range [][2]int{{64, 48}, {32, 24}, {200, 150}, {17, 9}} {
		dst := image.NewRGBA(image.Rect(0, 0, sz[0], sz[1]))
		NV12ToRGBA(dst, padded)
		for i := 0; i < len(dst.Pix); i += 4 {
			if dst.Pix[i] < 252 || dst.Pix[i+3] != 255 {
				t.Fatalf("%v: pixel %d = %v", sz, i/4, dst.Pix[i:i+4])
			}
		}
	}
}

func TestNV12ToRGBAParallelMatchesSerial(t *testing.T) {
	f := solidNV12(640, 360, 100, 90, 160)
	for i := range f.Y {
		f.Y[i] = byte(i * 7)
	}
	big := image.NewRGBA(image.Rect(0, 0, 500, 300)) // parallel path
	NV12ToRGBA(big, f)
	ref := image.NewRGBA(big.Rect)
	cols := columnTable(f.Width, 500)
	convertRows(ref, f, cols, 0, 300)
	for i := range ref.Pix {
		if ref.Pix[i] != big.Pix[i] {
			t.Fatalf("parallel result differs at byte %d", i)
		}
	}
}

func TestNV12ToRGBARejectsBadInput(t *testing.T) {
	dst := image.NewRGBA(image.Rect(0, 0, 8, 8))
	NV12ToRGBA(dst, Frame{Width: 64, Height: 64, YStride: 64, UVStride: 64, Y: make([]byte, 10), UV: nil}) // too short: no panic
	NV12ToRGBA(dst, Frame{})
	NV12ToRGBA(image.NewRGBA(image.Rect(0, 0, 0, 0)), solidNV12(16, 16, 16, 128, 128))
}

func benchConvert(b *testing.B, sw, sh, dw, dh int) {
	f := solidNV12(sw, sh, 120, 100, 150)
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	b.SetBytes(int64(dw * dh * 4))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		NV12ToRGBA(dst, f)
	}
}

func BenchmarkNV12ToRGBA1080To720(b *testing.B)  { benchConvert(b, 1920, 1080, 1280, 720) }
func BenchmarkNV12ToRGBA1080To1080(b *testing.B) { benchConvert(b, 1920, 1080, 1920, 1080) }
func BenchmarkNV12ToRGBA720To540(b *testing.B)   { benchConvert(b, 1280, 720, 960, 540) }
