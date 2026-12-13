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

// OpenVideoWith opens a server-to-client video payload with kr.
func OpenVideoWith(kr *e2e.Keyring, pl []byte) (sharer uint8, ok bool) {
	sharer, w, err := proto.ParseVideoWireS2C(pl)
	if err != nil {
		return 0, false
	}
	_, err = kr.OpenPacket(sharer, e2e.StreamShareVideo, w.KeyEpoch, aadVideo(w.KeyEpoch, w.Stream, w.Seq), w.Sealed)
	return sharer, err == nil
}

// OpenShareAudioWith opens a server-to-client share sound payload with kr.
func OpenShareAudioWith(kr *e2e.Keyring, pl []byte) (sharer uint8, ok bool) {
	sharer, w, err := proto.ParseShareAudioWireS2C(pl)
	if err != nil {
		return 0, false
	}
	_, err = kr.OpenPacket(sharer, e2e.StreamShareAudio, w.KeyEpoch, aadShareAudio(w.KeyEpoch, w.Stream), w.Sealed)
	return sharer, err == nil
}

// TestWatchKeyed reports whether the share key of sharer arrived.
func (s *Session) TestWatchKeyed(sharer uint8) bool {
	m := s.mp.Load()
	m.mu.Lock()
	defer m.mu.Unlock()
	w := m.watching[sharer]
	return w != nil && w.keyed
}

// TestShareKeyID returns the identity of this session's current share key.
func (s *Session) TestShareKeyID() (epoch uint32, id uint8, ok bool) {
	ss := s.mp.Load().share_.Load()
	if ss == nil {
		return 0, 0, false
	}
	return ss.key.Epoch, ss.key.KeyID, true
}

// TestWatcherCount is how many members this session holds the share key for.
func (s *Session) TestWatcherCount() int {
	m := s.mp.Load()
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.watchers)
}
