package proto

import "encoding/binary"

// Music player messages. One member at a time plays the sound of one application
// to the room; the room shows it as a member named Music player. Like everything in
// msgs.go the Append functions never allocate when dst has room and the Parse
// functions are strictly bounds checked; slices they return alias the input.
// See docs/09-music-player.md.

// Music capabilities carried in the upper bits of Caps.Bits, so that the Caps
// message keeps its length of 6 (old peers read the lower bits only).
const (
	CapMusic    = 1 << 8 // the server supports the music player
	CapMayMusic = 1 << 9 // this user may start music now
	// The reason why CapMayMusic is not set is in the three bits from
	// CapMusicReasonShift.
	CapMusicReasonShift = 10
	capMusicReasonMask  = 0x7 << CapMusicReasonShift
)

// Music reasons (the value of Caps.MusicReason).
const (
	MusicOK            = 0
	MusicNotAllowed    = 1 // host policy forbids it
	MusicBusy          = 2 // somebody else already plays music
	MusicStoppedByHost = 3 // sticky until the user sends an inactive MusicState
	MusicServerMuted   = 4
)

// MusicReason is why CapMayMusic is not set (MusicOK when it is).
func (c Caps) MusicReason() uint8 { return uint8(c.Bits & capMusicReasonMask >> CapMusicReasonShift) }

// WithMusic returns c with the music bits set: supported, may play, and the
// reason (MusicOK when may).
func (c Caps) WithMusic(may bool, reason uint8) Caps {
	c.Bits &^= CapMusic | CapMayMusic | capMusicReasonMask
	c.Bits |= CapMusic
	if may {
		c.Bits |= CapMayMusic
	} else {
		c.Bits |= uint32(reason&0x7) << CapMusicReasonShift
	}
	return c
}

// Music limits.
const (
	// MaxMusicApp is the longest application name, in bytes.
	MaxMusicApp = 32
	// MaxMusicTitle and MaxMusicArtist bound the track text, in bytes.
	MaxMusicTitle  = 96
	MaxMusicArtist = 64
	// MaxMusicArt bounds the album art (a small JPEG), MusicArtChunk the bytes
	// of one chunk and MaxMusicArtChunks the chunks of one picture.
	MaxMusicArt       = 12 << 10
	MusicArtChunk     = 1000
	MaxMusicArtChunks = (MaxMusicArt + MusicArtChunk - 1) / MusicArtChunk
	// MaxMusicNacks bounds the sequence numbers of one MusicNack.
	MaxMusicNacks = 32
)

// Music qualities of MusicState (the stereo Opus rate).
const (
	MusicLow    = 0 // 96 kbit/s
	MusicNormal = 1 // 128 kbit/s
	MusicHigh   = 2 // 320 kbit/s
)

// MusicState and MusicInfo flags.
const (
	// MusicActive: music is playing (a stop is a state without it).
	MusicActive = 1 << 0
)

// MusicState is what the player announces every second while it plays, and
// three times when it stops. Epoch identifies the run of the stream; audio and
// meta of any other epoch are dropped by the server.
type MusicState struct {
	Flags   uint8
	Epoch   uint8
	Quality uint8
	App     string // sanitized, at most MaxMusicApp bytes
}

// Active reports whether music plays.
func (m MusicState) Active() bool { return m.Flags&MusicActive != 0 }

// AppendMusicState appends a MusicState payload.
func AppendMusicState(dst []byte, m MusicState) []byte {
	app := m.App
	if len(app) > MaxMusicApp {
		app = app[:MaxMusicApp]
	}
	dst = append(dst, MsgMusicState, m.Flags, m.Epoch, m.Quality, byte(len(app)))
	return append(dst, app...)
}

// ParseMusicState parses a MusicState payload.
func ParseMusicState(b []byte) (MusicState, error) {
	if len(b) < 5 || b[0] != MsgMusicState || int(b[4]) > MaxMusicApp || len(b) != 5+int(b[4]) {
		return MusicState{}, ErrMalformed
	}
	return MusicState{Flags: b[1], Epoch: b[2], Quality: b[3], App: SanitizeText(string(b[5:]), MaxMusicApp)}, nil
}

// MusicInfo tells every admitted user whether music plays, who plays it and
// which application. It goes out when something changes and every two seconds
// while music plays; a client treats a missing one for six seconds as the end.
type MusicInfo struct {
	Flags   uint8
	Player  uint8 // user ID of the player
	Epoch   uint8
	Quality uint8
	App     string
}

// Active reports whether music plays.
func (m MusicInfo) Active() bool { return m.Flags&MusicActive != 0 }

// AppendMusicInfo appends a MusicInfo payload.
func AppendMusicInfo(dst []byte, m MusicInfo) []byte {
	app := m.App
	if len(app) > MaxMusicApp {
		app = app[:MaxMusicApp]
	}
	dst = append(dst, MsgMusicInfo, m.Flags, m.Player, m.Epoch, m.Quality, byte(len(app)))
	return append(dst, app...)
}

