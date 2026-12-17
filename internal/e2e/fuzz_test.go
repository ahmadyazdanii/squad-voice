package e2e

import (
	"bytes"
	"crypto/ed25519"
	"testing"
)

// FuzzRoster: a signed roster that parses re-encodes to the same body, and the
// parser never panics or accepts a different encoding of the same value.
func FuzzRoster(f *testing.F) {
	h, a := newTestDevice(f, 1), newTestDevice(f, 2)
	signed, _ := testRoster(f, h, 3, a).Sign(h.sign)
	f.Add(signed)
	f.Add(signed[:len(signed)-1])
	f.Add([]byte{})
	f.Add(bytes.Repeat([]byte{0xff}, MaxSignedRosterLen+1))
	f.Fuzz(func(t *testing.T, b []byte) {
		r, body, _, err := parseSignedStructure(b)
		if err == nil {
			re, err := r.marshalBody()
			if err != nil || !bytes.Equal(re, body) {
				t.Fatal("accepted a non-canonical roster")
			}
		}
		// with the pinned host from the corpus: verification must not panic
		ParseSignedRoster(b, h.pub())
		NewRosterTracker(testRoom, h.pub()).Accept(b)
	})
}

// FuzzPairMessages feeds every pairwise message decoder.
func FuzzPairMessages(f *testing.F) {
	a := newTestDevice(f, 1)
	j, _ := NewJoinRequest(a.sign, a.kp.Public, "Alice")
	jb, _ := j.Marshal()
	f.Add(jb)
	rs, _ := testRoster(f, a, 1).Sign(a.sign)
	ru, _ := MarshalRosterUpdate(rs)
	f.Add(ru)
	rk, _ := NewSenderKey(ClassRoom, 1, 1)
	sk, _ := MarshalSenderKey(2, rk)
	f.Add(sk)
	sh, _ := NewSenderKey(ClassShare, 1, 1)
	shk, _ := MarshalShareKey(3, sh)
	f.Add(shk)
	f.Add(MarshalWatchRequest(1))
	f.Add(MarshalWatchStop(1))
	hello, _ := NewHostHello(a.sign, a.kp.Public, RoomID{1, 2, 3, 4, 5, 6, 7, 8})
	f.Add(hello)
	f.Add(MarshalHelloRequest())
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		PairMessageType(b)
		if id, room, err := DecodeHostHello(b, a.kp.Public); err == nil {
			// canonical: the same keys and room give the same bytes
			if !bytes.Equal(id.Ed25519, a.sign.Public().(ed25519.PublicKey)) || room == (RoomID{}) {
				t.Fatal("hello accepted with another key or an empty room")
			}
			if re, err := NewHostHello(a.sign, id.X25519, room); err != nil || !bytes.Equal(re, b) {
				t.Fatal("hello not canonical")
			}
			// the same bytes never verify for another device key
			other := a.kp.Public
			other[0] ^= 1
			if _, _, err := DecodeHostHello(b, other); err == nil {
				t.Fatal("hello accepted for another device key")
			}
		}
		if DecodeHelloRequest(b) == nil && !bytes.Equal(MarshalHelloRequest(), b) {
			t.Fatal("hello request not canonical")
		}
		if j, err := DecodeJoinRequest(b); err == nil {
			re, err := j.Marshal()
			if err != nil || !bytes.Equal(re, b) {
				t.Fatal("join request not canonical")
			}
		}
		if r, err := DecodeRosterUpdate(b); err == nil {
			re, err := MarshalRosterUpdate(r)
			if err != nil || !bytes.Equal(re, b) {
				t.Fatal("roster update not canonical")
			}
		}
		if len(b) > 1 {
			if k, err := DecodeSenderKey(b, b[1]); err == nil {
				re, err := MarshalSenderKey(b[1], k)
				if err != nil || !bytes.Equal(re, b) {
					t.Fatal("sender key not canonical")
				}
				if _, err := DecodeSenderKey(b, b[1]+1); err == nil {
					t.Fatal("sender mismatch accepted")
				}
			}
		}
		if len(b) < 2 {
			DecodeShareKey(b, 0)
		} else if s, k, err := DecodeShareKey(b, b[1]); err == nil {
			re, err := MarshalShareKey(s, k)
			if err != nil || !bytes.Equal(re, b) {
				t.Fatal("share key not canonical")
			}
		}
		if s, err := DecodeWatchRequest(b); err == nil && !bytes.Equal(MarshalWatchRequest(s), b) {
			t.Fatal("watch request not canonical")
		}
		if s, err := DecodeWatchStop(b); err == nil && !bytes.Equal(MarshalWatchStop(s), b) {
			t.Fatal("watch stop not canonical")
		}
	})
}

// FuzzSealed: the packet header parser and the keyring's Open on hostile input.
func FuzzSealed(f *testing.F) {
	k, _ := NewSenderKey(ClassRoom, 1, 1)
	p, _ := NewSealer(k, testSign).SealPacket(StreamVoice, []byte("h"), []byte("data"))
	f.Add(p, []byte("h"), uint8(StreamVoice))
	f.Add([]byte{}, []byte{}, uint8(0))
	f.Fuzz(func(t *testing.T, packet, header []byte, stream uint8) {
		if id, ctr, ct, err := ParseSealed(packet); err == nil {
			re, err := PackSealed(id, ctr, ct)
			if err != nil || !bytes.Equal(re, packet) {
				t.Fatal("sealed packet not canonical")
			}
		}
		r := NewKeyring(newClock().now)
		r.Add(1, k, testPub)
		if pt, err := r.OpenPacket(1, StreamType(stream), 1, header, packet); err == nil {
			// only the genuine packet (or an equal one) may open
			if !bytes.Equal(packet, p) || string(pt) != "data" {
				t.Fatal("hostile packet opened")
			}
		}
	})
}

