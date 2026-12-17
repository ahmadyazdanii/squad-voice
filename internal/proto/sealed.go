package proto

import "encoding/binary"

// Sealed content (protocol v2). Voice, screen share video and sound, and the
// music player carry their content end to end encrypted: each message is a
// small routing header in the clear (what the forwarder needs to relay, repair
// and rate-limit it) followed by a sealed blob that only the room's members can
// open (see docs/11-e2e-and-relay.md, section 11.9). The header is also the
// additional data of the seal, so a forwarder cannot change it unnoticed.
//
// This file holds the framing only. Sealing and opening are in the client; the
// forwarder never parses a sealed blob and holds no key for one.
//
// Every message here starts with its type, then (server to client only) the
// user ID of the sender, set by the forwarder from the session, then the clear
// header, then the sealed blob. Key epoch is the epoch of the key that sealed
// the blob: the roster epoch for room content, the share epoch for a share.

// Inner (sealed) layouts. The plaintext that is sealed is the fixed part
// below followed by the data.
const (
	// VideoInnerLen: frame(2) frag(2) frags(2) flags(1) ts(4).
	VideoInnerLen = 11
	// ShareAudioInnerLen: seq(2) ts(4) flags(1).
	ShareAudioInnerLen = 7
	// MusicAudioInnerLen: ts(4) flags(1).
	MusicAudioInnerLen = 5
)

// Sealed blob bounds. A blob is SealedOverhead bytes longer than its plaintext:
// the sealed packet (key ID, counter, tag) and the sender's signature.
const (
	minVideoSealed = SealedOverhead + VideoInnerLen + 1
	maxVideoSealed = SealedOverhead + VideoInnerLen + MaxVideoChunk

	minShareAudioSealed = SealedOverhead + ShareAudioInnerLen + 1
	maxShareAudioSealed = SealedOverhead + ShareAudioInnerLen + MaxShareAudio

	minMusicAudioSealed = SealedOverhead + MusicAudioInnerLen + 1
	maxMusicAudioSealed = SealedOverhead + MusicAudioInnerLen + MaxMusicAudio

	// Music track data: the sealed text is tlen(1) title alen(1) artist
	// artLen(2); the sealed art chunk is its data.
	maxMetaTextInner = 1 + MaxMusicTitle + 1 + MaxMusicArtist + 2
	minMetaTextInner = 1 + 1 + 2
)

// The largest message of every sealed kind, in its server-to-client form, must
// fit one datagram: a negative constant does not compile.
const (
	_ = uint(MaxPlaintext - (VoiceS2CHeaderLen + SealedOverhead + MaxOpus))
	_ = uint(MaxPlaintext - (VideoWireS2CHeaderLen + maxVideoSealed))
	_ = uint(MaxPlaintext - (ShareAudioWireS2CHeaderLen + maxShareAudioSealed))
	_ = uint(MaxPlaintext - (MusicAudioWireS2CHeaderLen + maxMusicAudioSealed))
	_ = uint(MaxPlaintext - (MusicMetaWireS2CHeaderLen + SealedOverhead + MusicArtChunk))
	_ = uint(MaxPlaintext - (MusicInfoWireLen + SealedOverhead + MaxMusicApp))
)

// ---- video -----------------------------------------------------------------

// VideoWire is one sealed video fragment as the forwarder sees it. Only the
// stream epoch, the sequence number and the retransmit flag are clear; the
// frame number, fragment index, keyframe flag, timestamp and the H.264 bytes are
// sealed (see VideoInner).
type VideoWire struct {
	KeyEpoch uint32
	Stream   uint8
	Seq      uint16
	// Retransmit marks a repair copy. It is the only clear flag, owned by
	// whoever repairs, so it is left out of the additional data.
	Retransmit bool
	Sealed     []byte
}

// Sizes of the fixed part of a sealed video payload.
const (
	VideoWireC2SHeaderLen = 9  // type, keyEpoch(4), stream, seq(2), flags
	VideoWireS2CHeaderLen = 10 // type, sharer, then the same
	// VideoWireS2CFlagsOffset is where the flags byte sits in a sealed
	// VideoS2C payload; the forwarder sets VideoRetransmit there on repairs.
	VideoWireS2CFlagsOffset = 9
)

