package client

import (
	"squadvoice/internal/e2e"
	"squadvoice/internal/proto"
)

// Test hooks: they let the tests of this package (and its external test
// package) play the part of a forwarder, or of a member who kept its keys.

// TestSealVoice seals a voice frame with this session's current room key and
// returns the client-to-server payload, without sending it.
func (s *Session) TestSealVoice(seq uint16, flags byte, opus []byte) ([]byte, error) {
	m := s.mp.Load()
	epoch, sealed, err := m.sealRoom(e2e.StreamVoice, func(ep uint32) []byte { return aadVoice(ep, seq, flags) }, opus)
	if err != nil {
		return nil, err
	}
	return proto.AppendVoiceC2S(nil, proto.Voice{Epoch: epoch, Seq: seq, Flags: flags, Sealed: sealed}), nil
}

// TestKeyring returns the keyring the session opens content with.
func (s *Session) TestKeyring() *e2e.Keyring { return s.mp.Load().kr }

// TestDetachKeyring takes the keys the session holds away from it, as a
// member that is removed from the room but keeps what it has learned would
// keep them. The session gets an empty keyring. Call it while no content
// flows to the session.
func (s *Session) TestDetachKeyring() *e2e.Keyring {
	m := s.mp.Load()
	old := m.kr
	m.kr = e2e.NewKeyring(nil)
	return old
}

// OpenVoiceWith opens a server-to-client voice payload with kr, the way a
// receiver does.
func OpenVoiceWith(kr *e2e.Keyring, pl []byte) (uid uint8, opus []byte, err error) {
	uid, v, err := proto.ParseVoiceS2C(pl)
	if err != nil {
		return 0, nil, err
	}
	opus, err = kr.OpenPacket(uid, e2e.StreamVoice, v.Epoch, aadVoice(v.Epoch, v.Seq, v.Flags), v.Sealed)
	return uid, opus, err
}

// TestSealedOverhead is what sealing adds, as e2e defines it.
const TestSealedOverhead = e2e.SealedOverhead
