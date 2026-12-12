package proto

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

func TestMusicAudioRoundTripAndLayout(t *testing.T) {
	h := MusicAudioHeader{Epoch: 7, Seq: 0xFFFE, TS: 0xDEADBEEF, Flags: MusicDTX}
	opus := bytes.Repeat([]byte{0xAB}, MaxMusicAudio)
	c := AppendMusicAudioC2S(nil, h, opus)
	if c[0] != MsgMusicAudioC2S || len(c) != MusicAudioC2SHeaderLen+MaxMusicAudio || len(c) > MaxPlaintext {
		t.Fatalf("c2s % x len %d", c[:10], len(c))
	}
	gh, gd, err := ParseMusicAudioC2S(c)
	if err != nil || gh != h || !bytes.Equal(gd, opus) || !gh.DTX() {
		t.Fatalf("c2s got %+v %v", gh, err)
	}
	s := AppendMusicAudioS2C(nil, 5, h, opus)
	user, gh, gd, err := ParseMusicAudioS2C(s)
	if err != nil || user != 5 || gh != h || !bytes.Equal(gd, opus) || len(s) > MaxPlaintext {
		t.Fatalf("s2c got %d %+v %v", user, gh, err)
	}
	h = MusicAudioHeader{Epoch: 1, Seq: 0x0203, TS: 0x04050607, Flags: 0x08}
	if got, want := AppendMusicAudioC2S(nil, h, []byte{0xAA}), []byte{0x16, 1, 2, 3, 4, 5, 6, 7, 8, 0xAA}; !bytes.Equal(got, want) {
		t.Fatalf("c2s % x want % x", got, want)
	}
	s = AppendMusicAudioS2C(nil, 9, h, []byte{0xAA})
	if want := []byte{0x17, 9, 1, 2, 3, 4, 5, 6, 7, 8, 0xAA}; !bytes.Equal(s, want) {
		t.Fatalf("s2c % x want % x", s, want)
	}
	if s[MusicAudioS2CFlagsOffset] != 8 {
		t.Fatal("flags offset")
	}
}

func TestMusicAudioRejects(t *testing.T) {
	h := MusicAudioHeader{Epoch: 1}
	c := AppendMusicAudioC2S(nil, h, []byte{1})
	s := AppendMusicAudioS2C(nil, 1, h, []byte{1})
	big := make([]byte, MaxMusicAudio+1)
	for name, b := range map[string][]byte{
		"empty": nil, "header only": c[:MusicAudioC2SHeaderLen], "too big": AppendMusicAudioC2S(nil, h, big), "wrong type": s,
	} {
		if _, _, err := ParseMusicAudioC2S(b); err != ErrMalformed {
			t.Errorf("c2s %s: %v", name, err)
		}
	}
	for name, b := range map[string][]byte{
		"empty": nil, "header only": s[:MusicAudioS2CHeaderLen], "too big": AppendMusicAudioS2C(nil, 1, h, big), "wrong type": c,
	} {
		if _, _, _, err := ParseMusicAudioS2C(b); err != ErrMalformed {
			t.Errorf("s2c %s: %v", name, err)
		}
	}
}

func TestMusicStateInfo(t *testing.T) {
	st := MusicState{Flags: MusicActive, Epoch: 9, Quality: MusicHigh, App: "Spotify"}
	b := AppendMusicState(nil, st)
	got, err := ParseMusicState(b)
	if err != nil || got != st || !got.Active() {
		t.Fatalf("state %+v %v", got, err)
	}
	in := MusicInfo{Flags: MusicActive, Player: 4, Epoch: 9, Quality: MusicLow, App: "Chrome"}
	got2, err := ParseMusicInfo(AppendMusicInfo(nil, in))
	if err != nil || got2 != in {
		t.Fatalf("info %+v %v", got2, err)
	}
	// A hostile name is cleaned and never longer than the limit.
	evil := AppendMusicState(nil, MusicState{Flags: 1, App: "A‮B\x00" + strings.Repeat("x", 100)})
	g, err := ParseMusicState(evil)
	if err != nil || len(g.App) > MaxMusicApp || strings.ContainsAny(g.App, "‮\x00") {
		t.Fatalf("not sanitized: %q %v", g.App, err)
	}
	for _, bad := range [][]byte{nil, {MsgMusicState}, append(b[:len(b):len(b)], 0), b[:len(b)-1]} {
		if _, err := ParseMusicState(bad); err == nil {
			t.Errorf("accepted % x", bad)
		}
	}
	if _, err := ParseMusicInfo(b); err == nil {
		t.Error("info accepted a state")
	}
}