func (v *VideoWire) appendHeader(dst []byte) []byte {
	dst = binary.BigEndian.AppendUint32(dst, v.KeyEpoch)
	dst = append(dst, v.Stream)
	dst = binary.BigEndian.AppendUint16(dst, v.Seq)
	var f byte
	if v.Retransmit {
		f = VideoRetransmit
	}
	return append(dst, f)
}

// AppendVideoWireC2S appends a sealed client-to-server video fragment.
func AppendVideoWireC2S(dst []byte, v VideoWire) []byte {
	dst = append(dst, MsgVideoC2S)
	dst = v.appendHeader(dst)
	return append(dst, v.Sealed...)
}

func parseVideoWire(b []byte) (VideoWire, bool) {
	// b is the 8 header bytes after the type (and sharer) and the blob.
	if len(b) < 8+minVideoSealed || len(b) > 8+maxVideoSealed || b[7]&^VideoRetransmit != 0 {
		return VideoWire{}, false
	}
	return VideoWire{
		KeyEpoch: binary.BigEndian.Uint32(b), Stream: b[4], Seq: binary.BigEndian.Uint16(b[5:]),
		Retransmit: b[7]&VideoRetransmit != 0, Sealed: b[8:],
	}, true
}

// ParseVideoWireC2S parses a sealed client-to-server video fragment. Unknown
// flag bits are refused.
func ParseVideoWireC2S(p []byte) (VideoWire, error) {
	if len(p) < 1 || p[0] != MsgVideoC2S {
		return VideoWire{}, ErrMalformed
	}
	v, ok := parseVideoWire(p[1:])
	if !ok {
		return VideoWire{}, ErrMalformed
	}
	return v, nil
}

// AppendVideoWireS2C appends a sealed server-to-client video fragment of sharer.
func AppendVideoWireS2C(dst []byte, sharer uint8, v VideoWire) []byte {
	dst = append(dst, MsgVideoS2C, sharer)
	dst = v.appendHeader(dst)
	return append(dst, v.Sealed...)
}

// ParseVideoWireS2C parses a sealed server-to-client video fragment.
func ParseVideoWireS2C(p []byte) (sharer uint8, v VideoWire, err error) {
	if len(p) < 2 || p[0] != MsgVideoS2C {
		return 0, VideoWire{}, ErrMalformed
	}
	v, ok := parseVideoWire(p[2:])
	if !ok {
		return 0, VideoWire{}, ErrMalformed
	}
	return p[1], v, nil
}

// AppendVideoInner appends the plaintext that is sealed: the fragment details
// and the Annex-B data. The retransmit flag is not part of it.
func AppendVideoInner(dst []byte, h VideoHeader, data []byte) []byte {
	dst = binary.BigEndian.AppendUint16(dst, h.Frame)
	dst = binary.BigEndian.AppendUint16(dst, h.Frag)
	dst = binary.BigEndian.AppendUint16(dst, h.Frags)
	dst = append(dst, h.Flags&^VideoRetransmit)
	dst = binary.BigEndian.AppendUint32(dst, h.TS)
	return append(dst, data...)
}

// ParseVideoInner parses an opened video plaintext. Stream, Seq and the
// retransmit flag come from the clear header (w); the rest from the plaintext.
// The fragment index, count and data size are checked like the plain form.
func ParseVideoInner(w VideoWire, pt []byte) (VideoHeader, []byte, error) {
	if len(pt) < VideoInnerLen+1 || pt[6]&^VideoKeyframe != 0 {
		return VideoHeader{}, nil, ErrMalformed
	}
	h := VideoHeader{
		Stream: w.Stream, Seq: w.Seq,
		Frame: binary.BigEndian.Uint16(pt), Frag: binary.BigEndian.Uint16(pt[2:]), Frags: binary.BigEndian.Uint16(pt[4:]),
		Flags: pt[6], TS: binary.BigEndian.Uint32(pt[7:]),
	}
	if w.Retransmit {
		h.Flags |= VideoRetransmit
	}
	data := pt[VideoInnerLen:]
	if !h.valid() || len(data) > MaxVideoChunk {
		return VideoHeader{}, nil, ErrMalformed
	}
	return h, data, nil
}

// ---- share sound -----------------------------------------------------------

// ShareAudioWire is one sealed frame of share sound. Only the stream epoch is
// clear (the forwarder drops sound of another epoch); sequence number,
// timestamp, flags and the Opus bytes are sealed.
type ShareAudioWire struct {
	KeyEpoch uint32
	Stream   uint8
	Sealed   []byte
}

