package proto

import "encoding/binary"

// Screen sharing messages. Like everything in msgs.go, the Append functions
// never allocate when dst has room and the Parse functions are strictly bounds
// checked; slices they return alias the input.

// Share capabilities carried by Caps.
const (
	CapScreenShare = 1 << 0 // the server supports screen sharing
	CapMayShare    = 1 << 1 // this user may start sharing now
)

// Caps.Reason values: why CapMayShare is not set (ShareOK when it is).
const (
	ShareOK            = 0
	ShareNotAllowed    = 1 // host policy forbids it
	ShareBusy          = 2 // the room already has MaxSharers sharers
	ShareStoppedByHost = 3 // sticky until the user sends an inactive ShareState
	ShareServerMuted   = 4
)

// ShareState flags.
const (
	ShareActive = 1 << 0
	SharePaused = 1 << 1
	// ShareAudio says the share carries sound (ShareAudioC2S packets follow).
	// Peers from before share sound ignore the bit.
	ShareAudio = 1 << 2
)

// Video fragment flags.
const (
	VideoKeyframe   = 1 << 0 // set on every fragment of an IDR frame
	VideoRetransmit = 1 << 1 // a repair copy of an earlier packet
)

// Video and feedback limits.
const (
	MaxVideoChunk = 1100 // payload bytes of one fragment
	MaxVideoFrags = 1024 // fragments of one frame
	MaxNacks      = 64   // sequence numbers in one feedback message

	MaxShareWidth  = 1920
	MaxShareHeight = 1088
	MinShareSize   = 16
	MaxShareFPS    = 30

	// VideoC2SHeaderLen and VideoS2CHeaderLen are the sizes of the fixed
	// part of a video payload; the fragment data follows.
	VideoC2SHeaderLen = 15
	VideoS2CHeaderLen = 16
	// VideoS2CFlagsOffset is where the flags byte sits in a VideoS2C payload.
	VideoS2CFlagsOffset = 11
	// FeedbackHeaderLen is the fixed part of ViewerFeedback and SharerFeedback.
	FeedbackHeaderLen = 8
)

// CapsLen is the encoded size of a Caps payload.
const CapsLen = 6

// Caps is what the server tells a user about screen sharing.
type Caps struct {
	Bits   uint32 // CapScreenShare | CapMayShare
	Reason uint8  // ShareOK, ShareNotAllowed, ...
}

// AppendCaps appends a Caps payload.
func AppendCaps(dst []byte, c Caps) []byte {
	dst = append(dst, MsgCaps)
	dst = binary.BigEndian.AppendUint32(dst, c.Bits)
	return append(dst, c.Reason)
}

// ParseCaps parses a Caps payload (exact length).
func ParseCaps(b []byte) (Caps, error) {
	if len(b) != CapsLen || b[0] != MsgCaps {
		return Caps{}, ErrMalformed
	}
	return Caps{Bits: binary.BigEndian.Uint32(b[1:]), Reason: b[5]}, nil
}

// ShareStateLen is the encoded size of a ShareState payload.
const ShareStateLen = 9

// ShareState announces or refreshes a share. Stream is the sharer's stream
// epoch; video of any other epoch is dropped by the server.
type ShareState struct {
	Flags   uint8 // ShareActive, SharePaused
	Stream  uint8
	Width   uint16
	Height  uint16
	FPS     uint8
	Quality uint8 // 0 auto, 1 low, 2 medium, 3 high (informative)
}

// Active reports whether the share is running.
func (s ShareState) Active() bool { return s.Flags&ShareActive != 0 }

// Paused reports whether the share is paused.
func (s ShareState) Paused() bool { return s.Flags&SharePaused != 0 }

// Audio reports whether the share carries sound.
func (s ShareState) Audio() bool { return s.Flags&ShareAudio != 0 }

// Valid reports whether the size and rate of an active share are within the
// protocol bounds (even sizes of 16..1920 x 16..1088, 1..30 fps).
func (s ShareState) Valid() bool {
	return s.Width >= MinShareSize && s.Width <= MaxShareWidth && s.Width%2 == 0 &&
		s.Height >= MinShareSize && s.Height <= MaxShareHeight && s.Height%2 == 0 &&
		s.FPS >= 1 && s.FPS <= MaxShareFPS
}

// AppendShareState appends a ShareState payload.
func AppendShareState(dst []byte, s ShareState) []byte {
	dst = append(dst, MsgShareState, s.Flags, s.Stream)
	dst = binary.BigEndian.AppendUint16(dst, s.Width)
	dst = binary.BigEndian.AppendUint16(dst, s.Height)
	return append(dst, s.FPS, s.Quality)
}