// ParseMusicInfo parses a MusicInfo payload.
func ParseMusicInfo(b []byte) (MusicInfo, error) {
	if len(b) < 6 || b[0] != MsgMusicInfo || int(b[5]) > MaxMusicApp || len(b) != 6+int(b[5]) {
		return MusicInfo{}, ErrMalformed
	}
	return MusicInfo{Flags: b[1], Player: b[2], Epoch: b[3], Quality: b[4], App: SanitizeText(string(b[6:]), MaxMusicApp)}, nil
}

// Music meta kinds.
const (
	// MetaText carries the title and the artist and announces the picture.
	MetaText = 0
	// MetaArt carries one chunk of the picture.
	MetaArt = 1
)

// MusicMeta is one message about the current track. A track is a Version (the
// player counts them); its text message says how many art chunks follow.
type MusicMeta struct {
	Epoch   uint8
	Version uint8
	Kind    uint8

	// MetaText: the sanitized track text, and the picture to expect (ArtLen
	// bytes in ArtChunks chunks; 0 for none).
	Title, Artist string
	ArtChunks     uint8
	ArtLen        uint16

	// MetaArt: chunk ArtIdx of ArtChunks, with its data (aliases the input).
	ArtIdx uint8
	Data   []byte
}

func appendMusicMeta(dst []byte, typ byte, m MusicMeta) []byte {
	dst = append(dst, typ, m.Epoch, m.Version, m.Kind)
	if m.Kind == MetaText {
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
		dst = append(dst, m.ArtChunks)
		return binary.BigEndian.AppendUint16(dst, m.ArtLen)
	}
	dst = append(dst, m.ArtIdx, m.ArtChunks)
	return append(dst, m.Data...)
}

func parseMusicMeta(b []byte, typ byte) (MusicMeta, error) {
	if len(b) < 4 || b[0] != typ {
		return MusicMeta{}, ErrMalformed
	}
	m := MusicMeta{Epoch: b[1], Version: b[2], Kind: b[3]}
	body := b[4:]
	switch m.Kind {
	case MetaText:
		if len(body) < 1 || int(body[0]) > MaxMusicTitle || len(body) < 1+int(body[0])+1 {
			return MusicMeta{}, ErrMalformed
		}
		tl := int(body[0])
		title := body[1 : 1+tl]
		body = body[1+tl:]
		al := int(body[0])
		if al > MaxMusicArtist || len(body) != 1+al+3 {
			return MusicMeta{}, ErrMalformed
		}
		artist := body[1 : 1+al]
		body = body[1+al:]
		m.ArtChunks, m.ArtLen = body[0], binary.BigEndian.Uint16(body[1:])
		if int(m.ArtLen) > MaxMusicArt || int(m.ArtChunks) > MaxMusicArtChunks ||
			(m.ArtLen == 0) != (m.ArtChunks == 0) || int(m.ArtLen) > int(m.ArtChunks)*MusicArtChunk {
			return MusicMeta{}, ErrMalformed
		}
		m.Title = SanitizeText(string(title), MaxMusicTitle)
		m.Artist = SanitizeText(string(artist), MaxMusicArtist)
	case MetaArt:
		if len(body) < 3 || len(body) > 2+MusicArtChunk {
			return MusicMeta{}, ErrMalformed
		}
		m.ArtIdx, m.ArtChunks, m.Data = body[0], body[1], body[2:]
		if m.ArtChunks == 0 || int(m.ArtChunks) > MaxMusicArtChunks || m.ArtIdx >= m.ArtChunks {
			return MusicMeta{}, ErrMalformed
		}
	default:
		return MusicMeta{}, ErrMalformed
	}
	return m, nil
}

// AppendMusicMeta appends a client-to-server MusicMeta payload.
func AppendMusicMeta(dst []byte, m MusicMeta) []byte { return appendMusicMeta(dst, MsgMusicMeta, m) }

// ParseMusicMeta parses a client-to-server MusicMeta payload.
func ParseMusicMeta(b []byte) (MusicMeta, error) { return parseMusicMeta(b, MsgMusicMeta) }

// AppendMusicMetaS2C appends a server-to-client MusicMeta payload.
func AppendMusicMetaS2C(dst []byte, m MusicMeta) []byte {
	return appendMusicMeta(dst, MsgMusicMetaS2C, m)
}

// ParseMusicMetaS2C parses a server-to-client MusicMeta payload.
func ParseMusicMetaS2C(b []byte) (MusicMeta, error) { return parseMusicMeta(b, MsgMusicMetaS2C) }

// MusicAudio packet flags.
const (
	// MusicDTX marks the last frame before a pause of the sound (digital
	// silence, nothing is sent until the sound resumes).
	MusicDTX = 1 << 0
)