// FuzzPairChannel feeds hostile bytes to both handshake roles and to an
// established channel.
func FuzzPairChannel(f *testing.F) {
	a, b := newTestDevice(f, 1), newTestDevice(f, 2)
	i, r := handshakePair(f, PairIK, testRoom, a, b)
	m, _ := i.Seal([]byte("hello"))
	f.Add(m, uint8(0))
	ini, _ := NewPairInitiator(PairIK, testRoom, a.kp, b.kp.Public)
	m1, _, _ := ini.Handshake(nil)
	f.Add(m1, uint8(1))
	f.Add([]byte{}, uint8(2))
	f.Fuzz(func(t *testing.T, data []byte, mode uint8) {
		switch mode % 4 {
		case 0: // established channel (replays of the corpus message are refused)
			r.Open(data)
		case 1: // IK responder
			c, _ := NewPairResponder(PairIK, testRoom, b.kp, nil)
			c.Handshake(data)
		case 2: // KK responder
			c, _ := NewPairResponder(PairKK, testRoom, b.kp, &a.kp.Public)
			c.Handshake(data)
		case 3: // initiator waiting for message 2
			c, _ := NewPairInitiator(PairKK, testRoom, a.kp, b.kp.Public)
			c.Handshake(nil)
			c.Handshake(data)
		}
	})
}

// FuzzRegistry: a registry that parses re-encodes to the same bytes.
func FuzzRegistry(f *testing.F) {
	o := newTestDevice(f, 1)
	signed, _ := testRegistry(f, o, 3, newTestDevice(f, 2), newTestDevice(f, 3)).Sign(o.sign)
	f.Add(signed)
	f.Add(signed[:len(signed)-1])
	f.Add([]byte{})
	f.Add(bytes.Repeat([]byte{0xff}, MaxSignedRegistry+1))
	withEnded := testRegistry(f, o, 4, newTestDevice(f, 2))
	withEnded.MinPass = 0x01020304
	withEnded.Ended = []PassID{{1}, {2}, {3}}
	signedEnded, _ := withEnded.Sign(o.sign)
	f.Add(signedEnded)
	f.Fuzz(func(t *testing.T, b []byte) {
		if r, body, _, err := parseSignedRegistryStructure(b); err == nil {
			re, err := r.marshalBody()
			if err != nil || !bytes.Equal(re, body) {
				t.Fatal("accepted a non-canonical registry")
			}
		}
		ParseSignedRegistry(b, o.pub())
		NewRegistryTracker(testRoom, o.pub()).Accept(b)
	})
}

// FuzzRules: signed rules decode only from their one canonical encoding.
func FuzzRules(f *testing.F) {
	o := newTestDevice(f, 1)
	signed, _ := (&Rules{Room: testRoom, Version: 2, Owner: o.pub(), Share: PolicyOwnerOnly, VideoLimitKbps: 2500, Locked: true}).Sign(o.sign)
	f.Add(signed)
	f.Add(signed[:len(signed)-1])
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		if r, body, _, err := parseSignedRulesStructure(b); err == nil {
			re, err := r.marshalBody()
			if err != nil || !bytes.Equal(re, body) {
				t.Fatal("accepted non-canonical rules")
			}
		}
		ParseSignedRules(b, o.pub())
		NewRulesTracker(testRoom, o.pub()).Accept(b)
	})
}

// FuzzRelayMove: a relay move decodes only from its canonical encoding.
func FuzzRelayMove(f *testing.F) {
	o := newTestDevice(f, 1)
	signed, _ := (&RelayMove{Room: testRoom, Version: 1, Address: []byte("relay-address-bytes")}).Sign(o.sign)
	f.Add(signed)
	f.Add(signed[:len(signed)-1])
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		if m, err := DecodeRelayMove(b); err == nil {
			// re-encode the structure (signature bytes are copied from the input)
			part, err := m.signedPart()
			if err != nil {
				t.Fatal(err)
			}
			re := append(append([]byte{MsgRelayMove}, part...), b[len(b)-64:]...)
			if !bytes.Equal(re, b) {
				t.Fatal("relay move not canonical")
			}
		}
		VerifyRelayMove(b, testRoom, o.pub().Ed25519)
		NewRelayMoveTracker(testRoom, o.pub().Ed25519).Accept(b)
	})
}

// FuzzGuestPass: a pass decodes only from its one canonical encoding.
func FuzzGuestPass(f *testing.F) {
	o, g := newTestDevice(f, 1), newTestDevice(f, 2)
	signed, _ := testPass(f, g).Sign(o.sign)
	f.Add(signed)
	f.Add(signed[:len(signed)-1])
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		if p, body, _, err := parseGuestPassStructure(b); err == nil {
			re, err := p.marshalBody()
			if err != nil || !bytes.Equal(re, body) {
				t.Fatal("guest pass not canonical")
			}
		}
		VerifyGuestPass(b, testRoom, o.pub().Ed25519)
		NewPassSet().Admit(b, testRoom, o.pub().Ed25519, g.pub())
	})
}
