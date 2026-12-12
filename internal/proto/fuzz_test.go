package proto

import (
	"bytes"
	"testing"
)

func FuzzParsers(f *testing.F) {
	f.Add(AppendVoiceC2S(nil, 1, 1, []byte{1, 2, 3}))
	f.Add(AppendVoiceS2C(nil, 1, 1, 1, []byte{1, 2, 3}))
	f.Add(AppendPing(nil, Ping{TimestampMs: 5}))
	f.Add(AppendPong(nil, 5))
	f.Add(AppendStatus(nil, 1))
	f.Add(AppendBye(nil, 1))
	f.Add(AppendLinkStats(nil, LinkStats{LossPercent: 3, JitterMs: 9}))
	f.Add(AppendRoster(nil, 3, []RosterEntry{{1, 2, 3, 4, "x"}, {2, 0, 0, 0, "yy"}}))
	f.Add(AppendCaps(nil, Caps{Bits: 3, Reason: 2}))
	f.Add(AppendShareState(nil, ShareState{Flags: 1, Stream: 2, Width: 1280, Height: 720, FPS: 30}))
	f.Add(AppendWatch(nil, Watch{Sharer: 2, On: true}))
	f.Add(AppendVideoC2S(nil, VideoHeader{Seq: 1, Frag: 1, Frags: 2}, []byte{1, 2}))
	f.Add(AppendVideoS2C(nil, 3, VideoHeader{Seq: 1, Frag: 1, Frags: 2}, []byte{1, 2}))
	f.Add(AppendViewerFeedback(nil, ViewerFeedback{Sharer: 1, Nacks: []uint16{4, 5}}))
	f.Add(AppendSharerFeedback(nil, SharerFeedback{Viewers: 1, Nacks: []uint16{4, 5}}))
	f.Add(AppendShareAudioC2S(nil, ShareAudioHeader{Stream: 1, Seq: 2, TS: 3, Flags: 1}, []byte{1, 2, 3}))
	f.Add(AppendShareAudioS2C(nil, 3, ShareAudioHeader{Stream: 1, Seq: 2, TS: 3}, []byte{1, 2, 3}))
	f.Add(AppendMusicAudioC2S(nil, MusicAudioHeader{Epoch: 1, Seq: 2, TS: 3}, []byte{1, 2, 3}))
	f.Add(AppendMusicAudioS2C(nil, 3, MusicAudioHeader{Epoch: 1, Seq: 2}, []byte{1, 2, 3}))
	f.Add(AppendMusicAudioC2S(nil, MusicAudioHeader{Epoch: 1, Seq: 2}, make([]byte, MaxMusicAudio)))
	f.Add(AppendMusicAudioS2C(nil, 3, MusicAudioHeader{Epoch: 1, Seq: 2}, make([]byte, MaxMusicAudio)))
	f.Add(AppendMusicAudioS2C(nil, 3, MusicAudioHeader{Epoch: 1, Seq: 2}, make([]byte, MaxMusicAudio+1)))
	f.Add(AppendMusicNack(nil, MusicNack{Epoch: 1, Seqs: []uint16{1, 2}}))
	f.Add(AppendMusicState(nil, MusicState{Flags: 1, App: "x"}))
	f.Add(AppendMusicInfo(nil, MusicInfo{Flags: 1, App: "x"}))
	f.Add(AppendMusicMeta(nil, MusicMeta{Kind: MetaText, Title: "t", Artist: "a", ArtChunks: 1, ArtLen: 5}))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		ParseVoiceC2S(b)
		ParseVoiceS2C(b)
		ParsePing(b)
		ParsePong(b)
		ParseStatus(b)
		ParseBye(b)
		ParseLinkStats(b)
		ParseCaps(b)
		ParseShareState(b)
		ParseWatch(b)
		fuzzVideo(t, b)
		fuzzShareAudio(t, b)
		fuzzMusic(t, b)
		parseInitPayload(b)
		DatagramSessionID(b)
		k := MAC1Key([32]byte{1})
		CheckInitMAC1(&k, b)
		if rev, us, err := ParseRoster(b, nil); err == nil {
			// a parsed roster re-encodes to something that parses to the same thing
			rb := AppendRoster(nil, rev, us)
			rev2, us2, err := ParseRoster(rb, nil)
			if err != nil || rev2 != rev || len(us2) != len(us) {
				t.Fatalf("roster round trip failed: %v", err)
			}
			for i := range us {
				if us[i] != us2[i] {
					t.Fatal("roster entry changed")
				}
			}
		}
	})
}