// ParseShareState parses a ShareState payload (exact length).
func ParseShareState(b []byte) (ShareState, error) {
	if len(b) != ShareStateLen || b[0] != MsgShareState {
		return ShareState{}, ErrMalformed
	}
	return ShareState{
		Flags: b[1], Stream: b[2],
		Width: binary.BigEndian.Uint16(b[3:]), Height: binary.BigEndian.Uint16(b[5:]),
		FPS: b[7], Quality: b[8],
	}, nil
}

// WatchLen is the encoded size of a Watch payload.
const WatchLen = 3

// Watch subscribes to (On) or leaves (!On) the share of a user.
type Watch struct {
	Sharer uint8
	On     bool
}

// AppendWatch appends a Watch payload.
func AppendWatch(dst []byte, w Watch) []byte {
	on := byte(0)
	if w.On {
		on = 1
	}
	return append(dst, MsgWatch, w.Sharer, on)
}

// ParseWatch parses a Watch payload (exact length; On must be 0 or 1).
func ParseWatch(b []byte) (Watch, error) {
	if len(b) != WatchLen || b[0] != MsgWatch || b[2] > 1 {
		return Watch{}, ErrMalformed
	}
	return Watch{Sharer: b[1], On: b[2] == 1}, nil
}

// VideoHeader describes one video fragment.
type VideoHeader struct {
	Stream uint8
	Seq    uint16 // per-stream packet sequence
	Frame  uint16 // per-stream frame number
	Frag   uint16 // index within the frame
	Frags  uint16 // fragments in the frame, 1..MaxVideoFrags
	Flags  uint8  // VideoKeyframe, VideoRetransmit
	TS     uint32 // sharer capture time in ms
}

func (h *VideoHeader) valid() bool {
	return h.Frags >= 1 && h.Frags <= MaxVideoFrags && h.Frag < h.Frags
}

func appendVideoHeader(dst []byte, h VideoHeader) []byte {
	dst = append(dst, h.Stream)
	dst = binary.BigEndian.AppendUint16(dst, h.Seq)
	dst = binary.BigEndian.AppendUint16(dst, h.Frame)
	dst = binary.BigEndian.AppendUint16(dst, h.Frag)
	dst = binary.BigEndian.AppendUint16(dst, h.Frags)
	dst = append(dst, h.Flags)
	return binary.BigEndian.AppendUint32(dst, h.TS)
}

// parseVideoHeader reads the 13 header bytes after the type (and sharer) byte.
func parseVideoHeader(b []byte, data []byte) (VideoHeader, error) {
	h := VideoHeader{
		Stream: b[0],
		Seq:    binary.BigEndian.Uint16(b[1:]),
		Frame:  binary.BigEndian.Uint16(b[3:]),
		Frag:   binary.BigEndian.Uint16(b[5:]),
		Frags:  binary.BigEndian.Uint16(b[7:]),
		Flags:  b[9],
		TS:     binary.BigEndian.Uint32(b[10:]),
	}
	if !h.valid() || len(data) == 0 || len(data) > MaxVideoChunk {
		return VideoHeader{}, ErrMalformed
	}
	return h, nil
}

// AppendVideoC2S appends a client-to-server video fragment.
func AppendVideoC2S(dst []byte, h VideoHeader, data []byte) []byte {
	dst = append(dst, MsgVideoC2S)
	dst = appendVideoHeader(dst, h)
	return append(dst, data...)
}

// ParseVideoC2S parses a client-to-server video fragment. The data must be
// 1..MaxVideoChunk bytes and the fragment index within the fragment count.
func ParseVideoC2S(p []byte) (h VideoHeader, data []byte, err error) {
	if len(p) < VideoC2SHeaderLen+1 || p[0] != MsgVideoC2S {
		return VideoHeader{}, nil, ErrMalformed
	}
	data = p[VideoC2SHeaderLen:]
	if h, err = parseVideoHeader(p[1:], data); err != nil {
		return VideoHeader{}, nil, err
	}
	return h, data, nil
}

// AppendVideoS2C appends a server-to-client video fragment of sharer.
func AppendVideoS2C(dst []byte, sharer uint8, h VideoHeader, data []byte) []byte {
	dst = append(dst, MsgVideoS2C, sharer)
	dst = appendVideoHeader(dst, h)
	return append(dst, data...)
}

