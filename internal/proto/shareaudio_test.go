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

	s := AppendShareAudioS2C(nil, 5, h, opus)
	if s[0] != MsgShareAudioS2C || s[1] != 5 || len(s) != ShareAudioS2CHeaderLen+MaxShareAudio || len(s) > MaxPlaintext {
		t.Fatalf("s2c % x len %d", s[:10], len(s))
	}
	user, gh, gd, err := ParseShareAudioS2C(s)
	if err != nil || user != 5 || gh != h || !bytes.Equal(gd, opus) {
		t.Fatalf("s2c got %d %+v %v", user, gh, err)
	}
}

func TestShareAudioWireLayout(t *testing.T) {
	h := ShareAudioHeader{Stream: 1, Seq: 0x0203, TS: 0x04050607, Flags: 0x08}
	got := AppendShareAudioC2S(nil, h, []byte{0xAA})
	want := []byte{0x10, 1, 2, 3, 4, 5, 6, 7, 8, 0xAA}
	if !bytes.Equal(got, want) {
		t.Fatalf("c2s % x want % x", got, want)
	}
	got = AppendShareAudioS2C(nil, 9, h, []byte{0xAA})
	want = []byte{0x11, 9, 1, 2, 3, 4, 5, 6, 7, 8, 0xAA}
	if !bytes.Equal(got, want) {
		t.Fatalf("s2c % x want % x", got, want)
	}
}

func TestShareAudioRejects(t *testing.T) {
	h := ShareAudioHeader{Stream: 1}
	c := AppendShareAudioC2S(nil, h, []byte{1})
	s := AppendShareAudioS2C(nil, 1, h, []byte{1})
	big := make([]byte, MaxShareAudio+1)
	cases := []struct {
		name string
		c2s  bool
		b    []byte
	}{
		{"c2s empty", true, nil},
		{"c2s header only", true, c[:ShareAudioC2SHeaderLen]},
		{"c2s no opus", true, AppendShareAudioC2S(nil, h, nil)},
		{"c2s too big", true, AppendShareAudioC2S(nil, h, big)},
		{"c2s wrong type", true, s},
		{"s2c empty", false, nil},
		{"s2c header only", false, s[:ShareAudioS2CHeaderLen]},
		{"s2c too big", false, AppendShareAudioS2C(nil, 1, h, big)},
		{"s2c wrong type", false, c},
	}
	for _, tc := range cases {
		var err error
		if tc.c2s {
			_, _, err = ParseShareAudioC2S(tc.b)
		} else {
			_, _, _, err = ParseShareAudioS2C(tc.b)
		}
		if err != ErrMalformed {
			t.Errorf("%s: err %v", tc.name, err)
		}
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

func TestShareAudioAppendDoesNotAllocate(t *testing.T) {
	h := ShareAudioHeader{Stream: 1, Seq: 2, TS: 3}
	opus := make([]byte, 300)
	buf := make([]byte, 0, MaxPlaintext)
	allocs := testing.AllocsPerRun(100, func() {
		b := AppendShareAudioS2C(buf[:0], 1, h, opus)
		if _, _, _, err := ParseShareAudioS2C(b); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("%.1f allocations", allocs)
	}
}

func fuzzShareAudio(t *testing.T, b []byte) {
	if h, opus, err := ParseShareAudioC2S(b); err == nil {
		if len(opus) == 0 || len(opus) > MaxShareAudio || !bytes.Equal(AppendShareAudioC2S(nil, h, opus), b) {
			t.Fatalf("share audio c2s round trip: %+v %d", h, len(opus))
		}
	}
	if u, h, opus, err := ParseShareAudioS2C(b); err == nil {
		if len(opus) == 0 || len(opus) > MaxShareAudio || !bytes.Equal(AppendShareAudioS2C(nil, u, h, opus), b) {
			t.Fatalf("share audio s2c round trip: %+v %d", h, len(opus))
		}
	}
}