func TestMusicMeta(t *testing.T) {
	txt := MusicMeta{Epoch: 3, Version: 200, Kind: MetaText, Title: "Song", Artist: "Band", ArtChunks: 2, ArtLen: 1500}
	for _, s2c := range []bool{false, true} {
		var b []byte
		var got MusicMeta
		var err error
		if s2c {
			b = AppendMusicMetaS2C(nil, txt)
			got, err = ParseMusicMetaS2C(b)
		} else {
			b = AppendMusicMeta(nil, txt)
			got, err = ParseMusicMeta(b)
		}
		if err != nil || !reflect.DeepEqual(got, txt) {
			t.Fatalf("text s2c=%v: %+v %v", s2c, got, err)
		}
	}
	art := MusicMeta{Epoch: 3, Version: 200, Kind: MetaArt, ArtIdx: 1, ArtChunks: 2, Data: bytes.Repeat([]byte{7}, MusicArtChunk)}
	b := AppendMusicMeta(nil, art)
	got, err := ParseMusicMeta(b)
	if err != nil || got.ArtIdx != 1 || got.ArtChunks != 2 || !bytes.Equal(got.Data, art.Data) || len(b) > MaxPlaintext {
		t.Fatalf("art %+v %v", got, err)
	}
	if _, err := ParseMusicMetaS2C(b); err == nil {
		t.Error("s2c accepted a c2s meta")
	}
	// Limits: oversized pieces are cut on encode and rejected on decode.
	long := MusicMeta{Kind: MetaText, Title: strings.Repeat("é", 200), Artist: strings.Repeat("a", 200)}
	g, err := ParseMusicMeta(AppendMusicMeta(nil, long))
	if err != nil || len(g.Title) > MaxMusicTitle || len(g.Artist) > MaxMusicArtist {
		t.Fatalf("limits %d %d %v", len(g.Title), len(g.Artist), err)
	}
	for name, m := range map[string]MusicMeta{
		"art size without chunks": {Kind: MetaText, ArtLen: 10},
		"chunks without size":     {Kind: MetaText, ArtChunks: 1},
		"too many chunks":         {Kind: MetaText, ArtChunks: MaxMusicArtChunks + 1, ArtLen: 100},
		"too big":                 {Kind: MetaText, ArtChunks: MaxMusicArtChunks, ArtLen: MaxMusicArt + 1},
		"size over chunks":        {Kind: MetaText, ArtChunks: 1, ArtLen: MusicArtChunk + 1},
		"idx out of range":        {Kind: MetaArt, ArtIdx: 2, ArtChunks: 2, Data: []byte{1}},
		"no data":                 {Kind: MetaArt, ArtIdx: 0, ArtChunks: 1},
		"unknown kind":            {Kind: 9},
	} {
		if _, err := ParseMusicMeta(AppendMusicMeta(nil, m)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if MaxMusicArtChunks != 13 {
		t.Errorf("chunks %d", MaxMusicArtChunks)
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

func TestMusicAppendDoesNotAllocate(t *testing.T) {
	h := MusicAudioHeader{Epoch: 1, Seq: 2, TS: 3}
	opus := make([]byte, 300)
	buf := make([]byte, 0, MaxPlaintext)
	allocs := testing.AllocsPerRun(100, func() {
		b := AppendMusicAudioS2C(buf[:0], 1, h, opus)
		if _, _, _, err := ParseMusicAudioS2C(b); err != nil {
			t.Fatal(err)
		}
		b = AppendMusicNack(buf[:0], MusicNack{Epoch: 1, Seqs: []uint16{1, 2, 3}})
		var st [8]uint16
		if _, err := ParseMusicNack(b, st[:0]); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("%.1f allocations", allocs)
	}
}

func fuzzMusic(t *testing.T, b []byte) {
	if h, opus, err := ParseMusicAudioC2S(b); err == nil {
		if len(opus) == 0 || len(opus) > MaxMusicAudio || !bytes.Equal(AppendMusicAudioC2S(nil, h, opus), b) {
			t.Fatalf("music c2s round trip: %+v %d", h, len(opus))
		}
	}
	if u, h, opus, err := ParseMusicAudioS2C(b); err == nil {
		if len(opus) == 0 || len(opus) > MaxMusicAudio || !bytes.Equal(AppendMusicAudioS2C(nil, u, h, opus), b) {
			t.Fatalf("music s2c round trip: %+v %d", h, len(opus))
		}
	}
	var st [MaxMusicNacks]uint16
	if n, err := ParseMusicNack(b, st[:0]); err == nil && !bytes.Equal(AppendMusicNack(nil, n), b) {
		t.Fatal("nack round trip")
	}
	if m, err := ParseMusicState(b); err == nil {
		if m2, err := ParseMusicState(AppendMusicState(nil, m)); err != nil || !reflect.DeepEqual(m2, m) {
			t.Fatal("state round trip")
		}
	}
	if m, err := ParseMusicInfo(b); err == nil {
		if m2, err := ParseMusicInfo(AppendMusicInfo(nil, m)); err != nil || !reflect.DeepEqual(m2, m) {
			t.Fatal("info round trip")
		}
	}
	if m, err := ParseMusicMeta(b); err == nil && m.Kind == MetaText {
		if m2, err := ParseMusicMeta(AppendMusicMeta(nil, m)); err != nil || !reflect.DeepEqual(m2, m) {
			t.Fatal("meta round trip")
		}
	}
	ParseMusicMetaS2C(b)
}

// Music frames may be larger than voice and share sound (320 kbit/s is about
// 800 bytes per 20 ms), and still fit a datagram; the other limits stay.
func TestMusicAudioLimit(t *testing.T) {
	if MaxMusicAudio != 1000 || MaxOpus != 400 || MaxShareAudio != 400 {
		t.Fatalf("limits: music %d, voice %d, share %d", MaxMusicAudio, MaxOpus, MaxShareAudio)
	}
	if n := MusicAudioS2CHeaderLen + MaxMusicAudio + DataHeaderLen + TagLen; n > MaxDatagram {
		t.Fatalf("largest music datagram is %d bytes, over %d", n, MaxDatagram)
	}
	h := MusicAudioHeader{Epoch: 1, Seq: 9}
	for _, n := range []int{1, 400, 401, 800, MaxMusicAudio} {
		opus := make([]byte, n)
		if _, got, err := ParseMusicAudioC2S(AppendMusicAudioC2S(nil, h, opus)); err != nil || len(got) != n {
			t.Errorf("c2s %d bytes: %d %v", n, len(got), err)
		}
		if _, _, got, err := ParseMusicAudioS2C(AppendMusicAudioS2C(nil, 1, h, opus)); err != nil || len(got) != n {
			t.Errorf("s2c %d bytes: %d %v", n, len(got), err)
		}
	}
	big := make([]byte, MaxMusicAudio+1)
	if _, _, err := ParseMusicAudioC2S(AppendMusicAudioC2S(nil, h, big)); err != ErrMalformed {
		t.Errorf("c2s over the limit: %v", err)
	}
	if _, _, _, err := ParseMusicAudioS2C(AppendMusicAudioS2C(nil, 1, h, big)); err != ErrMalformed {
		t.Errorf("s2c over the limit: %v", err)
	}
}
