package client

import (
	"squadvoice/internal/e2e"
	"squadvoice/internal/proto"
)

// ShareCaps is what the server allows for screen sharing, from the Caps
// message. The zero value (no Caps received, as with a server from before
// screen sharing existed) means "not supported".
type ShareCaps struct {
	// Supported: the server can relay screen shares.
	Supported bool
	// MayShare: this user may start a share now.
	MayShare bool
	// Reason says why MayShare is false (proto.ShareOK when it is true).
	Reason uint8
}

// ShareCapsFrom converts a received Caps message; nil (nothing received)
// gives the zero value, which is "not supported".
func ShareCapsFrom(c *proto.Caps) ShareCaps {
	if c == nil || c.Bits&proto.CapScreenShare == 0 {
		return ShareCaps{}
	}
	sc := ShareCaps{Supported: true, MayShare: c.Bits&proto.CapMayShare != 0, Reason: c.Reason}
	if sc.MayShare {
		sc.Reason = proto.ShareOK
	}
	return sc
}

// ShareCaps returns the sharing permission the server last reported. Without
// any Caps (an old server) screen sharing is unsupported.
func (s *Session) ShareCaps() ShareCaps { return ShareCapsFrom(s.caps.Load()) }

// VideoBytes returns the video datagram bytes this session sent and received
// since it was created, counting the IP and UDP headers like udpsock.Meter
// but also on loopback (a host's own client talks to its server that way).
func (s *Session) VideoBytes() (sent, received uint64) {
	return s.videoUp.Load(), s.videoDown.Load()
}

// Connected reports whether the session is admitted and has a live link.
func (s *Session) Connected() bool { return s.connected.Load() }

func (s *Session) linkOrErr() (*link, error) {
	if !s.connected.Load() {
		return nil, ErrNotConnected
	}
	l := s.link.Load()
	if l == nil {
		return nil, ErrNotConnected
	}
	return l, nil
}

// SendShareState announces or refreshes this user's share (see proto.ShareState).
func (s *Session) SendShareState(st proto.ShareState) error {
	l, err := s.linkOrErr()
	if err != nil {
		return err
	}
	if m := s.mp.Load(); m != nil {
		if st.Active() {
			m.startShare()
		} else {
			m.stopShare()
		}
	}
	var b [proto.ShareStateLen]byte
	return l.sendPayload(proto.AppendShareState(b[:0], st))
}

// SendWatch starts or stops watching the share of sharer. The server expires
// a watch that is not refreshed within 3 s. The sharer is asked for its share
// key over the pairwise channel as well (WatchRequest), and told when the
// watch ends (WatchStop), so that it hands the key to watchers only and
// replaces it when one leaves.
func (s *Session) SendWatch(sharer uint8, on bool) error {
	l, err := s.linkOrErr()
	if err != nil {
		return err
	}
	if m := s.mp.Load(); m != nil {
		m.watch(sharer, on)
	}
	var b [proto.WatchLen]byte
	return l.sendPayload(proto.AppendWatch(b[:0], proto.Watch{Sharer: sharer, On: on}))
}

// SendViewerFeedback sends loss statistics, NACKs and keyframe requests for a
// watched stream.
func (s *Session) SendViewerFeedback(f proto.ViewerFeedback) error {
	l, err := s.linkOrErr()
	if err != nil {
		return err
	}
	var b [proto.FeedbackHeaderLen + 2*proto.MaxNacks]byte
	return l.sendPayload(proto.AppendViewerFeedback(b[:0], f))
}

// SendVideo sends one video fragment of this user's share.
func (s *Session) SendVideo(h proto.VideoHeader, data []byte) error {
	var b [proto.VideoC2SHeaderLen + proto.MaxVideoChunk]byte
	if len(data) == 0 || len(data) > proto.MaxVideoChunk {
		return ErrTooLarge
	}
	return s.SendVideoPayload(proto.AppendVideoC2S(b[:0], h, data))
}

// SendVideoPayload sends an already encoded VideoC2S payload (as built with
// proto.AppendVideoC2S). It is what a video pacer calls from its own
// goroutine: it takes the send lock for one datagram only, so voice and pings
// never wait behind queued video.
func (s *Session) SendVideoPayload(pl []byte) error {
	l, err := s.linkOrErr()
	if err != nil {
		return err
	}
	if len(pl) < proto.VideoC2SHeaderLen+1 || len(pl) > proto.VideoC2SHeaderLen+proto.MaxVideoChunk {
		return ErrTooLarge
	}
	h, data, err := proto.ParseVideoC2S(pl)
	if err != nil {
		return err
	}
	m := s.mp.Load()
	if m == nil {
		return ErrNotConnected
	}
	var inner [proto.VideoInnerLen + proto.MaxVideoChunk]byte
	epoch, sealed, err := m.sealShare(e2e.StreamShareVideo, func(ep uint32) []byte { return aadVideo(ep, h.Stream, h.Seq) },
		proto.AppendVideoInner(inner[:0], h, data))
	if err != nil {
		return err
	}
	var b [proto.VideoWireC2SHeaderLen + proto.SealedOverhead + proto.VideoInnerLen + proto.MaxVideoChunk]byte
	return l.sendVideo(proto.AppendVideoWireC2S(b[:0], proto.VideoWire{
		KeyEpoch: epoch, Stream: h.Stream, Seq: h.Seq, Retransmit: h.Flags&proto.VideoRetransmit != 0, Sealed: sealed,
	}))
}

// SendShareAudio sends one frame of this user's share sound (Opus, 1 to
// proto.MaxShareAudio bytes). Like video it is counted as share traffic.
func (s *Session) SendShareAudio(h proto.ShareAudioHeader, opus []byte) error {
	if len(opus) == 0 || len(opus) > proto.MaxShareAudio {
		return ErrTooLarge
	}
	var b [proto.ShareAudioC2SHeaderLen + proto.MaxShareAudio]byte
	return s.SendShareAudioPayload(proto.AppendShareAudioC2S(b[:0], h, opus))
}

// SendShareAudioPayload sends an already encoded ShareAudioC2S payload (as
// built with proto.AppendShareAudioC2S). It takes the send lock for one
// datagram only, so voice and pings never wait behind it.
func (s *Session) SendShareAudioPayload(pl []byte) error {
	l, err := s.linkOrErr()
	if err != nil {
		return err
	}
	if len(pl) < proto.ShareAudioC2SHeaderLen+1 || len(pl) > proto.ShareAudioC2SHeaderLen+proto.MaxShareAudio {
		return ErrTooLarge
	}
	h, opus, err := proto.ParseShareAudioC2S(pl)
	if err != nil {
		return err
	}
	m := s.mp.Load()
	if m == nil {
		return ErrNotConnected
	}
	epoch, sealed, err := m.sealShare(e2e.StreamShareAudio, func(ep uint32) []byte { return aadShareAudio(ep, h.Stream) },
		proto.AppendShareAudioInner(make([]byte, 0, proto.ShareAudioInnerLen+len(opus)), h, opus))
	if err != nil {
		return err
	}
	var b [proto.ShareAudioWireC2SHeaderLen + proto.SealedOverhead + proto.ShareAudioInnerLen + proto.MaxShareAudio]byte
	return l.sendVideo(proto.AppendShareAudioWireC2S(b[:0], proto.ShareAudioWire{KeyEpoch: epoch, Stream: h.Stream, Sealed: sealed})) // same accounting as video: share traffic
}
