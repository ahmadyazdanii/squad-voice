package proto

import "encoding/binary"

// All Append* functions append to dst and never allocate when dst has room.
// All Parse* functions are bounds-checked; slices they return alias the input.

// Voice carries one sealed Opus frame. The routing header (epoch, seq, flags) is
// in the clear and is the additional data of the seal, so the forwarder cannot
// change it without the receiver noticing; the Opus bytes are sealed.
type Voice struct {
	// Epoch is the roster epoch of the sender key that sealed the frame.
	Epoch uint32
	Seq   uint16
	// Flags: bit 0 = last frame of the talkspurt.
	Flags  uint8
	Sealed []byte
}

// Sealed voice payload bounds: SealedOverhead plus 1 to MaxOpus Opus bytes.
const (
	voiceC2SHeaderLen = 8 // type, epoch(4), seq(2), flags
	VoiceS2CHeaderLen = 9 // with the sender user ID after the type
)

func voiceSealedOK(n int) bool { return n > SealedOverhead && n <= SealedOverhead+MaxOpus }

// AppendVoiceC2S appends a client-to-server voice payload.
func AppendVoiceC2S(dst []byte, v Voice) []byte {
	dst = append(dst, MsgVoiceC2S)
	dst = binary.BigEndian.AppendUint32(dst, v.Epoch)
	dst = binary.BigEndian.AppendUint16(dst, v.Seq)
	dst = append(dst, v.Flags)
	return append(dst, v.Sealed...)
}

// ParseVoiceC2S parses a client-to-server voice payload.
func ParseVoiceC2S(p []byte) (Voice, error) {
	if len(p) < voiceC2SHeaderLen || p[0] != MsgVoiceC2S || !voiceSealedOK(len(p)-voiceC2SHeaderLen) {
		return Voice{}, ErrMalformed
	}
	return Voice{Epoch: binary.BigEndian.Uint32(p[1:]), Seq: binary.BigEndian.Uint16(p[5:]), Flags: p[7], Sealed: p[8:]}, nil
}

// AppendVoiceS2C appends a server-to-client voice payload.
func AppendVoiceS2C(dst []byte, user uint8, v Voice) []byte {
	dst = append(dst, MsgVoiceS2C, user)
	dst = binary.BigEndian.AppendUint32(dst, v.Epoch)
	dst = binary.BigEndian.AppendUint16(dst, v.Seq)
	dst = append(dst, v.Flags)
	return append(dst, v.Sealed...)
}

// ParseVoiceS2C parses a server-to-client voice payload.
func ParseVoiceS2C(p []byte) (user uint8, v Voice, err error) {
	if len(p) < VoiceS2CHeaderLen || p[0] != MsgVoiceS2C || !voiceSealedOK(len(p)-VoiceS2CHeaderLen) {
		return 0, Voice{}, ErrMalformed
	}
	return p[1], Voice{Epoch: binary.BigEndian.Uint32(p[2:]), Seq: binary.BigEndian.Uint16(p[6:]), Flags: p[8], Sealed: p[9:]}, nil
}

// Ping state flags.
const (
	PingMuted    = 1 << 0
	PingDeafened = 1 << 1
	// PingLinkLoss marks LossPercent as the sender's downlink loss measured
	// from the transport counters. Without it (v1.0.0 clients) the value is
	// the old per-sender estimate and the server ignores it.
	PingLinkLoss = 1 << 2

	// PingMusic says the client listens to the music player (it understands the music
	// messages and has not muted the Music player). The server sends no music to a client
	// without it.
	PingMusic = 1 << 3
)

// Ping is the client keepalive and state report.
type Ping struct {
	TimestampMs uint64
	State       byte
	RTTMs       uint16
	LossPercent uint8
	// Echo is the roaming token of the newest Pong this client received (zero
	// before the first): proof that it receives at the address it sends from
	// (docs/02 2.9.4).
	Echo [TokenLen]byte
}

// TokenLen is the size of the roaming token in Pong and Ping.
const TokenLen = 8

// PingLen is the encoded size of a Ping.
const PingLen = 21