// Sizes of the fixed part of a sealed share sound payload.
const (
	ShareAudioWireC2SHeaderLen = 6 // type, keyEpoch(4), stream
	ShareAudioWireS2CHeaderLen = 7 // type, sharer, keyEpoch(4), stream
)

// AppendShareAudioWireC2S appends a sealed client-to-server share sound payload.
func AppendShareAudioWireC2S(dst []byte, w ShareAudioWire) []byte {
	dst = append(dst, MsgShareAudioC2S)
	dst = binary.BigEndian.AppendUint32(dst, w.KeyEpoch)
	dst = append(dst, w.Stream)
	return append(dst, w.Sealed...)
}

// ParseShareAudioWireC2S parses a sealed client-to-server share sound payload.
func ParseShareAudioWireC2S(p []byte) (ShareAudioWire, error) {
	n := len(p) - ShareAudioWireC2SHeaderLen
	if n < minShareAudioSealed || n > maxShareAudioSealed || p[0] != MsgShareAudioC2S {
		return ShareAudioWire{}, ErrMalformed
	}
	return ShareAudioWire{KeyEpoch: binary.BigEndian.Uint32(p[1:]), Stream: p[5], Sealed: p[6:]}, nil
}

// AppendShareAudioWireS2C appends a sealed server-to-client share sound payload.
func AppendShareAudioWireS2C(dst []byte, sharer uint8, w ShareAudioWire) []byte {
	dst = append(dst, MsgShareAudioS2C, sharer)
	dst = binary.BigEndian.AppendUint32(dst, w.KeyEpoch)
	dst = append(dst, w.Stream)
	return append(dst, w.Sealed...)
}

// ParseShareAudioWireS2C parses a sealed server-to-client share sound payload.
func ParseShareAudioWireS2C(p []byte) (sharer uint8, w ShareAudioWire, err error) {
	n := len(p) - ShareAudioWireS2CHeaderLen
	if n < minShareAudioSealed || n > maxShareAudioSealed || p[0] != MsgShareAudioS2C {
		return 0, ShareAudioWire{}, ErrMalformed
	}
	return p[1], ShareAudioWire{KeyEpoch: binary.BigEndian.Uint32(p[2:]), Stream: p[6], Sealed: p[7:]}, nil
}

// AppendShareAudioInner appends the plaintext that is sealed.
func AppendShareAudioInner(dst []byte, h ShareAudioHeader, opus []byte) []byte {
	dst = binary.BigEndian.AppendUint16(dst, h.Seq)
	dst = binary.BigEndian.AppendUint32(dst, h.TS)
	dst = append(dst, h.Flags)
	return append(dst, opus...)
}

// ParseShareAudioInner parses an opened share sound plaintext; the stream comes
// from the clear header.
func ParseShareAudioInner(w ShareAudioWire, pt []byte) (ShareAudioHeader, []byte, error) {
	if len(pt) < ShareAudioInnerLen+1 || len(pt) > ShareAudioInnerLen+MaxShareAudio {
		return ShareAudioHeader{}, nil, ErrMalformed
	}
	return ShareAudioHeader{
		Stream: w.Stream, Seq: binary.BigEndian.Uint16(pt), TS: binary.BigEndian.Uint32(pt[2:]), Flags: pt[6],
	}, pt[ShareAudioInnerLen:], nil
}

// ---- music audio -----------------------------------------------------------

// MusicAudioWire is one sealed frame of music. The stream epoch and the
// sequence number are clear (the forwarder repairs and orders by them); the
// timestamp, flags and the Opus bytes are sealed.
type MusicAudioWire struct {
	KeyEpoch uint32
	Epoch    uint8
	Seq      uint16
	Sealed   []byte
}

// Sizes of the fixed part of a sealed music audio payload.
const (
	MusicAudioWireC2SHeaderLen = 8 // type, keyEpoch(4), epoch, seq(2)
	MusicAudioWireS2CHeaderLen = 9 // type, player, then the same
)

// AppendMusicAudioWireC2S appends a sealed client-to-server music audio payload.
func AppendMusicAudioWireC2S(dst []byte, w MusicAudioWire) []byte {
	dst = append(dst, MsgMusicAudioC2S)
	dst = binary.BigEndian.AppendUint32(dst, w.KeyEpoch)
	dst = append(dst, w.Epoch)
	dst = binary.BigEndian.AppendUint16(dst, w.Seq)
	return append(dst, w.Sealed...)
}

