package screen

import (
	"bytes"
	"testing"
)

func TestFitSize(t *testing.T) {
	tests := []struct {
		name                   string
		sw, sh, mw, mh, ww, wh int
	}{
		{"no limit", 1920, 1080, 0, 0, 1920, 1080},
		{"fits", 1280, 720, 1920, 1080, 1280, 720},
		{"never upscale", 640, 360, 1920, 1080, 640, 360},
		{"1440p to 1080p", 2560, 1440, 1920, 1080, 1920, 1080},
		{"4k to 720p", 3840, 2160, 1280, 720, 1280, 720},
		{"ultrawide", 3440, 1440, 1920, 1080, 1920, 802},
		{"portrait window", 800, 1200, 1920, 1080, 720, 1080},
		{"odd source", 1001, 601, 0, 0, 1000, 600},
		{"tiny clamps", 10, 10, 0, 0, 16, 16},
		{"width only", 2000, 1000, 1000, 0, 1000, 500},
	}
	for _, tc := range tests {
		w, h := FitSize(tc.sw, tc.sh, tc.mw, tc.mh)
		if w != tc.ww || h != tc.wh {
			t.Errorf("%s: FitSize(%d,%d,%d,%d) = %dx%d, want %dx%d", tc.name, tc.sw, tc.sh, tc.mw, tc.mh, w, h, tc.ww, tc.wh)
		}
		if w%2 != 0 || h%2 != 0 {
			t.Errorf("%s: odd output %dx%d", tc.name, w, h)
		}
	}
	if w, h := FitSize(0, 100, 0, 0); w != 0 || h != 0 {
		t.Errorf("zero source gave %dx%d", w, h)
	}
}

func TestSyntheticSource(t *testing.T) {
	s := NewSyntheticSource(321, 181) // odd sizes are rounded down
	if s.W != 320 || s.H != 180 {
		t.Fatalf("size %dx%d", s.W, s.H)
	}
	a := s.Fill(nil, 0)
	if len(a) != NV12Size(320, 180) {
		t.Fatalf("len %d", len(a))
	}
	b := s.Fill(nil, 5)
	if bytes.Equal(a, b) {
		t.Error("moving source produced identical frames")
	}
	s.Static = true
	c := s.Fill(nil, 0)
	d := s.Fill(nil, 99)
	if !bytes.Equal(c, d) {
		t.Error("static source changed")
	}
	if !bytes.Equal(a, c) {
		t.Error("static frame differs from frame 0")
	}
}

func TestLUIDUint64(t *testing.T) {
	l := LUID{Low: 0x1234, High: 1}
	if l.Uint64() != 0x100001234 {
		t.Errorf("got %#x", l.Uint64())
	}
}