func FuzzBase32(f *testing.F) {
	f.Add("CSQPYRK1E8")
	f.Add("")
	f.Add("zzzzzzzz")
	f.Fuzz(func(t *testing.T, s string) {
		b, err := DecodeBase32(s)
		if err != nil {
			return
		}
		// canonical: re-encoding decodes to the same bytes
		b2, err := DecodeBase32(EncodeBase32(b))
		if err != nil || !bytes.Equal(b, b2) {
			t.Fatal("base32 round trip")
		}
	})
}

func FuzzSanitizeName(f *testing.F) {
	f.Add("Alice")
	f.Add("‮evil\x00")
	f.Fuzz(func(t *testing.T, s string) {
		out := SanitizeName(s)
		if len(out) == 0 || len(out) > MaxNameBytes {
			t.Fatalf("bad length %d", len(out))
		}
		if SanitizeName(out) != out {
			t.Fatalf("not idempotent: %q -> %q", out, SanitizeName(out))
		}
	})
}

func FuzzReplayWindow(f *testing.F) {
	f.Add([]byte{1, 0, 0, 0, 2, 0, 0, 0})
	f.Fuzz(func(t *testing.T, b []byte) {
		var w ReplayWindow
		seen := map[uint32]bool{}
		for len(b) >= 4 {
			c := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
			b = b[4:]
			ok, _ := w.Commit(c)
			if ok && seen[c] {
				t.Fatalf("counter %d accepted twice", c)
			}
			if ok {
				seen[c] = true
			}
		}
	})
}

// FuzzHandshakeInputs feeds arbitrary bytes to every handshake entry point.
func FuzzHandshakeInputs(f *testing.F) {
	host, cli := mustKP(f), mustKP(f)
	in, _ := NewInitiator(cli, host.Public, [32]byte{}, InitPayload{Mode: ModeMember, Name: "x"})
	r, _ := NewResponder(host, in.Datagram())
	resp, sess, _ := r.Respond([32]byte{}, 9, 1)
	dg, _ := sess.AppendData(nil, []byte("hello"))
	f.Add(in.Datagram(), resp, dg)
	f.Fuzz(func(t *testing.T, initB, respB, dataB []byte) {
		if r, err := NewResponder(host, initB); err == nil {
			r.Respond([32]byte{}, 1, 1)
		}
		in2, _ := NewInitiator(cli, host.Public, [32]byte{}, InitPayload{Mode: ModeMember, Name: "x"})
		in2.Finish(respB)
		in3, _ := NewInitiator(cli, host.Public, [32]byte{}, InitPayload{Mode: ModeMember, Name: "x"})
		r3, _ := NewResponder(host, in3.Datagram())
		_, s3, _ := r3.Respond([32]byte{}, 9, 1)
		s3.Open(nil, dataB)
		s3.Open(dataB[:min(len(dataB), DataHeaderLen)], dataB)
	})
}

// fuzzVideo checks the video parsers' invariants: whatever parses re-encodes
// to the same bytes, and nothing parsed exceeds the protocol limits.
func fuzzVideo(t *testing.T, b []byte) {
	if h, data, err := ParseVideoC2S(b); err == nil {
		if h.Frags < 1 || h.Frags > MaxVideoFrags || h.Frag >= h.Frags || len(data) == 0 || len(data) > MaxVideoChunk {
			t.Fatalf("video c2s out of bounds: %+v %d", h, len(data))
		}
		if !bytes.Equal(AppendVideoC2S(nil, h, data), b) {
			t.Fatal("video c2s round trip")
		}
	}
	if u, h, data, err := ParseVideoS2C(b); err == nil {
		if h.Frag >= h.Frags || len(data) == 0 || len(data) > MaxVideoChunk {
			t.Fatalf("video s2c out of bounds: %+v %d", h, len(data))
		}
		if !bytes.Equal(AppendVideoS2C(nil, u, h, data), b) {
			t.Fatal("video s2c round trip")
		}
	}
	if f, err := ParseViewerFeedback(b, nil); err == nil {
		if len(f.Nacks) > MaxNacks || !bytes.Equal(AppendViewerFeedback(nil, f), b) {
			t.Fatal("viewer feedback round trip")
		}
	}
	if f, err := ParseSharerFeedback(b, nil); err == nil {
		if len(f.Nacks) > MaxNacks || !bytes.Equal(AppendSharerFeedback(nil, f), b) {
			t.Fatal("sharer feedback round trip")
		}
	}
}
