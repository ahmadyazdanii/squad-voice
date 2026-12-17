package proto

import (
	"bytes"
	"testing"
)

func FuzzParsers(f *testing.F) {
	f.Add(AppendVoiceC2S(nil, Voice{Epoch: 3, Seq: 1, Flags: 1, Sealed: make([]byte, SealedOverhead+3)}))
	f.Add(AppendVoiceS2C(nil, 1, Voice{Epoch: 3, Seq: 1, Flags: 1, Sealed: make([]byte, SealedOverhead+3)}))
	f.Add(AppendPairC2S(nil, 2, []byte{1, 2, 3}))
	f.Add(AppendPairS2C(nil, 2, []byte{1, 2, 3}))
	f.Add(AppendUpdateRequired(nil, make([]byte, InitLen)))
	f.Add(AppendPing(nil, Ping{TimestampMs: 5}))
	f.Add(AppendPong(nil, 5, [TokenLen]byte{1}))
	f.Add(AppendStatus(nil, 1, 2))
	f.Add(AppendBye(nil, 1))
	f.Add(AppendLinkStats(nil, LinkStats{LossPercent: 3, JitterMs: 9}))
	f.Add(AppendRoster(nil, 3, []RosterEntry{{1, 2, 3, 4, "x"}, {2, 0, 0, 0, "yy"}}))
	f.Add(AppendCaps(nil, Caps{Bits: 3, Reason: 2}))
	f.Add(AppendShareState(nil, ShareState{Flags: 1, Stream: 2, Width: 1280, Height: 720, FPS: 30}))
	f.Add(AppendWatch(nil, Watch{Sharer: 2, On: true}))
	f.Add(AppendVideoC2S(nil, VideoHeader{Seq: 1, Frag: 1, Frags: 2}, []byte{1, 2}))
	f.Add(AppendVideoWireC2S(nil, VideoWire{KeyEpoch: 1, Stream: 2, Seq: 3, Sealed: make([]byte, minVideoSealed)}))
	f.Add(AppendVideoWireS2C(nil, 3, VideoWire{KeyEpoch: 1, Stream: 2, Seq: 3, Retransmit: true, Sealed: make([]byte, minVideoSealed)}))
	f.Add(AppendViewerFeedback(nil, ViewerFeedback{Sharer: 1, Nacks: []uint16{4, 5}}))
	f.Add(AppendSharerFeedback(nil, SharerFeedback{Viewers: 1, Nacks: []uint16{4, 5}}))
	f.Add(AppendShareAudioWireC2S(nil, ShareAudioWire{KeyEpoch: 1, Stream: 2, Sealed: make([]byte, minShareAudioSealed)}))
	f.Add(AppendShareAudioWireS2C(nil, 3, ShareAudioWire{KeyEpoch: 1, Stream: 2, Sealed: make([]byte, minShareAudioSealed)}))
	f.Add(AppendMusicAudioWireC2S(nil, MusicAudioWire{KeyEpoch: 1, Epoch: 1, Seq: 2, Sealed: make([]byte, minMusicAudioSealed)}))
	f.Add(AppendMusicAudioWireS2C(nil, 3, MusicAudioWire{KeyEpoch: 1, Epoch: 1, Seq: 2, Sealed: make([]byte, maxMusicAudioSealed)}))
	f.Add(AppendMusicNack(nil, MusicNack{Epoch: 1, Seqs: []uint16{1, 2}}))
	f.Add(AppendMusicStateWire(nil, MusicStateWire{Flags: 1, KeyEpoch: 4, Sealed: make([]byte, SealedOverhead+1)}))
	f.Add(AppendMusicInfoWire(nil, MusicInfoWire{Flags: 1, KeyEpoch: 4, Sealed: make([]byte, SealedOverhead+1)}))
	f.Add(AppendMusicMetaWireC2S(nil, MusicMetaWire{KeyEpoch: 4, Kind: MetaText, ArtChunks: 1, Sealed: make([]byte, SealedOverhead+8)}))
	f.Add(AppendMusicMetaWireS2C(nil, 2, MusicMetaWire{KeyEpoch: 4, Kind: MetaArt, ArtChunks: 2, ArtIdx: 1, Sealed: make([]byte, SealedOverhead+8)}))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzVoice(t, b)
		fuzzPair(t, b)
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
	in, _ := NewInitiator(cli, host.Public, [32]byte{}, InitPayload{Mode: ModeMember})
	r, _ := NewResponder(host, in.Datagram())
	resp, sess, _ := r.Respond([32]byte{}, 9, 1)
	dg, _ := sess.AppendData(nil, []byte("hello"))
	f.Add(in.Datagram(), resp, dg)
	f.Fuzz(func(t *testing.T, initB, respB, dataB []byte) {
		if r, err := NewResponder(host, initB); err == nil {
			r.Respond([32]byte{}, 1, 1)
		}
		in2, _ := NewInitiator(cli, host.Public, [32]byte{}, InitPayload{Mode: ModeMember})
		in2.Finish(respB)
		in3, _ := NewInitiator(cli, host.Public, [32]byte{}, InitPayload{Mode: ModeMember})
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
	if w, err := ParseVideoWireC2S(b); err == nil && !bytes.Equal(AppendVideoWireC2S(nil, w), b) {
		t.Fatal("video wire c2s round trip")
	}
	if u, w, err := ParseVideoWireS2C(b); err == nil && !bytes.Equal(AppendVideoWireS2C(nil, u, w), b) {
		t.Fatal("video wire s2c round trip")
	}
	ParseVideoInner(VideoWire{}, b)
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

func fuzzVoice(t *testing.T, b []byte) {
	if v, err := ParseVoiceC2S(b); err == nil {
		if len(v.Sealed) <= SealedOverhead || len(v.Sealed) > SealedOverhead+MaxOpus || !bytes.Equal(AppendVoiceC2S(nil, v), b) {
			t.Fatalf("voice c2s round trip: %+v", v)
		}
	}
	if u, v, err := ParseVoiceS2C(b); err == nil && !bytes.Equal(AppendVoiceS2C(nil, u, v), b) {
		t.Fatalf("voice s2c round trip: %+v", v)
	}
}

func fuzzPair(t *testing.T, b []byte) {
	if to, op, err := ParsePairC2S(b); err == nil && (len(op) == 0 || len(op) > MaxPairOpaque || !bytes.Equal(AppendPairC2S(nil, to, op), b)) {
		t.Fatal("pair c2s round trip")
	}
	if from, op, err := ParsePairS2C(b); err == nil && (len(op) == 0 || len(op) > MaxPairOpaque || !bytes.Equal(AppendPairS2C(nil, from, op), b)) {
		t.Fatal("pair s2c round trip")
	}
	if st, h, err := ParseStatus(b); err == nil && !bytes.Equal(AppendStatus(nil, st, h), b) {
		t.Fatal("status round trip")
	}
	ParseUpdateRequired(b)
	k := MAC1Key([32]byte{1})
	CheckOtherVersionInit(&k, b)
}