// ParseMusicAudioWireC2S parses a sealed client-to-server music audio payload.
func ParseMusicAudioWireC2S(p []byte) (MusicAudioWire, error) {
	n := len(p) - MusicAudioWireC2SHeaderLen
	if n < minMusicAudioSealed || n > maxMusicAudioSealed || p[0] != MsgMusicAudioC2S {
		return MusicAudioWire{}, ErrMalformed
	}
	return MusicAudioWire{KeyEpoch: binary.BigEndian.Uint32(p[1:]), Epoch: p[5], Seq: binary.BigEndian.Uint16(p[6:]), Sealed: p[8:]}, nil
}

// AppendMusicAudioWireS2C appends a sealed server-to-client music audio payload.
func AppendMusicAudioWireS2C(dst []byte, player uint8, w MusicAudioWire) []byte {
	dst = append(dst, MsgMusicAudioS2C, player)
	dst = binary.BigEndian.AppendUint32(dst, w.KeyEpoch)
	dst = append(dst, w.Epoch)
	dst = binary.BigEndian.AppendUint16(dst, w.Seq)
	return append(dst, w.Sealed...)
}

// ParseMusicAudioWireS2C parses a sealed server-to-client music audio payload.
func ParseMusicAudioWireS2C(p []byte) (player uint8, w MusicAudioWire, err error) {
	n := len(p) - MusicAudioWireS2CHeaderLen
	if n < minMusicAudioSealed || n > maxMusicAudioSealed || p[0] != MsgMusicAudioS2C {
		return 0, MusicAudioWire{}, ErrMalformed
	}
	return p[1], MusicAudioWire{KeyEpoch: binary.BigEndian.Uint32(p[2:]), Epoch: p[6], Seq: binary.BigEndian.Uint16(p[7:]), Sealed: p[9:]}, nil
}

// AppendMusicAudioInner appends the plaintext that is sealed.
func AppendMusicAudioInner(dst []byte, h MusicAudioHeader, opus []byte) []byte {
	dst = binary.BigEndian.AppendUint32(dst, h.TS)
	dst = append(dst, h.Flags)
	return append(dst, opus...)
}

// ParseMusicAudioInner parses an opened music plaintext; the epoch and the
// sequence number come from the clear header.
func ParseMusicAudioInner(w MusicAudioWire, pt []byte) (MusicAudioHeader, []byte, error) {
	if len(pt) < MusicAudioInnerLen+1 || len(pt) > MusicAudioInnerLen+MaxMusicAudio {
		return MusicAudioHeader{}, nil, ErrMalformed
	}
	return MusicAudioHeader{Epoch: w.Epoch, Seq: w.Seq, TS: binary.BigEndian.Uint32(pt), Flags: pt[4]}, pt[MusicAudioInnerLen:], nil
}

// ---- music state and info --------------------------------------------------

// MusicStateWire is a MusicState with the application name sealed (the name of
// a program is user-visible text).
type MusicStateWire struct {
	Flags    uint8
	Epoch    uint8
	Quality  uint8
	KeyEpoch uint32
	Sealed   []byte // the sealed application name, SealedOverhead to SealedOverhead+MaxMusicApp bytes
}

// MusicStateWireLen is the size of a MusicState payload without the sealed name.
const MusicStateWireLen = 8 // type, flags, epoch, quality, keyEpoch(4)

// Active reports whether music plays.
func (m MusicStateWire) Active() bool { return m.Flags&MusicActive != 0 }

func musicAppSealedOK(n int) bool { return n >= SealedOverhead && n <= SealedOverhead+MaxMusicApp }

// AppendMusicStateWire appends a MusicState payload.
func AppendMusicStateWire(dst []byte, m MusicStateWire) []byte {
	dst = append(dst, MsgMusicState, m.Flags, m.Epoch, m.Quality)
	dst = binary.BigEndian.AppendUint32(dst, m.KeyEpoch)
	return append(dst, m.Sealed...)
}