// AppendPing appends a Ping payload.
func AppendPing(dst []byte, p Ping) []byte {
	dst = append(dst, MsgPing)
	dst = binary.BigEndian.AppendUint64(dst, p.TimestampMs)
	dst = append(dst, p.State)
	dst = binary.BigEndian.AppendUint16(dst, p.RTTMs)
	dst = append(dst, p.LossPercent)
	return append(dst, p.Echo[:]...)
}

// ParsePing parses a Ping payload (exact length).
func ParsePing(b []byte) (Ping, error) {
	if len(b) != PingLen || b[0] != MsgPing {
		return Ping{}, ErrMalformed
	}
	return Ping{
		TimestampMs: binary.BigEndian.Uint64(b[1:]),
		State:       b[9],
		RTTMs:       binary.BigEndian.Uint16(b[10:]),
		LossPercent: b[12],
		Echo:        [TokenLen]byte(b[13:21]),
	}, nil
}

// PongLen is the encoded size of a Pong.
const PongLen = 1 + 8 + TokenLen

// AppendPong appends a Pong payload echoing ts. token is the forwarder's
// current roaming token for the session: the client echoes it in its next Ping
// (zero in the first ones), which shows that it receives where it sends from.
func AppendPong(dst []byte, ts uint64, token [TokenLen]byte) []byte {
	dst = append(dst, MsgPong)
	dst = binary.BigEndian.AppendUint64(dst, ts)
	return append(dst, token[:]...)
}

// ParsePong returns the echoed timestamp and the roaming token.
func ParsePong(b []byte) (ts uint64, token [TokenLen]byte, err error) {
	if len(b) != PongLen || b[0] != MsgPong {
		return 0, token, ErrMalformed
	}
	return binary.BigEndian.Uint64(b[1:]), [TokenLen]byte(b[9:17]), nil
}

// LinkLossUnknown is the LinkStats loss value for "not enough packets yet".
const LinkLossUnknown = 0xFF

// LinkStats is what the server measured about a client's uplink.
type LinkStats struct {
	LossPercent uint8  // LinkLossUnknown if there was too little traffic
	JitterMs    uint16 // interarrival jitter of the client's voice
}

// LinkStatsLen is the encoded size of a LinkStats payload.
const LinkStatsLen = 4

// AppendLinkStats appends a LinkStats payload.
func AppendLinkStats(dst []byte, l LinkStats) []byte {
	dst = append(dst, MsgLinkStats, l.LossPercent)
	return binary.BigEndian.AppendUint16(dst, l.JitterMs)
}

// ParseLinkStats parses a LinkStats payload (exact length).
func ParseLinkStats(b []byte) (LinkStats, error) {
	if len(b) != LinkStatsLen || b[0] != MsgLinkStats {
		return LinkStats{}, ErrMalformed
	}
	return LinkStats{LossPercent: b[1], JitterMs: binary.BigEndian.Uint16(b[2:])}, nil
}

// StatusLen is the encoded size of a Status payload.
const StatusLen = 3

// AppendStatus appends a Status payload. host is the user ID of the host's own
// member client (0: not known yet): a waiting member needs it to open its
// pairwise channel to the host before it is in the room.
func AppendStatus(dst []byte, status, host byte) []byte {
	return append(dst, MsgStatus, status, host)
}

// ParseStatus returns the status value and the host user ID.
func ParseStatus(b []byte) (status, host byte, err error) {
	if len(b) != StatusLen || b[0] != MsgStatus {
		return 0, 0, ErrMalformed
	}
	return b[1], b[2], nil
}

// AppendBye appends a Bye payload.
func AppendBye(dst []byte, reason byte) []byte { return append(dst, MsgBye, reason) }

// ParseBye returns the reason.
func ParseBye(b []byte) (byte, error) {
	if len(b) != 2 || b[0] != MsgBye {
		return 0, ErrMalformed
	}
	return b[1], nil
}

// RosterEntry is one user in a Roster. Name is never on the wire: the forwarder
// does not know names. A receiving client fills it from the host-signed member
// list.
type RosterEntry struct {
	ID    uint8
	Flags byte
	Ping  uint16 // milliseconds
	Loss  uint8  // percent
	Name  string // not encoded
}