// Sizes of the fixed part of a music audio payload; the Opus bytes follow.
const (
	MusicAudioC2SHeaderLen = 9  // type, epoch, seq(2), ts(4), flags
	MusicAudioS2CHeaderLen = 10 // type, player, epoch, seq(2), ts(4), flags
	// MaxMusicAudio is the most Opus bytes of one music frame. It is larger than
	// MaxOpus (voice and share sound): 320 kbit/s stereo is about 800 bytes per
	// 20 ms. A payload of 10 + 1000 bytes stays well inside MaxPlaintext.
	MaxMusicAudio = 1000
	// MusicAudioS2CFlagsOffset is where the flags byte sits in a MusicAudioS2C
	// payload.
	MusicAudioS2CFlagsOffset = 9
)

// MusicAudioHeader describes one frame of music.
type MusicAudioHeader struct {
	Epoch uint8
	// Seq counts the frames actually sent (it does not advance during DTX).
	Seq uint16
	// TS is the capture time in ms since the player started the stream.
	TS    uint32
	Flags uint8 // MusicDTX
}

// DTX reports whether the frame ends a run of sound.
func (h MusicAudioHeader) DTX() bool { return h.Flags&MusicDTX != 0 }

func appendMusicAudioHeader(dst []byte, h MusicAudioHeader) []byte {
	dst = append(dst, h.Epoch)
	dst = binary.BigEndian.AppendUint16(dst, h.Seq)
	dst = binary.BigEndian.AppendUint32(dst, h.TS)
	return append(dst, h.Flags)
}

func parseMusicAudioHeader(b []byte) MusicAudioHeader {
	return MusicAudioHeader{Epoch: b[0], Seq: binary.BigEndian.Uint16(b[1:]), TS: binary.BigEndian.Uint32(b[3:]), Flags: b[7]}
}

// AppendMusicAudioC2S appends a client-to-server music audio payload.
func AppendMusicAudioC2S(dst []byte, h MusicAudioHeader, opus []byte) []byte {
	dst = append(dst, MsgMusicAudioC2S)
	dst = appendMusicAudioHeader(dst, h)
	return append(dst, opus...)
}

// ParseMusicAudioC2S parses a client-to-server music audio payload. The Opus
// data must be 1..MaxMusicAudio bytes.
func ParseMusicAudioC2S(p []byte) (h MusicAudioHeader, opus []byte, err error) {
	if len(p) < MusicAudioC2SHeaderLen+1 || len(p) > MusicAudioC2SHeaderLen+MaxMusicAudio || p[0] != MsgMusicAudioC2S {
		return MusicAudioHeader{}, nil, ErrMalformed
	}
	return parseMusicAudioHeader(p[1:]), p[MusicAudioC2SHeaderLen:], nil
}

// AppendMusicAudioS2C appends a server-to-client music audio payload of the
// player.
func AppendMusicAudioS2C(dst []byte, player uint8, h MusicAudioHeader, opus []byte) []byte {
	dst = append(dst, MsgMusicAudioS2C, player)
	dst = appendMusicAudioHeader(dst, h)
	return append(dst, opus...)
}

// ParseMusicAudioS2C parses a server-to-client music audio payload.
func ParseMusicAudioS2C(p []byte) (player uint8, h MusicAudioHeader, opus []byte, err error) {
	if len(p) < MusicAudioS2CHeaderLen+1 || len(p) > MusicAudioS2CHeaderLen+MaxMusicAudio || p[0] != MsgMusicAudioS2C {
		return 0, MusicAudioHeader{}, nil, ErrMalformed
	}
	return p[1], parseMusicAudioHeader(p[2:]), p[MusicAudioS2CHeaderLen:], nil
}

// MusicNack asks for music frames to be sent again: a listener sends it to the
// server (which answers from its ring), and the server sends it to the player
// for gaps on the uplink.
type MusicNack struct {
	Epoch uint8
	Seqs  []uint16
}

// AppendMusicNack appends a MusicNack payload (at most MaxMusicNacks numbers).
func AppendMusicNack(dst []byte, n MusicNack) []byte {
	seqs := n.Seqs
	if len(seqs) > MaxMusicNacks {
		seqs = seqs[:MaxMusicNacks]
	}
	dst = append(dst, MsgMusicNack, n.Epoch, byte(len(seqs)))
	for _, s := range seqs {
		dst = binary.BigEndian.AppendUint16(dst, s)
	}
	return dst
}

// ParseMusicNack parses a MusicNack payload, appending the numbers to
// seqs[:0] storage.
func ParseMusicNack(b []byte, seqs []uint16) (MusicNack, error) {
	if len(b) < 3 || b[0] != MsgMusicNack || int(b[2]) > MaxMusicNacks || len(b) != 3+2*int(b[2]) {
		return MusicNack{}, ErrMalformed
	}
	out := seqs[:0]
	for i := 0; i < int(b[2]); i++ {
		out = append(out, binary.BigEndian.Uint16(b[3+2*i:]))
	}
	return MusicNack{Epoch: b[1], Seqs: out}, nil
}
