package vcodec

import (
	"errors"
	"testing"
	"time"
)

// escape inserts emulation prevention bytes, as an encoder does.
func escape(b []byte) []byte {
	var out []byte
	zeros := 0
	for _, c := range b {
		if zeros >= 2 && c <= 3 {
			out = append(out, 3)
			zeros = 0
		}
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
		out = append(out, c)
	}
	return out
}

// cropSPS makes a Baseline SPS of mbW x mbH macroblocks cropped on the right
// and bottom by cropR and cropB crop units (2 pixels each for 4:2:0).
func cropSPS(mbW, mbH, cropR, cropB uint32) []byte {
	w := &bitWriter{}
	w.ue(0)
	w.ue(0)
	w.ue(2)
	w.ue(1)
	w.bit(0)
	w.ue(mbW - 1)
	w.ue(mbH - 1)
	w.bit(1) // frame_mbs_only
	w.bit(1)
	if cropR+cropB > 0 {
		w.bit(1)
		w.ue(0)
		w.ue(cropR)
		w.ue(0)
		w.ue(cropB)
	} else {
		w.bit(0)
	}
	w.bit(0)
	w.bit(1)
	return append([]byte{0x67}, escape(append([]byte{0x42, 0x00, 0x1F}, w.b...))...)
}

func annexB(nals ...[]byte) []byte {
	var o []byte
	for _, n := range nals {
		o = append(append(o, startCode...), n...)
	}
	return o
}

var (
	testPPS = []byte{0x68, 0xCE, 0x3C, 0x80}
	testIDR = []byte{0x65, 0x88, 0x84, 0x00}
)

// subsetSPS is a NAL of type 15 carrying a (hostile) big picture size.
func subsetSPS() []byte {
	n := cropSPS(256, 144, 0, 0)
	n[0] = 0x6F // nal_ref_idc 3, type 15
	return n
}

func TestCheckStreamAcceptsEverySizeOurEncoderMakes(t *testing.T) {
	sizes := [][2]int{{1920, 1080}, {1920, 1088}, {1280, 720}, {854, 480}, {640, 360}, {320, 180}, {16, 16}, {1918, 1086}, {1366, 768}, {1600, 900}}
	for _, s := range sizes {
		w, h := s[0], s[1]
		mbW, mbH := uint32((w+15)/16), uint32((h+15)/16)
		cropR, cropB := uint32((int(mbW)*16-w)/2), uint32((int(mbH)*16-h)/2)
		sps := cropSPS(mbW, mbH, cropR, cropB)
		info, err := parseSPS(sps)
		if err != nil || info.Width != w || info.Height != h {
			t.Fatalf("%dx%d: parsed %+v, %v", w, h, info, err)
		}
		if err := CheckStream(annexB(sps, testPPS, testIDR)); err != nil {
			t.Errorf("%dx%d (coded %dx%d) refused: %v", w, h, info.CodedW, info.CodedH, err)
		}
	}
	// The real x264 1080p SPS used elsewhere in the tests.
	if err := CheckStream(annexB(sps1080, testPPS, testIDR)); err != nil {
		t.Errorf("x264 1920x1080: %v", err)
	}
	if err := CheckStream(annexB(testIDR)); err != nil {
		t.Errorf("a unit without an SPS is not the guard's business: %v", err)
	}
}

func TestCheckStreamRefuses(t *testing.T) {
	small := cropSPS(40, 30, 0, 0)
	for name, au := range map[string][]byte{
		"plain 4096x2304":               annexB(cropSPS(256, 144, 0, 0), testPPS, testIDR),
		"4096x2304 cropped to 640x480":  annexB(cropSPS(256, 144, (4096-640)/2, (2304-480)/2), testPPS, testIDR),
		"8192x8192 cropped to 640x480":  annexB(cropSPS(512, 512, (8192-640)/2, (8192-480)/2), testPPS, testIDR),
		"small SPS, then 4096x2304":     annexB(small, cropSPS(256, 144, 0, 0), testPPS, testIDR),
		"small, big, small":             annexB(small, cropSPS(512, 512, 0, 0), small, testPPS),
		"subset SPS":                    annexB(small, subsetSPS(), testPPS),
		"subset SPS first":              annexB(subsetSPS(), small, testPPS),
		"coded 1936 wide":               annexB(cropSPS(121, 68, 8, 0), testPPS, testIDR),
		"coded 1104 high, cropped 1088": annexB(cropSPS(120, 69, 0, 8), testPPS, testIDR),
		"truncated SPS":                 annexB(sps1080[:6], testPPS),
		"second SPS truncated":          annexB(small, sps1080[:6]),
	} {
		if err := CheckStream(au); !errors.Is(err, ErrBadStream) {
			t.Errorf("%s: %v, want ErrBadStream", name, err)
		}
	}
}

func TestValidCodedSize(t *testing.T) {
	for _, c := range []struct {
		w, h int
		ok   bool
	}{{1920, 1088, true}, {1920, 1080, true}, {16, 16, true}, {1936, 1088, false}, {1920, 1104, false}, {0, 16, false}, {16, 0, false}, {4096, 2304, false}} {
		if got := validCodedSize(c.w, c.h); got != c.ok {
			t.Errorf("%dx%d: %v", c.w, c.h, got)
		}
	}
}

func TestParseSPSReportsTheCodedSize(t *testing.T) {
	i, err := parseSPS(sps1080)
	if err != nil || i.CodedW != 1920 || i.CodedH != 1088 || i.Width != 1920 || i.Height != 1080 {
		t.Fatalf("%+v %v", i, err)
	}
}

func TestRebuildLimiter(t *testing.T) {
	var l rebuildLimiter
	t0 := time.Unix(1000, 0)
	// Recovering after loss: rebuilds are not delayed while a picture follows.
	for i := 0; i < 50; i++ {
		now := t0.Add(time.Duration(i) * time.Millisecond)
		if !l.allow(now) {
			t.Fatalf("rebuild %d refused although pictures came in between", i)
		}
		l.picture()
	}
	// A stream that never gives a picture: three at once, then one per second.
	for i := 0; i < freeRebuilds; i++ {
		if !l.allow(t0.Add(time.Duration(i) * time.Millisecond)) {
			t.Fatalf("free rebuild %d refused", i)
		}
	}
	for i := 0; i < 100; i++ {
		if l.allow(t0.Add(10*time.Millisecond + time.Duration(i)*5*time.Millisecond)) {
			t.Fatal("a rebuild within the backoff was allowed")
		}
	}
	if !l.allow(t0.Add(freeRebuildsGap())) {
		t.Fatal("no rebuild after the backoff")
	}
	if l.allow(t0.Add(freeRebuildsGap() + 900*time.Millisecond)) {
		t.Fatal("two rebuilds within a second")
	}
	l.picture()
	if !l.allow(t0.Add(freeRebuildsGap() + 901*time.Millisecond)) {
		t.Fatal("still delayed after a picture")
	}
}

func freeRebuildsGap() time.Duration { return 2*time.Millisecond + rebuildBackoff }
