package proto

import "encoding/binary"

// All Append* functions append to dst and never allocate when dst has room.
// All Parse* functions are bounds-checked; slices they return alias the input.

// AppendVoiceC2S appends a client-to-server voice payload.
func AppendVoiceC2S(dst []byte, seq uint16, flags byte, opus []byte) []byte {
	dst = append(dst, MsgVoiceC2S, byte(seq>>8), byte(seq), flags)
	return append(dst, opus...)
}

// ParseVoiceC2S parses a client-to-server voice payload.
func ParseVoiceC2S(p []byte) (seq uint16, flags byte, opus []byte, err error) {
	if len(p) < 4 || p[0] != MsgVoiceC2S {
		return 0, 0, nil, ErrMalformed
	}
	return binary.BigEndian.Uint16(p[1:]), p[3], p[4:], nil
}

// AppendVoiceS2C appends a server-to-client voice payload.
func AppendVoiceS2C(dst []byte, user uint8, seq uint16, flags byte, opus []byte) []byte {
	dst = append(dst, MsgVoiceS2C, user, byte(seq>>8), byte(seq), flags)
	return append(dst, opus...)
}

// ParseVoiceS2C parses a server-to-client voice payload.
func ParseVoiceS2C(p []byte) (user uint8, seq uint16, flags byte, opus []byte, err error) {
	if len(p) < 5 || p[0] != MsgVoiceS2C {
		return 0, 0, 0, nil, ErrMalformed
	}
	return p[1], binary.BigEndian.Uint16(p[2:]), p[4], p[5:], nil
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
}

// PingLen is the encoded size of a Ping.
const PingLen = 13

// AppendPing appends a Ping payload.
func AppendPing(dst []byte, p Ping) []byte {
	dst = append(dst, MsgPing)
	dst = binary.BigEndian.AppendUint64(dst, p.TimestampMs)
	dst = append(dst, p.State)
	dst = binary.BigEndian.AppendUint16(dst, p.RTTMs)
	return append(dst, p.LossPercent)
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
	}, nil
}

// AppendPong appends a Pong payload echoing ts.
func AppendPong(dst []byte, ts uint64) []byte {
	dst = append(dst, MsgPong)
	return binary.BigEndian.AppendUint64(dst, ts)
}

// ParsePong returns the echoed timestamp.
func ParsePong(b []byte) (uint64, error) {
	if len(b) != 9 || b[0] != MsgPong {
		return 0, ErrMalformed
	}
	return binary.BigEndian.Uint64(b[1:]), nil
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

// AppendStatus appends a Status payload.
func AppendStatus(dst []byte, status byte) []byte { return append(dst, MsgStatus, status) }

// ParseStatus returns the status value.
func ParseStatus(b []byte) (byte, error) {
	if len(b) != 2 || b[0] != MsgStatus {
		return 0, ErrMalformed
	}
	return b[1], nil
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

// RosterEntry is one user in a Roster.
type RosterEntry struct {
	ID    uint8
	Flags byte
	Ping  uint16 // milliseconds
	Loss  uint8  // percent
	Name  string
}

// MaxRosterUsers bounds the entries a roster may carry.
const MaxRosterUsers = 16

// AppendRoster appends a Roster payload. Entries beyond MaxRosterUsers and
// names beyond MaxNameBytes are truncated so the result always fits a datagram.
func AppendRoster(dst []byte, revision uint32, users []RosterEntry) []byte {
	if len(users) > MaxRosterUsers {
		users = users[:MaxRosterUsers]
	}
	dst = append(dst, MsgRoster)
	dst = binary.BigEndian.AppendUint32(dst, revision)
	dst = append(dst, byte(len(users)))
	for i := range users {
		u := &users[i]
		n := u.Name
		if len(n) > MaxNameBytes {
			n = n[:MaxNameBytes]
		}
		dst = append(dst, u.ID, u.Flags)
		dst = binary.BigEndian.AppendUint16(dst, u.Ping)
		dst = append(dst, u.Loss, byte(len(n)))
		dst = append(dst, n...)
	}
	return dst
}

// ParseRoster parses a Roster payload, appending entries to users[:0] storage.
// Trailing bytes are rejected. Names are sanitized so a hostile server cannot
// inject control characters into the UI.
func ParseRoster(b []byte, users []RosterEntry) (revision uint32, out []RosterEntry, err error) {
	if len(b) < 6 || b[0] != MsgRoster {
		return 0, nil, ErrMalformed
	}
	revision = binary.BigEndian.Uint32(b[1:])
	n := int(b[5])
	if n > MaxRosterUsers {
		return 0, nil, ErrMalformed
	}
	b = b[6:]
	out = users[:0]
	for i := 0; i < n; i++ {
		if len(b) < 6 {
			return 0, nil, ErrMalformed
		}
		nl := int(b[5])
		if nl > MaxNameBytes || len(b) < 6+nl {
			return 0, nil, ErrMalformed
		}
		out = append(out, RosterEntry{
			ID:    b[0],
			Flags: b[1],
			Ping:  binary.BigEndian.Uint16(b[2:]),
			Loss:  b[4],
			Name:  SanitizeName(string(b[6 : 6+nl])),
		})
		b = b[6+nl:]
	}
	if len(b) != 0 {
		return 0, nil, ErrMalformed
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
