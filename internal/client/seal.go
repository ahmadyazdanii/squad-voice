package client

import (
	"crypto/sha256"
	"encoding/binary"

	"squadvoice/internal/e2e"
	"squadvoice/internal/proto"
)

// Sealing and opening of content (docs/11, section 11.9). The additional data
// of every seal is the clear routing header of the message, in its client to
// server form, so a forwarder that changes any routing field makes the receiver
// fail to open the packet. The sender's user ID is not part of it: the receiver
// selects the key by that ID, so a swapped ID selects another member's key and
// fails the same way.
//
// The retransmit flag of a video fragment is left out of its additional data
// because the forwarder sets it itself on the repair copies it sends.

func aadVoice(epoch uint32, seq uint16, flags byte) []byte {
	b := make([]byte, 0, 8)
	b = append(b, proto.MsgVoiceC2S)
	b = binary.BigEndian.AppendUint32(b, epoch)
	b = binary.BigEndian.AppendUint16(b, seq)
	return append(b, flags)
}

func aadVideo(epoch uint32, stream uint8, seq uint16) []byte {
	b := make([]byte, 0, 8)
	b = append(b, proto.MsgVideoC2S)
	b = binary.BigEndian.AppendUint32(b, epoch)
	b = append(b, stream)
	return binary.BigEndian.AppendUint16(b, seq)
}

func aadShareAudio(epoch uint32, stream uint8) []byte {
	b := make([]byte, 0, 6)
	b = append(b, proto.MsgShareAudioC2S)
	b = binary.BigEndian.AppendUint32(b, epoch)
	return append(b, stream)
}

func aadMusicAudio(epoch uint32, mepoch uint8, seq uint16) []byte {
	b := make([]byte, 0, 8)
	b = append(b, proto.MsgMusicAudioC2S)
	b = binary.BigEndian.AppendUint32(b, epoch)
	b = append(b, mepoch)
	return binary.BigEndian.AppendUint16(b, seq)
}

// aadMusicApp is the additional data of the sealed application name of a
// MusicState; a MusicInfo is rebuilt into it (the forwarder only repeats the
// player's sealed name and sets the flags to MusicActive).
func aadMusicApp(epoch uint32, mepoch, quality uint8) []byte {
	b := make([]byte, 0, 8)
	b = append(b, proto.MsgMusicState, proto.MusicActive, mepoch, quality)
	return binary.BigEndian.AppendUint32(b, epoch)
}

func aadMeta(m proto.MusicMetaWire) []byte {
	b := make([]byte, 0, 10)
	b = append(b, proto.MsgMusicMeta)
	b = binary.BigEndian.AppendUint32(b, m.KeyEpoch)
	return append(b, m.Epoch, m.Version, m.Kind, m.ArtChunks, m.ArtIdx)
}

// sealRoom seals with this member's room key and returns the epoch of that key
// and the sealed packet. It fails when there is no key (not in the member list).
func (m *member) sealRoom(stream e2e.StreamType, aad func(epoch uint32) []byte, pt []byte) (epoch uint32, sealed []byte, err error) {
	rs := m.room_.Load()
	if rs == nil {
		return 0, nil, ErrNotConnected
	}
	sealed, err = rs.s.SealPacket(stream, aad(rs.epoch), pt)
	return rs.epoch, sealed, err
}

// sealShare is sealRoom for the share key.
func (m *member) sealShare(stream e2e.StreamType, aad func(epoch uint32) []byte, pt []byte) (epoch uint32, sealed []byte, err error) {
	ss := m.share_.Load()
	if ss == nil {
		return 0, nil, ErrNotConnected
	}
	sealed, err = ss.s.SealPacket(stream, aad(ss.epoch), pt)
	return ss.epoch, sealed, err
}

// open opens a packet of sender. Failures are counted, nothing more: a packet
// that does not open is dropped silently.
func (m *member) open(sender uint8, stream e2e.StreamType, epoch uint32, aad, sealed []byte) ([]byte, bool) {
	pt, err := m.kr.OpenPacket(sender, stream, epoch, aad, sealed)
	if err != nil {
		if err == e2e.ErrNoKey {
			m.noKey.Add(1)
		} else {
			m.openFail.Add(1)
		}
		return nil, false
	}
	return pt, true
}

// Stats counts what could not be opened since the session began, for tests and
// diagnostics.
type E2EStats struct {
	// NoKey: packets for which no key was held (a key not delivered yet, or
	// the key of a member who is not in the list, or a removed member's).
	NoKey uint64
	// OpenFailed: packets that failed authentication or were replays.
	OpenFailed uint64
	// Epoch is the epoch of the member list this session holds (0: none).
	Epoch uint32
	// RoomKey and ShareKey identify the keys this session seals with now (zero
	// when there is none): the epoch, the key ID and a fingerprint, a hash of
	// the key that does not reveal it. Tests use them to check that no key is
	// ever used twice (for example across a restart).
	RoomKey, ShareKey KeyInfo
}

// KeyInfo identifies a sender key without giving it away.
type KeyInfo struct {
	Epoch       uint32
	KeyID       uint8
	Fingerprint uint64
}

func keyInfo(k *e2e.SenderKey) KeyInfo {
	h := sha256.Sum256(append([]byte("squadvoice key fingerprint"), k.Secret[:]...))
	return KeyInfo{Epoch: k.Epoch, KeyID: k.KeyID, Fingerprint: binary.BigEndian.Uint64(h[:8])}
}

func infoOf(ss *sealState) KeyInfo {
	if ss == nil {
		return KeyInfo{}
	}
	return ss.info
}

// E2EStats returns the counters.
func (s *Session) E2EStats() E2EStats {
	m := s.mp.Load()
	if m == nil {
		return E2EStats{}
	}
	return E2EStats{NoKey: m.noKey.Load(), OpenFailed: m.openFail.Load(), Epoch: m.rosterEpoch(),
		RoomKey: infoOf(m.room_.Load()), ShareKey: infoOf(m.share_.Load())}
}

// openMusicInfo turns the forwarder's MusicInfo into the opened form: the
// application name is the player's sealed one. The forwarder repeats the last
// sealed name it has, so the same sealed bytes can arrive again, and a replay
// is refused by design; the name opened last for that player and stream is used
// then.
func (m *member) openMusicInfo(w proto.MusicInfoWire) proto.MusicInfo {
	info := proto.MusicInfo{Flags: w.Flags, Player: w.Player, Epoch: w.Epoch, Quality: w.Quality}
	m.appMu.Lock()
	defer m.appMu.Unlock()
	if !w.Active() {
		m.app = appName{}
		return info
	}
	if pt, ok := m.open(w.Player, e2e.StreamState, w.KeyEpoch, aadMusicApp(w.KeyEpoch, w.Epoch, w.Quality), w.Sealed); ok {
		m.app = appName{player: w.Player, epoch: w.Epoch, name: proto.SanitizeText(string(pt), proto.MaxMusicApp), set: true}
	}
	if m.app.set && m.app.player == w.Player && m.app.epoch == w.Epoch {
		info.App = m.app.name
	}
	return info
}

// appName is the application name of the music last opened.
type appName struct {
	player, epoch uint8
	name          string
	set           bool
}
