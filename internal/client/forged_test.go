package client

import (
	"testing"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/proto"
	"squadvoice/internal/vstream"
)

// forgeAs makes a voice packet that opens as the sender of key, made by the
// member whose device key is sign and who holds the sender key (every member
// does). The counters are pushed far ahead, so a window that a forgery moved
// would refuse the sender's real packets.
func forgeAs(t *testing.T, key e2e.SenderKey, sign *labNode, seq uint16) []byte {
	t.Helper()
	s := e2e.NewSealer(key, sign.m.sign)
	for i := 0; i < 3000; i++ {
		if _, _, _, err := s.Seal(e2e.StreamVoice, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	sealed, err := s.SealPacket(e2e.StreamVoice, aadVoice(key.Epoch, seq, 0), []byte("words Ann never said"))
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

// A member who holds Ann's sender key cannot speak as Ann: the forwarder (here:
// the test, which delivers the packet under Ann's user ID, as a forwarder that
// helps the forger would) cannot make it play, and Ann's real packets still do.
// Once with the owner in the room (keys verified with the member list) and once
// without it (keys verified with the owner's registry).
func TestMemberCannotSpeakAsAnotherMember(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, own, ann, bob, xan, docs := ownedLab(t)
		*docs = l.registryEntries(1, ownerRoomEntries(ann, bob, xan))
		l.talkAll("hosted", ann, bob, xan)
		l.until("the registry", 8*time.Second, func() bool { return ann.m.regVersionLocked() == 1 })

		check := func(what string) {
			t.Helper()
			key := ann.m.room_.Load().key
			for i := 0; i < 5; i++ {
				seq := uint16(500 + i)
				forged := forgeAs(t, key, xan, seq)
				if bob.hear(ann.uid, key.Epoch, seq, forged) {
					t.Fatalf("%s: Bob plays a packet Xan made as Ann (%d)", what, i)
				}
				l.run(50 * time.Millisecond)
			}
			for i := 0; i < 5; i++ {
				if !l.canHear(bob, ann) {
					t.Fatalf("%s: Bob no longer hears Ann's real packets (%d)", what, i)
				}
			}
		}
		check("owner present")

		l.leave(own)
		l.setOwner(0)
		l.run(500 * time.Millisecond)
		l.talkAll("without the owner", ann, bob)
		check("owner away")
	})
}

// Nothing Xan can build as Ann opens at the receiver, whatever the stream.
func TestForgedStreamsAreRefused(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, own, ann, bob, xan, docs := ownedLab(t)
		_ = own
		*docs = l.registryEntries(1, ownerRoomEntries(ann, bob, xan))
		l.talkAll("hosted", ann, bob, xan)
		key := ann.m.room_.Load().key
		s := e2e.NewSealer(key, xan.m.sign)
		for _, st := range []e2e.StreamType{e2e.StreamVoice, e2e.StreamMusic, e2e.StreamTrackData, e2e.StreamState} {
			sealed, err := s.SealPacket(st, aadVoice(key.Epoch, 1, 0), []byte("x"))
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := bob.m.open(ann.uid, st, key.Epoch, aadVoice(key.Epoch, 1, 0), sealed); ok {
				t.Fatalf("stream %d: a forged packet opened as Ann", st)
			}
		}
	})
}

// The constants that are kept in step by hand are in step, and the largest
// signed video fragment fits one datagram.
func TestSignedSizesAgree(t *testing.T) {
	if proto.SealedOverhead != e2e.SignedOverhead {
		t.Fatalf("proto.SealedOverhead %d, e2e.SignedOverhead %d", proto.SealedOverhead, e2e.SignedOverhead)
	}
	if vstream.MaxChunk != proto.MaxVideoChunk {
		t.Fatalf("vstream.MaxChunk %d, proto.MaxVideoChunk %d", vstream.MaxChunk, proto.MaxVideoChunk)
	}
	big := proto.AppendVideoWireS2C(nil, 1, proto.VideoWire{Sealed: make([]byte, proto.SealedOverhead+proto.VideoInnerLen+proto.MaxVideoChunk)})
	if len(big) > proto.MaxPlaintext {
		t.Fatalf("the largest video datagram is %d bytes, the limit %d", len(big), proto.MaxPlaintext)
	}
}
