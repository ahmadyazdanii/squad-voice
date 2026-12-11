package vcodec

import (
	"bytes"
	"math/rand"
	"testing"
)

// x264 High profile level 4.0 SPS for 1920x1080 (1088 coded rows, cropped).
var sps1080 = []byte{0x67, 0x64, 0x00, 0x28, 0xAC, 0xD9, 0x40, 0x78, 0x02, 0x27, 0xE5, 0xC0, 0x44, 0x00, 0x00, 0x03, 0x00, 0x04, 0x00, 0x00, 0x03, 0x00, 0xF0, 0x3C, 0x60, 0xC6, 0x58}

// bitWriter builds small test streams.
type bitWriter struct {
	b []byte
	n int
}

func (w *bitWriter) bit(v uint32) {
	if w.n%8 == 0 {
		w.b = append(w.b, 0)
	}
	if v != 0 {
		w.b[len(w.b)-1] |= 0x80 >> uint(w.n%8)
	}
	w.n++
}

func (w *bitWriter) bits(v uint32, n int) {
	for i := n - 1; i >= 0; i-- {
		w.bit(v >> uint(i) & 1)
	}
}

func (w *bitWriter) ue(v uint32) {
	v++
	n := 0
	for t := v; t > 1; t >>= 1 {
		n++
	}
	w.bits(0, n)
	w.bits(v, n+1)
}

// baselineSPS makes a Baseline profile SPS for the given macroblock counts.
func baselineSPS(mbW, mbH uint32) []byte {
	w := &bitWriter{}
	w.ue(0) // sps id
	w.ue(0) // log2_max_frame_num_minus4
	w.ue(2) // poc type 2
	w.ue(1) // max_num_ref_frames
	w.bit(0)
	w.ue(mbW - 1)
	w.ue(mbH - 1)
	w.bit(1) // frame_mbs_only
	w.bit(1) // direct_8x8
	w.bit(0) // no cropping
	w.bit(0) // no vui
	w.bit(1) // stop bit
	return append([]byte{0x67, 0x42, 0x00, 0x1F}, w.b...)
}

func TestParseSPS(t *testing.T) {
	info, err := parseSPS(sps1080)
	if err != nil {
		t.Fatal(err)
	}
	if info.Width != 1920 || info.Height != 1080 || info.Profile != 100 {
		t.Errorf("got %+v", info)
	}
	for _, tc := range []struct {
		mw, mh uint32
		w, h   int
	}{{40, 30, 640, 480}, {120, 68, 1920, 1088}, {1024, 1024, 16384, 16384}} {
		i, err := parseSPS(baselineSPS(tc.mw, tc.mh))
		if err != nil || i.Width != tc.w || i.Height != tc.h {
			t.Errorf("baseline %dx%d mbs: %+v %v", tc.mw, tc.mh, i, err)
		}
	}
}

func TestStreamSize(t *testing.T) {
	au := append(append([]byte{}, startCode...), sps1080...)
	au = append(au, 0, 0, 0, 1, 0x68, 0xEB, 0xE3, 0xCB, 0x22, 0xC0)
	w, h, ok := StreamSize(au)
	if !ok || w != 1920 || h != 1080 {
		t.Errorf("got %d %d %v", w, h, ok)
	}
	if _, _, ok := StreamSize([]byte{0, 0, 1, 0x41, 1, 2, 3}); ok {
		t.Error("non-SPS stream reported a size")
	}
	// A truncated SPS is reported as invalid (-1) so callers reject it.
	bad := append([]byte{0, 0, 0, 1}, sps1080[:6]...)
	if w, h, ok := StreamSize(bad); !ok || w != -1 || h != -1 {
		t.Errorf("truncated SPS: %d %d %v", w, h, ok)
	}
}

func TestParseSPSGarbageNeverPanics(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	buf := make([]byte, 64)
	for i := 0; i < 20000; i++ {
		n := 5 + rng.Intn(len(buf)-5)
		rng.Read(buf[:n])
		buf[0] = 0x67
		parseSPS(buf[:n])
		StreamSize(buf[:n])
		inspect(buf[:n])
	}
}

func TestInspectAndParameterSets(t *testing.T) {
	sps := []byte{0x67, 0x42, 0x00, 0x1F, 0xAA}
	pps := []byte{0x68, 0xCE, 0x3C, 0x80}
	idr := []byte{0x65, 0x88, 0x84, 0x00}
	p := []byte{0x41, 0x9A, 0x01}
	join := func(parts ...[]byte) []byte {
		var out []byte
		for i, p := range parts {
			if i%2 == 0 {
				out = append(out, 0, 0, 0, 1)
			} else {
				out = append(out, 0, 0, 1)
			}
			out = append(out, p...)
		}
		return out
	}
	full := join(sps, pps, idr)
	if !IsKeyframe(full) || !HasParameterSets(full) {
		t.Error("full IDR access unit not recognised")
	}
	bare := join(idr)
	if !IsKeyframe(bare) || HasParameterSets(bare) {
		t.Error("bare IDR misclassified")
	}
	if IsKeyframe(join(p)) {
		t.Error("P slice classified as keyframe")
	}
	ps := parameterSets(full)
	want := append(append(append(append([]byte{}, startCode...), sps...), startCode...), pps...)
	if !bytes.Equal(ps, want) {
		t.Errorf("parameterSets = %x, want %x", ps, want)
	}
	fixed := withParameterSets(bare, ps)
	if !HasParameterSets(fixed) || !IsKeyframe(fixed) {
		t.Error("withParameterSets did not add SPS/PPS")
	}
	if !bytes.Equal(withParameterSets(full, ps), full) {
		t.Error("withParameterSets changed an access unit that already had them")
	}
	// An access unit delimiter must stay first.
	aud := append([]byte{0, 0, 0, 1, 0x09, 0xF0}, bare...)
	got := withParameterSets(aud, ps)
	if !bytes.HasPrefix(got, []byte{0, 0, 0, 1, 0x09, 0xF0}) || !HasParameterSets(got) {
		t.Errorf("AUD handling wrong: %x", got)
	}
	if isAnnexB([]byte{1, 2, 3, 4}) || !isAnnexB(full) {
		t.Error("isAnnexB wrong")
	}
}
