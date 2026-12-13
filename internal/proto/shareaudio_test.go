package proto

import (
	"bytes"
	"testing"
)

func TestShareAudioRoundTrip(t *testing.T) {
	h := ShareAudioHeader{Stream: 7, Seq: 0xFFFE, TS: 0xDEADBEEF, Flags: ShareAudioDTX}
	opus := bytes.Repeat([]byte{0xAB}, MaxShareAudio)

	c := AppendShareAudioC2S(nil, h, opus)
	if c[0] != MsgShareAudioC2S || len(c) != ShareAudioC2SHeaderLen+MaxShareAudio || len(c) > MaxPlaintext {
		t.Fatalf("c2s % x len %d", c[:10], len(c))
	}
	gh, gd, err := ParseShareAudioC2S(c)
	if err != nil || gh != h || !bytes.Equal(gd, opus) || !gh.DTX() {
		t.Fatalf("c2s got %+v %v", gh, err)
	}

}

func TestShareAudioWire(t *testing.T) {
	h := ShareAudioHeader{Stream: 7, Seq: 0xFFFE, TS: 0xDEADBEEF, Flags: ShareAudioDTX}
	opus := bytes.Repeat([]byte{0xAB}, MaxShareAudio)
	inner := AppendShareAudioInner(nil, h, opus)
	w := ShareAudioWire{KeyEpoch: 0x01020304, Stream: 7, Sealed: bytes.Repeat([]byte{1}, SealedOverhead+len(inner))}
	c := AppendShareAudioWireC2S(nil, w)
	if want := []byte{0x10, 1, 2, 3, 4, 7}; !bytes.Equal(c[:6], want) || len(c) > MaxPlaintext {
		t.Fatalf("% x", c[:6])
	}
	gw, err := ParseShareAudioWireC2S(c)
	if err != nil || gw.KeyEpoch != w.KeyEpoch || gw.Stream != 7 {
		t.Fatal(gw, err)
	}
	s := AppendShareAudioWireS2C(nil, 5, w)
	if s[0] != 0x11 || s[1] != 5 || len(s) > MaxPlaintext {
		t.Fatalf("% x", s[:8])
	}
	user, gw, err := ParseShareAudioWireS2C(s)
	if err != nil || user != 5 || gw.Stream != 7 {
		t.Fatal(user, gw, err)
	}
	gh, gd, err := ParseShareAudioInner(gw, inner)
	if err != nil || gh != h || !bytes.Equal(gd, opus) || !gh.DTX() {
		t.Fatalf("%+v %v", gh, err)
	}
	for name, b := range map[string][]byte{
		"empty": nil, "no blob": c[:ShareAudioWireC2SHeaderLen], "wrong type": s,
		"too big": AppendShareAudioWireC2S(nil, ShareAudioWire{Sealed: make([]byte, SealedOverhead+ShareAudioInnerLen+MaxShareAudio+1)}),
	} {
		if _, err := ParseShareAudioWireC2S(b); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, _, err := ParseShareAudioWireS2C(c); err == nil {
		t.Error("s2c wrong type accepted")
	}
	if _, _, err := ParseShareAudioInner(ShareAudioWire{}, make([]byte, ShareAudioInnerLen)); err == nil {
		t.Error("inner without opus accepted")
	}
}

// The audio bit lives in the flags byte, so the ShareState keeps its exact
// length (old servers reject any other) and old parsers still accept it.
func TestShareStateAudioBit(t *testing.T) {
	st := ShareState{Flags: ShareActive | ShareAudio, Stream: 3, Width: 1280, Height: 720, FPS: 30}
	b := AppendShareState(nil, st)
	if len(b) != ShareStateLen {
		t.Fatalf("length %d, want %d", len(b), ShareStateLen)
	}
	got, err := ParseShareState(b)
	if err != nil || got != st || !got.Audio() || !got.Active() || got.Paused() || !got.Valid() {
		t.Fatalf("got %+v %v", got, err)
	}
	if (ShareState{Flags: ShareActive}).Audio() {
		t.Fatal("audio without the bit")
	}
	if ShareAudio == ShareActive || ShareAudio == SharePaused || FlagShareAudio&(FlagWatching|FlagSharing|FlagSharePaused|FlagHost|FlagServerMuted|FlagDeafened|FlagMuted) != 0 {
		t.Fatal("bit collision")
	}
}

func fuzzShareAudio(t *testing.T, b []byte) {
	if h, opus, err := ParseShareAudioC2S(b); err == nil {
		if len(opus) == 0 || len(opus) > MaxShareAudio || !bytes.Equal(AppendShareAudioC2S(nil, h, opus), b) {
			t.Fatalf("share audio c2s round trip: %+v %d", h, len(opus))
		}
	}
	if w, err := ParseShareAudioWireC2S(b); err == nil && !bytes.Equal(AppendShareAudioWireC2S(nil, w), b) {
		t.Fatal("share audio wire c2s round trip")
	}
	if u, w, err := ParseShareAudioWireS2C(b); err == nil && !bytes.Equal(AppendShareAudioWireS2C(nil, u, w), b) {
		t.Fatal("share audio wire s2c round trip")
	}
	ParseShareAudioInner(ShareAudioWire{}, b)
}