// ParseMusicStateWire parses a MusicState payload.
func ParseMusicStateWire(b []byte) (MusicStateWire, error) {
	if len(b) < MusicStateWireLen || b[0] != MsgMusicState || !musicAppSealedOK(len(b)-MusicStateWireLen) {
		return MusicStateWire{}, ErrMalformed
	}
	return MusicStateWire{Flags: b[1], Epoch: b[2], Quality: b[3], KeyEpoch: binary.BigEndian.Uint32(b[4:]), Sealed: b[8:]}, nil
}

// MusicInfoWire is a MusicInfo with the sealed name of the player's application,
// as the player sent it. An inactive info carries no name and key epoch 0.
type MusicInfoWire struct {
	Flags    uint8
	Player   uint8
	Epoch    uint8
	Quality  uint8
	KeyEpoch uint32
	Sealed   []byte
}

// MusicInfoWireLen is the size of a MusicInfo payload without the sealed name.
const MusicInfoWireLen = 9 // type, flags, player, epoch, quality, keyEpoch(4)

// Active reports whether music plays.
func (m MusicInfoWire) Active() bool { return m.Flags&MusicActive != 0 }

// AppendMusicInfoWire appends a MusicInfo payload.
func AppendMusicInfoWire(dst []byte, m MusicInfoWire) []byte {
	dst = append(dst, MsgMusicInfo, m.Flags, m.Player, m.Epoch, m.Quality)
	dst = binary.BigEndian.AppendUint32(dst, m.KeyEpoch)
	return append(dst, m.Sealed...)
}

// ParseMusicInfoWire parses a MusicInfo payload: an active one carries a sealed
// name, an inactive one nothing more.
func ParseMusicInfoWire(b []byte) (MusicInfoWire, error) {
	if len(b) < MusicInfoWireLen || b[0] != MsgMusicInfo {
		return MusicInfoWire{}, ErrMalformed
	}
	m := MusicInfoWire{Flags: b[1], Player: b[2], Epoch: b[3], Quality: b[4], KeyEpoch: binary.BigEndian.Uint32(b[5:]), Sealed: b[9:]}
	if m.Active() {
		if !musicAppSealedOK(len(m.Sealed)) {
			return MusicInfoWire{}, ErrMalformed
		}
	} else if len(m.Sealed) != 0 || m.KeyEpoch != 0 {
		return MusicInfoWire{}, ErrMalformed
	}
	return m, nil
}

// ---- music track data ------------------------------------------------------

// MusicMetaWire is a piece of track data with its content sealed. The clear
// part is what the forwarder needs to cache and order the pieces: the stream
// epoch, the track version, the kind, the number of art chunks announced and
// the index of this chunk. The title, the artist, the picture size and the
// picture bytes are sealed (see AppendMetaInner).
type MusicMetaWire struct {
	KeyEpoch  uint32
	Epoch     uint8
	Version   uint8
	Kind      uint8 // MetaText or MetaArt
	ArtChunks uint8 // text: chunks announced (0: no picture); art: chunks of the picture
	ArtIdx    uint8 // art: index of this chunk; 0 for text
	Sealed    []byte
}

// Sizes of the fixed part of a sealed music meta payload.
const (
	MusicMetaWireC2SHeaderLen = 10 // type, keyEpoch(4), epoch, version, kind, artChunks, artIdx
	MusicMetaWireS2CHeaderLen = 11 // type, player, then the same
)

func (m *MusicMetaWire) appendHeader(dst []byte) []byte {
	dst = binary.BigEndian.AppendUint32(dst, m.KeyEpoch)
	return append(dst, m.Epoch, m.Version, m.Kind, m.ArtChunks, m.ArtIdx)
}

func parseMusicMetaWire(b []byte) (MusicMetaWire, error) {
	// b is the 9 header bytes after the type (and player) and the blob.
	if len(b) < 9 {
		return MusicMetaWire{}, ErrMalformed
	}
	m := MusicMetaWire{KeyEpoch: binary.BigEndian.Uint32(b), Epoch: b[4], Version: b[5], Kind: b[6], ArtChunks: b[7], ArtIdx: b[8], Sealed: b[9:]}
	if int(m.ArtChunks) > MaxMusicArtChunks {
		return MusicMetaWire{}, ErrMalformed
	}
	n := len(m.Sealed)
	switch m.Kind {
	case MetaText:
		if m.ArtIdx != 0 || n < SealedOverhead+minMetaTextInner || n > SealedOverhead+maxMetaTextInner {
			return MusicMetaWire{}, ErrMalformed
		}
	case MetaArt:
		if m.ArtChunks == 0 || m.ArtIdx >= m.ArtChunks || n < SealedOverhead+1 || n > SealedOverhead+MusicArtChunk {
			return MusicMetaWire{}, ErrMalformed
		}
	default:
		return MusicMetaWire{}, ErrMalformed
	}
	return m, nil
}