// ParseVideoS2C parses a server-to-client video fragment.
func ParseVideoS2C(p []byte) (sharer uint8, h VideoHeader, data []byte, err error) {
	if len(p) < VideoS2CHeaderLen+1 || p[0] != MsgVideoS2C {
		return 0, VideoHeader{}, nil, ErrMalformed
	}
	data = p[VideoS2CHeaderLen:]
	if h, err = parseVideoHeader(p[2:], data); err != nil {
		return 0, VideoHeader{}, nil, err
	}
	return p[1], h, data, nil
}

// FeedbackKeyframe is the flag bit of both feedback messages that asks for a
// keyframe.
const FeedbackKeyframe = 1 << 0

// LossUnknown is the feedback loss value for "not measured".
const LossUnknown = 0xFF

// ViewerFeedback is what a viewer tells the server about one stream.
type ViewerFeedback struct {
	Sharer   uint8
	Stream   uint8
	Flags    uint8  // FeedbackKeyframe
	Loss     uint8  // percent lost before repair over 2 s, LossUnknown if not known
	RecvKbps uint16 // received video rate
	Nacks    []uint16
}

// AppendViewerFeedback appends a ViewerFeedback payload. At most MaxNacks
// sequence numbers are encoded.
func AppendViewerFeedback(dst []byte, f ViewerFeedback) []byte {
	n := min(len(f.Nacks), MaxNacks)
	dst = append(dst, MsgViewerFeedback, f.Sharer, f.Stream, f.Flags, f.Loss)
	dst = binary.BigEndian.AppendUint16(dst, f.RecvKbps)
	dst = append(dst, byte(n))
	for _, q := range f.Nacks[:n] {
		dst = binary.BigEndian.AppendUint16(dst, q)
	}
	return dst
}

// ParseViewerFeedback parses a ViewerFeedback payload (exact length, at most
// MaxNacks sequence numbers). The numbers are appended to nacks[:0] so a
// caller with a large enough slice allocates nothing.
func ParseViewerFeedback(b []byte, nacks []uint16) (ViewerFeedback, error) {
	if len(b) < FeedbackHeaderLen || b[0] != MsgViewerFeedback {
		return ViewerFeedback{}, ErrMalformed
	}
	n := int(b[7])
	if n > MaxNacks || len(b) != FeedbackHeaderLen+2*n {
		return ViewerFeedback{}, ErrMalformed
	}
	f := ViewerFeedback{
		Sharer: b[1], Stream: b[2], Flags: b[3], Loss: b[4],
		RecvKbps: binary.BigEndian.Uint16(b[5:]),
		Nacks:    readSeqs(nacks[:0], b[FeedbackHeaderLen:], n),
	}
	return f, nil
}

// SharerFeedback is what the server tells a sharer about its stream.
type SharerFeedback struct {
	Stream     uint8
	Flags      uint8 // FeedbackKeyframe: send a keyframe now
	Viewers    uint8
	WorstLoss  uint8  // LossUnknown if not known
	BudgetKbps uint16 // 0: no limit
	Nacks      []uint16
}

// AppendSharerFeedback appends a SharerFeedback payload. At most MaxNacks
// sequence numbers are encoded.
func AppendSharerFeedback(dst []byte, f SharerFeedback) []byte {
	n := min(len(f.Nacks), MaxNacks)
	dst = append(dst, MsgSharerFeedback, f.Stream, f.Flags, f.Viewers, f.WorstLoss)
	dst = binary.BigEndian.AppendUint16(dst, f.BudgetKbps)
	dst = append(dst, byte(n))
	for _, q := range f.Nacks[:n] {
		dst = binary.BigEndian.AppendUint16(dst, q)
	}
	return dst
}

// ParseSharerFeedback parses a SharerFeedback payload (exact length, at most
// MaxNacks sequence numbers), appending the numbers to nacks[:0].
func ParseSharerFeedback(b []byte, nacks []uint16) (SharerFeedback, error) {
	if len(b) < FeedbackHeaderLen || b[0] != MsgSharerFeedback {
		return SharerFeedback{}, ErrMalformed
	}
	n := int(b[7])
	if n > MaxNacks || len(b) != FeedbackHeaderLen+2*n {
		return SharerFeedback{}, ErrMalformed
	}
	f := SharerFeedback{
		Stream: b[1], Flags: b[2], Viewers: b[3], WorstLoss: b[4],
		BudgetKbps: binary.BigEndian.Uint16(b[5:]),
		Nacks:      readSeqs(nacks[:0], b[FeedbackHeaderLen:], n),
	}
	return f, nil
}

func readSeqs(dst []uint16, b []byte, n int) []uint16 {
	for i := 0; i < n; i++ {
		dst = append(dst, binary.BigEndian.Uint16(b[2*i:]))
	}
	return dst
}
