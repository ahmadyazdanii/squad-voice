package proto

import "encoding/binary"

// Screen share sound. One Opus frame (stereo, 20 ms) per message, relayed by
// the server to the watchers of the sharer like video but ahead of queued
// video. There is no retransmission: loss is concealed by the receiver (Opus
// in-band FEC and PLC). Like everything in msgs.go the Append functions never
// allocate when dst has room and the Parse functions are strictly bounds
// checked; slices they return alias the input.

// ShareAudio packet flags.
const (
	// ShareAudioDTX marks the last frame before a pause of the sound (digital
	// silence, nothing is sent until the sound resumes). The receiver stops
	// waiting for more and starts a new talk-spurt-like run with the next
	// packet.
	ShareAudioDTX = 1 << 0
)

// Sizes of the fixed part of a share audio payload; the Opus bytes follow.
const (
	ShareAudioC2SHeaderLen = 9  // type, stream, seq(2), ts(4), flags
	ShareAudioS2CHeaderLen = 10 // type, sharer, stream, seq(2), ts(4), flags
	// MaxShareAudio is the most Opus bytes of one frame (same as voice).
	MaxShareAudio = MaxOpus
)

// ShareAudioHeader describes one frame of share sound.
type ShareAudioHeader struct {
	// Stream is the sharer's stream epoch (the one of its ShareState and
	// video); sound of any other epoch is dropped by the server.
	Stream uint8
	// Seq counts the frames actually sent (it does not advance during DTX).
	Seq uint16
	// TS is the capture time in ms on the same clock as VideoHeader.TS.
	TS    uint32
	Flags uint8 // ShareAudioDTX
}

// DTX reports whether the frame ends a run of sound.
func (h ShareAudioHeader) DTX() bool { return h.Flags&ShareAudioDTX != 0 }

func appendShareAudioHeader(dst []byte, h ShareAudioHeader) []byte {
	dst = append(dst, h.Stream)
	dst = binary.BigEndian.AppendUint16(dst, h.Seq)
	dst = binary.BigEndian.AppendUint32(dst, h.TS)
	return append(dst, h.Flags)
}

func parseShareAudioHeader(b []byte) ShareAudioHeader {
	return ShareAudioHeader{
		Stream: b[0], Seq: binary.BigEndian.Uint16(b[1:]),
		TS: binary.BigEndian.Uint32(b[3:]), Flags: b[7],
	}
}

// AppendShareAudioC2S appends a client-to-server share audio payload.
func AppendShareAudioC2S(dst []byte, h ShareAudioHeader, opus []byte) []byte {
	dst = append(dst, MsgShareAudioC2S)
	dst = appendShareAudioHeader(dst, h)
	return append(dst, opus...)
}

// ParseShareAudioC2S parses a client-to-server share audio payload. The Opus
// data must be 1..MaxShareAudio bytes.
func ParseShareAudioC2S(p []byte) (h ShareAudioHeader, opus []byte, err error) {
	if len(p) < ShareAudioC2SHeaderLen+1 || len(p) > ShareAudioC2SHeaderLen+MaxShareAudio || p[0] != MsgShareAudioC2S {
		return ShareAudioHeader{}, nil, ErrMalformed
	}
	return parseShareAudioHeader(p[1:]), p[ShareAudioC2SHeaderLen:], nil
}

// AppendShareAudioS2C appends a server-to-client share audio payload of sharer.
func AppendShareAudioS2C(dst []byte, sharer uint8, h ShareAudioHeader, opus []byte) []byte {
	dst = append(dst, MsgShareAudioS2C, sharer)
	dst = appendShareAudioHeader(dst, h)
	return append(dst, opus...)
}

// ParseShareAudioS2C parses a server-to-client share audio payload.
func ParseShareAudioS2C(p []byte) (sharer uint8, h ShareAudioHeader, opus []byte, err error) {
	if len(p) < ShareAudioS2CHeaderLen+1 || len(p) > ShareAudioS2CHeaderLen+MaxShareAudio || p[0] != MsgShareAudioS2C {
		return 0, ShareAudioHeader{}, nil, ErrMalformed
	}
	return p[1], parseShareAudioHeader(p[2:]), p[ShareAudioS2CHeaderLen:], nil
}