// AppendMusicMetaWireC2S appends a sealed client-to-server music meta payload.
func AppendMusicMetaWireC2S(dst []byte, m MusicMetaWire) []byte {
	dst = append(dst, MsgMusicMeta)
	dst = m.appendHeader(dst)
	return append(dst, m.Sealed...)
}

// ParseMusicMetaWireC2S parses a sealed client-to-server music meta payload.
func ParseMusicMetaWireC2S(p []byte) (MusicMetaWire, error) {
	if len(p) < 1 || p[0] != MsgMusicMeta {
		return MusicMetaWire{}, ErrMalformed
	}
	return parseMusicMetaWire(p[1:])
}

// AppendMusicMetaWireS2C appends a sealed server-to-client music meta payload
// of the player.
func AppendMusicMetaWireS2C(dst []byte, player uint8, m MusicMetaWire) []byte {
	dst = append(dst, MsgMusicMetaS2C, player)
	dst = m.appendHeader(dst)
	return append(dst, m.Sealed...)
}

// ParseMusicMetaWireS2C parses a sealed server-to-client music meta payload.
func ParseMusicMetaWireS2C(p []byte) (player uint8, m MusicMetaWire, err error) {
	if len(p) < 2 || p[0] != MsgMusicMetaS2C {
		return 0, MusicMetaWire{}, ErrMalformed
	}
	m, err = parseMusicMetaWire(p[2:])
	return p[1], m, err
}

// AppendMetaInner appends the plaintext of a sealed meta piece: for text, the
// title, the artist and the picture size; for an art chunk, its data.
func AppendMetaInner(dst []byte, m MusicMeta) []byte {
	if m.Kind != MetaText {
		return append(dst, m.Data...)
	}
	t, a := m.Title, m.Artist
	if len(t) > MaxMusicTitle {
		t = t[:MaxMusicTitle]
	}
	if len(a) > MaxMusicArtist {
		a = a[:MaxMusicArtist]
	}
	dst = append(dst, byte(len(t)))
	dst = append(dst, t...)
	dst = append(dst, byte(len(a)))
	dst = append(dst, a...)
	return binary.BigEndian.AppendUint16(dst, m.ArtLen)
}

// ParseMetaInner rebuilds a MusicMeta from the clear header and the opened
// plaintext, applying the checks of the plain form (sizes, consistency of the
// picture length with the chunk count) and sanitizing the text.
func ParseMetaInner(w MusicMetaWire, pt []byte) (MusicMeta, error) {
	m := MusicMeta{Epoch: w.Epoch, Version: w.Version, Kind: w.Kind, ArtChunks: w.ArtChunks, ArtIdx: w.ArtIdx}
	switch w.Kind {
	case MetaText:
		if len(pt) < minMetaTextInner || int(pt[0]) > MaxMusicTitle || len(pt) < 1+int(pt[0])+1 {
			return MusicMeta{}, ErrMalformed
		}
		tl := int(pt[0])
		title := pt[1 : 1+tl]
		rest := pt[1+tl:]
		al := int(rest[0])
		if al > MaxMusicArtist || len(rest) != 1+al+2 {
			return MusicMeta{}, ErrMalformed
		}
		artist := rest[1 : 1+al]
		m.ArtLen = binary.BigEndian.Uint16(rest[1+al:])
		if int(m.ArtLen) > MaxMusicArt || (m.ArtLen == 0) != (m.ArtChunks == 0) || int(m.ArtLen) > int(m.ArtChunks)*MusicArtChunk {
			return MusicMeta{}, ErrMalformed
		}
		m.Title = SanitizeText(string(title), MaxMusicTitle)
		m.Artist = SanitizeText(string(artist), MaxMusicArtist)
	case MetaArt:
		if len(pt) < 1 || len(pt) > MusicArtChunk {
			return MusicMeta{}, ErrMalformed
		}
		m.Data = pt
	default:
		return MusicMeta{}, ErrMalformed
	}
	return m, nil
}