// RosterEntryLen is the encoded size of one roster entry.
const RosterEntryLen = 5

// MaxRosterUsers bounds the entries a roster may carry.
const MaxRosterUsers = 16

// AppendRoster appends a Roster payload (routing data only: user IDs, flags,
// ping and loss). Entries beyond MaxRosterUsers are cut so the result always
// fits a datagram.
func AppendRoster(dst []byte, revision uint32, users []RosterEntry) []byte {
	if len(users) > MaxRosterUsers {
		users = users[:MaxRosterUsers]
	}
	dst = append(dst, MsgRoster)
	dst = binary.BigEndian.AppendUint32(dst, revision)
	dst = append(dst, byte(len(users)))
	for i := range users {
		u := &users[i]
		dst = append(dst, u.ID, u.Flags)
		dst = binary.BigEndian.AppendUint16(dst, u.Ping)
		dst = append(dst, u.Loss)
	}
	return dst
}

// ParseRoster parses a Roster payload, appending entries to users[:0] storage.
// The length must match exactly and user IDs must be unique.
func ParseRoster(b []byte, users []RosterEntry) (revision uint32, out []RosterEntry, err error) {
	if len(b) < 6 || b[0] != MsgRoster {
		return 0, nil, ErrMalformed
	}
	revision = binary.BigEndian.Uint32(b[1:])
	n := int(b[5])
	if n > MaxRosterUsers || len(b) != 6+n*RosterEntryLen {
		return 0, nil, ErrMalformed
	}
	b = b[6:]
	out = users[:0]
	var seen [256]bool
	for i := 0; i < n; i++ {
		id := b[0]
		if seen[id] {
			return 0, nil, ErrMalformed
		}
		seen[id] = true
		out = append(out, RosterEntry{ID: id, Flags: b[1], Ping: binary.BigEndian.Uint16(b[2:]), Loss: b[4]})
		b = b[RosterEntryLen:]
	}
	return revision, out, nil
}

// MaxHostRestartSeconds bounds how long a client keeps waiting for a host
// that said it is restarting.
const MaxHostRestartSeconds = 180

// AppendHostRestarting appends a HostRestarting payload: the host restarts to
// update and expects to be back within seconds.
func AppendHostRestarting(dst []byte, seconds uint16) []byte {
	return binary.BigEndian.AppendUint16(append(dst, MsgHostRestarting), seconds)
}

// ParseHostRestarting returns the announced wait, clamped to
// [10, MaxHostRestartSeconds] so a hostile value cannot hold a client forever.
func ParseHostRestarting(b []byte) (seconds int, err error) {
	if len(b) != 3 || b[0] != MsgHostRestarting {
		return 0, ErrMalformed
	}
	return min(max(int(binary.BigEndian.Uint16(b[1:])), 10), MaxHostRestartSeconds), nil
}

// AppendPairC2S appends a client-to-server pairwise message: dst is the user ID
// of the member it is for, opaque is what the two members' pairwise channel
// carries. The forwarder routes it without parsing opaque.
func AppendPairC2S(dst []byte, to uint8, opaque []byte) []byte {
	dst = append(dst, MsgPairC2S, to)
	return append(dst, opaque...)
}

// ParsePairC2S parses a client-to-server pairwise message (1 to MaxPairOpaque
// opaque bytes).
func ParsePairC2S(p []byte) (to uint8, opaque []byte, err error) {
	if len(p) < 3 || len(p) > 2+MaxPairOpaque || p[0] != MsgPairC2S {
		return 0, nil, ErrMalformed
	}
	return p[1], p[2:], nil
}

// AppendPairS2C appends a server-to-client pairwise message from member from.
func AppendPairS2C(dst []byte, from uint8, opaque []byte) []byte {
	dst = append(dst, MsgPairS2C, from)
	return append(dst, opaque...)
}

// ParsePairS2C parses a server-to-client pairwise message.
func ParsePairS2C(p []byte) (from uint8, opaque []byte, err error) {
	if len(p) < 3 || len(p) > 2+MaxPairOpaque || p[0] != MsgPairS2C {
		return 0, nil, ErrMalformed
	}
	return p[1], p[2:], nil
}
