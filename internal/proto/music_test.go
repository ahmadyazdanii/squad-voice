package proto

import (
	"bytes"
	"reflect"
	"testing"
)

func sealedOf(n int, fill byte) []byte { return bytes.Repeat([]byte{fill}, n) }

func TestMusicAudioWireRoundTripAndLayout(t *testing.T) {
	w := MusicAudioWire{KeyEpoch: 0x01020304, Epoch: 7, Seq: 0xFFFE, Sealed: sealedOf(SealedOverhead+MusicAudioInnerLen+MaxMusicAudio, 0xAB)}
	c := AppendMusicAudioWireC2S(nil, w)
	if c[0] != MsgMusicAudioC2S || len(c) != MusicAudioWireC2SHeaderLen+len(w.Sealed) || len(c) > MaxPlaintext {
		t.Fatalf("c2s len %d", len(c))
	}
	got, err := ParseMusicAudioWireC2S(c)
	if err != nil || got.KeyEpoch != w.KeyEpoch || got.Epoch != 7 || got.Seq != 0xFFFE || !bytes.Equal(got.Sealed, w.Sealed) {
		t.Fatalf("c2s %+v %v", got, err)
	}
	s := AppendMusicAudioWireS2C(nil, 5, w)
	user, got, err := ParseMusicAudioWireS2C(s)
	if err != nil || user != 5 || got.Seq != w.Seq || len(s) > MaxPlaintext {
		t.Fatalf("s2c %d %+v %v", user, got, err)
	}
	if want := []byte{0x16, 1, 2, 3, 4, 7, 0xFF, 0xFE}; !bytes.Equal(c[:8], want) {
		t.Fatalf("header % x", c[:8])
	}
	inner := AppendMusicAudioInner(nil, MusicAudioHeader{TS: 9, Flags: MusicDTX}, []byte{1, 2})
	h, opus, err := ParseMusicAudioInner(MusicAudioWire{Epoch: 3, Seq: 4}, inner)
	if err != nil || h != (MusicAudioHeader{Epoch: 3, Seq: 4, TS: 9, Flags: MusicDTX}) || !bytes.Equal(opus, []byte{1, 2}) {
		t.Fatalf("inner %+v %v", h, err)
	}
}

func TestMusicAudioWireRejects(t *testing.T) {
	ok := sealedOf(SealedOverhead+MusicAudioInnerLen+1, 1)
	for name, b := range map[string][]byte{
		"empty":    nil,
		"no blob":  AppendMusicAudioWireC2S(nil, MusicAudioWire{}),
		"too big":  AppendMusicAudioWireC2S(nil, MusicAudioWire{Sealed: sealedOf(SealedOverhead+MusicAudioInnerLen+MaxMusicAudio+1, 1)}),
		"wrong ty": AppendMusicAudioWireS2C(nil, 1, MusicAudioWire{Sealed: ok}),
	} {
		if _, err := ParseMusicAudioWireC2S(b); err == nil {
			t.Errorf("c2s %s accepted", name)
		}
	}
	if _, _, err := ParseMusicAudioWireS2C(AppendMusicAudioWireC2S(nil, MusicAudioWire{Sealed: ok})); err == nil {
		t.Error("s2c wrong type accepted")
	}
	if _, _, err := ParseMusicAudioInner(MusicAudioWire{}, make([]byte, MusicAudioInnerLen)); err == nil {
		t.Error("inner without opus accepted")
	}
}

