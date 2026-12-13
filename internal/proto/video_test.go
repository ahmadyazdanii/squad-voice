package proto

import (
	"bytes"
	"slices"
	"testing"
)

func TestCapsRoundTrip(t *testing.T) {
	c := Caps{Bits: CapScreenShare | CapMayShare, Reason: ShareBusy}
	b := AppendCaps(nil, c)
	if len(b) != CapsLen || b[0] != MsgCaps {
		t.Fatalf("bad encoding % x", b)
	}
	got, err := ParseCaps(b)
	if err != nil || got != c {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, bad := range [][]byte{nil, b[:5], append(b[:6:6], 0), append([]byte{MsgWatch}, b[1:]...)} {
		if _, err := ParseCaps(bad); err == nil {
			t.Fatalf("accepted % x", bad)
		}
	}
}

func TestShareStateRoundTrip(t *testing.T) {
	s := ShareState{Flags: ShareActive | SharePaused, Stream: 7, Width: 1920, Height: 1080, FPS: 30, Quality: 3}
	b := AppendShareState(nil, s)
	if len(b) != ShareStateLen {
		t.Fatalf("length %d", len(b))
	}
	got, err := ParseShareState(b)
	if err != nil || got != s {
		t.Fatalf("got %+v, %v", got, err)
	}
	if !got.Active() || !got.Paused() {
		t.Fatal("flag helpers")
	}
	if _, err := ParseShareState(b[:8]); err == nil {
		t.Fatal("short accepted")
	}
	if _, err := ParseShareState(append(b[:9:9], 0)); err == nil {
		t.Fatal("long accepted")
	}
}

func TestShareStateValid(t *testing.T) {
	ok := ShareState{Flags: ShareActive, Width: 1280, Height: 720, FPS: 30}
	if !ok.Valid() {
		t.Fatal("valid state rejected")
	}
	cases := map[string]func(*ShareState){
		"narrow":       func(s *ShareState) { s.Width = 14 },
		"wide":         func(s *ShareState) { s.Width = 1922 },
		"odd width":    func(s *ShareState) { s.Width = 1281 },
		"short":        func(s *ShareState) { s.Height = 0 },
		"tall":         func(s *ShareState) { s.Height = 1090 },
		"odd height":   func(s *ShareState) { s.Height = 721 },
		"no fps":       func(s *ShareState) { s.FPS = 0 },
		"too fast":     func(s *ShareState) { s.FPS = 31 },
		"max is valid": nil,
	}
	for name, mut := range cases {
		s := ok
		if mut == nil {
			s.Width, s.Height, s.FPS = MaxShareWidth, MaxShareHeight, MaxShareFPS
			if !s.Valid() {
				t.Fatalf("%s rejected", name)
			}
			continue
		}
		mut(&s)
		if s.Valid() {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestWatchRoundTrip(t *testing.T) {
	for _, w := range []Watch{{3, true}, {9, false}} {
		got, err := ParseWatch(AppendWatch(nil, w))
		if err != nil || got != w {
			t.Fatalf("got %+v, %v", got, err)
		}
	}
	for _, bad := range [][]byte{nil, {MsgWatch, 1}, {MsgWatch, 1, 2}, {MsgWatch, 1, 1, 0}, {MsgPing, 1, 1}} {
		if _, err := ParseWatch(bad); err == nil {
			t.Fatalf("accepted % x", bad)
		}
	}
}

func TestVideoRoundTrip(t *testing.T) {
	h := VideoHeader{Stream: 9, Seq: 65535, Frame: 4, Frag: 2, Frags: 3, Flags: VideoKeyframe, TS: 0xDEADBEEF}
	data := bytes.Repeat([]byte{0xAB}, MaxVideoChunk)

	c := AppendVideoC2S(nil, h, data)
	if len(c) != VideoC2SHeaderLen+MaxVideoChunk {
		t.Fatalf("c2s length %d", len(c))
	}
	gh, gd, err := ParseVideoC2S(c)
	if err != nil || gh != h || !bytes.Equal(gd, data) {
		t.Fatalf("c2s got %+v %v", gh, err)
	}

}

func TestVideoRejects(t *testing.T) {
	good := VideoHeader{Stream: 1, Seq: 1, Frame: 1, Frag: 0, Frags: 1}
	cases := []struct {
		name string
		h    VideoHeader
		data []byte
	}{
		{"frag equals frags", VideoHeader{Frag: 3, Frags: 3}, []byte{1}},
		{"frag above frags", VideoHeader{Frag: 9, Frags: 3}, []byte{1}},
		{"zero frags", VideoHeader{Frags: 0}, []byte{1}},
		{"too many frags", VideoHeader{Frags: MaxVideoFrags + 1}, []byte{1}},
		{"empty data", good, nil},
		{"oversize data", good, make([]byte, MaxVideoChunk+1)},
	}
	for _, tc := range cases {
		if _, _, err := ParseVideoC2S(AppendVideoC2S(nil, tc.h, tc.data)); err == nil {
			t.Fatalf("c2s %s accepted", tc.name)
		}
	}
	// boundary values that must pass
	for _, h := range []VideoHeader{{Frag: 0, Frags: 1}, {Frag: MaxVideoFrags - 1, Frags: MaxVideoFrags}} {
		if _, _, err := ParseVideoC2S(AppendVideoC2S(nil, h, []byte{1})); err != nil {
			t.Fatalf("%+v rejected: %v", h, err)
		}
	}
	// header only, wrong type, short
	hdr := AppendVideoC2S(nil, good, []byte{1})
	for _, bad := range [][]byte{nil, hdr[:VideoC2SHeaderLen], hdr[:3], append([]byte{MsgVoiceC2S}, hdr[1:]...)} {
		if _, _, err := ParseVideoC2S(bad); err == nil {
			t.Fatalf("c2s accepted % x", bad)
		}
	}
}

func TestViewerFeedbackRoundTrip(t *testing.T) {
	f := ViewerFeedback{Sharer: 2, Stream: 3, Flags: FeedbackKeyframe, Loss: LossUnknown, RecvKbps: 1234, Nacks: []uint16{1, 65535, 700}}
	b := AppendViewerFeedback(nil, f)
	if len(b) != FeedbackHeaderLen+6 {
		t.Fatalf("length %d", len(b))
	}
	got, err := ParseViewerFeedback(b, nil)
	if err != nil || got.Sharer != 2 || got.Stream != 3 || got.Flags != 1 || got.Loss != 255 ||
		got.RecvKbps != 1234 || !slices.Equal(got.Nacks, f.Nacks) {
		t.Fatalf("got %+v, %v", got, err)
	}
	// reuse of caller storage
	store := make([]uint16, 0, MaxNacks)
	got, err = ParseViewerFeedback(b, store)
	if err != nil || &got.Nacks[0] != &store[:1][0] {
		t.Fatal("did not reuse the caller's slice")
	}
}

func TestSharerFeedbackRoundTrip(t *testing.T) {
	f := SharerFeedback{Stream: 3, Flags: FeedbackKeyframe, Viewers: 4, WorstLoss: 12, BudgetKbps: 2500, Nacks: []uint16{9, 10}}
	b := AppendSharerFeedback(nil, f)
	got, err := ParseSharerFeedback(b, nil)
	if err != nil || got.Stream != 3 || got.Flags != 1 || got.Viewers != 4 || got.WorstLoss != 12 ||
		got.BudgetKbps != 2500 || !slices.Equal(got.Nacks, f.Nacks) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestFeedbackBounds(t *testing.T) {
	many := make([]uint16, MaxNacks+10)
	for i := range many {
		many[i] = uint16(i)
	}
	// Append truncates to MaxNacks
	vb := AppendViewerFeedback(nil, ViewerFeedback{Nacks: many})
	if len(vb) != FeedbackHeaderLen+2*MaxNacks {
		t.Fatalf("viewer length %d", len(vb))
	}
	if f, err := ParseViewerFeedback(vb, nil); err != nil || len(f.Nacks) != MaxNacks {
		t.Fatalf("%v %d", err, len(f.Nacks))
	}
	sb := AppendSharerFeedback(nil, SharerFeedback{Nacks: many})
	if f, err := ParseSharerFeedback(sb, nil); err != nil || len(f.Nacks) != MaxNacks {
		t.Fatalf("%v %d", err, len(f.Nacks))
	}

	// Parse rejects n > 64 and any length mismatch.
	for _, tc := range []struct {
		parse func([]byte) error
		mk    func(nacks []uint16) []byte
	}{
		{func(b []byte) error { _, err := ParseViewerFeedback(b, nil); return err },
			func(n []uint16) []byte { return AppendViewerFeedback(nil, ViewerFeedback{Nacks: n}) }},
		{func(b []byte) error { _, err := ParseSharerFeedback(b, nil); return err },
			func(n []uint16) []byte { return AppendSharerFeedback(nil, SharerFeedback{Nacks: n}) }},
	} {
		b := tc.mk([]uint16{1, 2, 3})
		if tc.parse(b) != nil {
			t.Fatal("valid rejected")
		}
		if tc.parse(b[:len(b)-1]) == nil || tc.parse(append(b[:len(b):len(b)], 0)) == nil || tc.parse(b[:FeedbackHeaderLen-1]) == nil {
			t.Fatal("length mismatch accepted")
		}
		over := tc.mk(many[:MaxNacks])
		over[7] = MaxNacks + 1
		over = append(over, 0, 0)
		if tc.parse(over) == nil {
			t.Fatal("n > 64 accepted")
		}
		if tc.parse(tc.mk(nil)) != nil {
			t.Fatal("n = 0 rejected")
		}
	}
	if _, err := ParseViewerFeedback(sb, nil); err == nil {
		t.Fatal("wrong type accepted")
	}
}

func TestVideoWire(t *testing.T) {
	h := VideoHeader{Stream: 9, Seq: 65535, Frame: 4, Frag: 2, Frags: 3, Flags: VideoKeyframe, TS: 0xDEADBEEF}
	data := bytes.Repeat([]byte{0xAB}, MaxVideoChunk)
	inner := AppendVideoInner(nil, h, data)
	w := VideoWire{KeyEpoch: 0x01020304, Stream: 9, Seq: 65535, Sealed: bytes.Repeat([]byte{7}, SealedOverhead+len(inner))}
	c := AppendVideoWireC2S(nil, w)
	if len(c) != VideoWireC2SHeaderLen+len(w.Sealed) || len(c) > MaxPlaintext {
		t.Fatalf("c2s length %d", len(c))
	}
	gw, err := ParseVideoWireC2S(c)
	if err != nil || gw.KeyEpoch != w.KeyEpoch || gw.Stream != 9 || gw.Seq != 65535 || gw.Retransmit || !bytes.Equal(gw.Sealed, w.Sealed) {
		t.Fatalf("%+v %v", gw, err)
	}
	s := AppendVideoWireS2C(nil, 5, w)
	if len(s) != VideoWireS2CHeaderLen+len(w.Sealed) || len(s) > MaxPlaintext {
		t.Fatalf("s2c length %d", len(s))
	}
	// the forwarder marks a repair copy at a fixed offset
	s[VideoWireS2CFlagsOffset] |= VideoRetransmit
	user, gw, err := ParseVideoWireS2C(s)
	if err != nil || user != 5 || !gw.Retransmit {
		t.Fatalf("%d %+v %v", user, gw, err)
	}
	gh, gd, err := ParseVideoInner(gw, inner)
	if err != nil || !bytes.Equal(gd, data) || gh.Flags != VideoKeyframe|VideoRetransmit || gh.Frame != 4 || gh.Frag != 2 || gh.TS != h.TS || gh.Seq != 65535 {
		t.Fatalf("%+v %v", gh, err)
	}
	// unknown flag bits, short and long blobs, wrong types
	bad := append([]byte(nil), c...)
	bad[VideoWireC2SHeaderLen-1] = 0x80
	for name, b := range map[string][]byte{
		"flag bits": bad, "empty": nil, "header only": c[:VideoWireC2SHeaderLen],
		"too long": AppendVideoWireC2S(nil, VideoWire{Sealed: make([]byte, SealedOverhead+VideoInnerLen+MaxVideoChunk+1)}),
		"s2c type": s,
	} {
		if _, err := ParseVideoWireC2S(b); err == nil {
			t.Errorf("c2s %s accepted", name)
		}
	}
	if _, _, err := ParseVideoWireS2C(c); err == nil {
		t.Error("s2c wrong type accepted")
	}
	// the sealed part is checked like the plain form
	for name, in := range map[string][]byte{
		"frag>=frags": AppendVideoInner(nil, VideoHeader{Frag: 3, Frags: 3}, []byte{1}),
		"no data":     AppendVideoInner(nil, VideoHeader{Frags: 1}, nil),
		"flag bits":   append([]byte{0, 0, 0, 0, 0, 1, 0x80, 0, 0, 0, 0}, 1),
	} {
		if _, _, err := ParseVideoInner(VideoWire{}, in); err == nil {
			t.Errorf("inner %s accepted", name)
		}
	}
}