func TestMusicStateInfoWire(t *testing.T) {
	st := MusicStateWire{Flags: MusicActive, Epoch: 2, Quality: 1, KeyEpoch: 77, Sealed: sealedOf(SealedOverhead+5, 3)}
	got, err := ParseMusicStateWire(AppendMusicStateWire(nil, st))
	if err != nil || !reflect.DeepEqual(got, st) || !got.Active() {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := ParseMusicStateWire(AppendMusicStateWire(nil, MusicStateWire{Sealed: sealedOf(SealedOverhead-1, 1)})); err == nil {
		t.Error("short blob accepted")
	}
	if _, err := ParseMusicStateWire(AppendMusicStateWire(nil, MusicStateWire{Sealed: sealedOf(SealedOverhead+MaxMusicApp+1, 1)})); err == nil {
		t.Error("long blob accepted")
	}
	in := MusicInfoWire{Flags: MusicActive, Player: 4, Epoch: 2, Quality: 1, KeyEpoch: 77, Sealed: st.Sealed}
	gi, err := ParseMusicInfoWire(AppendMusicInfoWire(nil, in))
	if err != nil || !reflect.DeepEqual(gi, in) {
		t.Fatalf("%+v %v", gi, err)
	}
	if _, err := ParseMusicInfoWire(AppendMusicInfoWire(nil, MusicInfoWire{})); err != nil {
		t.Errorf("inactive info: %v", err)
	}
	if _, err := ParseMusicInfoWire(AppendMusicInfoWire(nil, MusicInfoWire{Sealed: st.Sealed})); err == nil {
		t.Error("inactive info with a name accepted")
	}
	if _, err := ParseMusicInfoWire(AppendMusicInfoWire(nil, MusicInfoWire{Flags: MusicActive})); err == nil {
		t.Error("active info without a name accepted")
	}
}

func TestMusicMetaWire(t *testing.T) {
	text := MusicMeta{Epoch: 1, Version: 2, Kind: MetaText, Title: "Song", Artist: "Band", ArtChunks: 2, ArtLen: 1500}
	inner := AppendMetaInner(nil, text)
	w := MusicMetaWire{KeyEpoch: 5, Epoch: 1, Version: 2, Kind: MetaText, ArtChunks: 2, Sealed: sealedOf(SealedOverhead+len(inner), 9)}
	for _, b := range [][]byte{AppendMusicMetaWireC2S(nil, w)} {
		got, err := ParseMusicMetaWireC2S(b)
		if err != nil || !reflect.DeepEqual(got, w) {
			t.Fatalf("%+v %v", got, err)
		}
	}
	p, got, err := ParseMusicMetaWireS2C(AppendMusicMetaWireS2C(nil, 6, w))
	if err != nil || p != 6 || got.Version != 2 {
		t.Fatalf("%d %+v %v", p, got, err)
	}
	m, err := ParseMetaInner(w, inner)
	if err != nil || m.Title != "Song" || m.Artist != "Band" || m.ArtLen != 1500 || m.ArtChunks != 2 {
		t.Fatalf("%+v %v", m, err)
	}
	art := MusicMetaWire{Epoch: 1, Version: 2, Kind: MetaArt, ArtChunks: 2, ArtIdx: 1, Sealed: sealedOf(SealedOverhead+10, 1)}
	if _, err := ParseMusicMetaWireC2S(AppendMusicMetaWireC2S(nil, art)); err != nil {
		t.Fatal(err)
	}
	bad := map[string]MusicMetaWire{
		"unknown kind":    {Kind: 9, Sealed: sealedOf(SealedOverhead+10, 1)},
		"text with idx":   {Kind: MetaText, ArtIdx: 1, Sealed: w.Sealed},
		"art idx>=chunks": {Kind: MetaArt, ArtChunks: 1, ArtIdx: 1, Sealed: art.Sealed},
		"art no chunks":   {Kind: MetaArt, Sealed: art.Sealed},
		"too many chunks": {Kind: MetaText, ArtChunks: MaxMusicArtChunks + 1, Sealed: w.Sealed},
		"art too big":     {Kind: MetaArt, ArtChunks: 1, Sealed: sealedOf(SealedOverhead+MusicArtChunk+1, 1)},
	}
	for name, b := range bad {
		if _, err := ParseMusicMetaWireC2S(AppendMusicMetaWireC2S(nil, b)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// the picture size must agree with the chunk count
	if _, err := ParseMetaInner(MusicMetaWire{Kind: MetaText, ArtChunks: 0}, inner); err == nil {
		t.Error("art length without chunks accepted")
	}
	if _, err := ParseMetaInner(MusicMetaWire{Kind: MetaText}, inner[:3]); err == nil {
		t.Error("short text accepted")
	}
}

func TestMusicNack(t *testing.T) {
	n := MusicNack{Epoch: 5, Seqs: []uint16{1, 2, 65535}}
	b := AppendMusicNack(nil, n)
	var store [MaxMusicNacks]uint16
	got, err := ParseMusicNack(b, store[:0])
	if err != nil || got.Epoch != 5 || len(got.Seqs) != 3 || got.Seqs[2] != 65535 {
		t.Fatalf("%+v %v", got, err)
	}
	many := make([]uint16, 80)
	b = AppendMusicNack(nil, MusicNack{Seqs: many})
	got, err = ParseMusicNack(b, store[:0])
	if err != nil || len(got.Seqs) != MaxMusicNacks {
		t.Fatalf("cut to %d %v", len(got.Seqs), err)
	}
	for _, bad := range [][]byte{nil, {MsgMusicNack, 0}, {MsgMusicNack, 0, 1, 0}, {MsgMusicNack, 0, 0, 0}, {MsgMusicNack, 0, 33}} {
		if _, err := ParseMusicNack(bad, store[:0]); err == nil {
			t.Errorf("accepted % x", bad)
		}
	}
}

// The music bits live above the share bits of Caps, so Caps keeps its length
// and an old parser still reads the share part.
func TestCapsMusicBits(t *testing.T) {
	c := Caps{Bits: CapScreenShare | CapMayShare, Reason: ShareOK}
	for _, tc := range []struct {
		may    bool
		reason uint8
	}{{true, MusicOK}, {false, MusicNotAllowed}, {false, MusicBusy}, {false, MusicStoppedByHost}, {false, MusicServerMuted}} {
		m := c.WithMusic(tc.may, tc.reason)
		b := AppendCaps(nil, m)
		if len(b) != CapsLen {
			t.Fatalf("length %d", len(b))
		}
		got, err := ParseCaps(b)
		if err != nil || got != m {
			t.Fatalf("round trip %+v %v", got, err)
		}
		if got.Bits&CapMusic == 0 || (got.Bits&CapMayMusic != 0) != tc.may || got.MusicReason() != tc.reason&7 && !tc.may {
			t.Fatalf("music bits wrong: %032b may=%v reason=%d", got.Bits, tc.may, got.MusicReason())
		}
		if got.Bits&(CapScreenShare|CapMayShare) != c.Bits || got.Reason != ShareOK {
			t.Fatal("share part changed")
		}
	}
	if (Caps{Bits: CapScreenShare}).Bits&CapMusic != 0 {
		t.Fatal("music bit set by default")
	}
	// Setting music twice replaces the reason.
	m := c.WithMusic(false, MusicBusy).WithMusic(true, MusicOK)
	if m.MusicReason() != 0 || m.Bits&CapMayMusic == 0 {
		t.Fatal("replace")
	}
}

func fuzzMusic(t *testing.T, b []byte) {
	if w, err := ParseMusicAudioWireC2S(b); err == nil {
		if !bytes.Equal(AppendMusicAudioWireC2S(nil, w), b) {
			t.Fatal("music audio c2s round trip")
		}
	}
	if u, w, err := ParseMusicAudioWireS2C(b); err == nil {
		if !bytes.Equal(AppendMusicAudioWireS2C(nil, u, w), b) {
			t.Fatal("music audio s2c round trip")
		}
	}
	if w, err := ParseMusicStateWire(b); err == nil && !bytes.Equal(AppendMusicStateWire(nil, w), b) {
		t.Fatal("music state round trip")
	}
	if w, err := ParseMusicInfoWire(b); err == nil && !bytes.Equal(AppendMusicInfoWire(nil, w), b) {
		t.Fatal("music info round trip")
	}
	if w, err := ParseMusicMetaWireC2S(b); err == nil && !bytes.Equal(AppendMusicMetaWireC2S(nil, w), b) {
		t.Fatal("music meta c2s round trip")
	}
	if u, w, err := ParseMusicMetaWireS2C(b); err == nil && !bytes.Equal(AppendMusicMetaWireS2C(nil, u, w), b) {
		t.Fatal("music meta s2c round trip")
	}
	if _, err := ParseMetaInner(MusicMetaWire{Kind: MetaText, ArtChunks: 1}, b); err == nil {
		_ = err
	}
	ParseMetaInner(MusicMetaWire{Kind: MetaArt, ArtChunks: 1}, b)
	ParseMusicAudioInner(MusicAudioWire{}, b)
	if n, err := ParseMusicNack(b, nil); err == nil && !bytes.Equal(AppendMusicNack(nil, n), b) {
		t.Fatal("nack round trip")
	}
}
