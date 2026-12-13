package client

import (
	"net/netip"

	"squadvoice/internal/e2e"
	"squadvoice/internal/proto"
	"squadvoice/internal/udpsock"
)

// The music player, client side: what the server allows, the messages, and the
// byte counters that make the Data usage figures. See docs/09-music-player.md.

// MusicCaps is what the server allows for the music player, from the Caps
// message. The zero value (no music bits, as from a host that predates the
// music player) means "not supported".
type MusicCaps struct {
	// Supported: the server can relay music.
	Supported bool
	// MayPlay: this user may start music now.
	MayPlay bool
	// Reason says why MayPlay is false (proto.MusicOK when it is true).
	Reason uint8
}

// MusicCapsFrom converts a received Caps message; nil gives the zero value.
func MusicCapsFrom(c *proto.Caps) MusicCaps {
	if c == nil || c.Bits&proto.CapMusic == 0 {
		return MusicCaps{}
	}
	mc := MusicCaps{Supported: true, MayPlay: c.Bits&proto.CapMayMusic != 0, Reason: c.MusicReason()}
	if mc.MayPlay {
		mc.Reason = proto.MusicOK
	}
	return mc
}

// MusicCaps returns the music permission the server last reported.
func (s *Session) MusicCaps() MusicCaps { return MusicCapsFrom(s.caps.Load()) }

// MusicBytes returns the music datagram bytes this session sent and received
// since it was created, counting the IP and UDP headers like udpsock.Meter but
// also on loopback.
func (s *Session) MusicBytes() (sent, received uint64) {
	return s.musicUp.Load(), s.musicDown.Load()
}

// SetMusicListen says whether this client wants the music of the room (it
// understands the music messages and the Music player is not muted). It is sent with
// the next ping, and at once.
func (s *Session) SetMusicListen(on bool) {
	if s.musicListen.Swap(on) != on {
		select {
		case s.pingNow <- struct{}{}:
		default:
		}
	}
}

// SendMusicState announces or refreshes this user's music (see proto.MusicState).
func (s *Session) SendMusicState(st proto.MusicState) error {
	l, err := s.linkOrErr()
	if err != nil {
		return err
	}
	m := s.mp.Load()
	if m == nil {
		return ErrNotConnected
	}
	app := proto.SanitizeText(st.App, proto.MaxMusicApp)
	quality := min(st.Quality, proto.MusicHigh)
	epoch, sealed, err := m.sealRoom(e2e.StreamState, func(ep uint32) []byte { return aadMusicApp(ep, st.Epoch, quality) }, []byte(app))
	if err != nil {
		return err
	}
	var b [proto.MusicStateWireLen + proto.SealedOverhead + proto.MaxMusicApp]byte
	return l.sendPayload(proto.AppendMusicStateWire(b[:0], proto.MusicStateWire{
		Flags: st.Flags & proto.MusicActive, Epoch: st.Epoch, Quality: quality, KeyEpoch: epoch, Sealed: sealed,
	}))
}

// SendMusicMeta sends the track text or a chunk of the album art.
func (s *Session) SendMusicMeta(meta proto.MusicMeta) error {
	l, err := s.linkOrErr()
	if err != nil {
		return err
	}
	m := s.mp.Load()
	if m == nil {
		return ErrNotConnected
	}
	inner := proto.AppendMetaInner(nil, meta)
	w := proto.MusicMetaWire{Epoch: meta.Epoch, Version: meta.Version, Kind: meta.Kind}
	if meta.Kind == proto.MetaText {
		w.ArtChunks = meta.ArtChunks
	} else {
		w.ArtChunks, w.ArtIdx = meta.ArtChunks, meta.ArtIdx
	}
	epoch, sealed, err := m.sealRoom(e2e.StreamTrackData, func(ep uint32) []byte {
		w.KeyEpoch = ep
		return aadMeta(w)
	}, inner)
	if err != nil {
		return err
	}
	w.KeyEpoch, w.Sealed = epoch, sealed
	var b [proto.MusicMetaWireC2SHeaderLen + proto.SealedOverhead + proto.MusicArtChunk]byte
	return l.sendMusic(proto.AppendMusicMetaWireC2S(b[:0], w))
}

// SendMusicNack asks the server for music frames the link lost.
func (s *Session) SendMusicNack(n proto.MusicNack) error {
	l, err := s.linkOrErr()
	if err != nil {
		return err
	}
	var b [3 + 2*proto.MaxMusicNacks]byte
	return l.sendMusic(proto.AppendMusicNack(b[:0], n))
}

// SendMusicAudioPayload sends an already encoded MusicAudioC2S payload (as
// built with proto.AppendMusicAudioC2S). It takes the send lock for one
// datagram only, so voice and pings never wait behind it.
func (s *Session) SendMusicAudioPayload(pl []byte) error {
	l, err := s.linkOrErr()
	if err != nil {
		return err
	}
	if len(pl) < proto.MusicAudioC2SHeaderLen+1 || len(pl) > proto.MusicAudioC2SHeaderLen+proto.MaxMusicAudio {
		return ErrTooLarge
	}
	h, opus, err := proto.ParseMusicAudioC2S(pl)
	if err != nil {
		return err
	}
	m := s.mp.Load()
	if m == nil {
		return ErrNotConnected
	}
	epoch, sealed, err := m.sealRoom(e2e.StreamMusic, func(ep uint32) []byte { return aadMusicAudio(ep, h.Epoch, h.Seq) },
		proto.AppendMusicAudioInner(make([]byte, 0, proto.MusicAudioInnerLen+len(opus)), h, opus))
	if err != nil {
		return err
	}
	var b [proto.MusicAudioWireC2SHeaderLen + proto.SealedOverhead + proto.MusicAudioInnerLen + proto.MaxMusicAudio]byte
	return l.sendMusic(proto.AppendMusicAudioWireC2S(b[:0], proto.MusicAudioWire{KeyEpoch: epoch, Epoch: h.Epoch, Seq: h.Seq, Sealed: sealed}))
}

// countMusicIn counts a received music datagram of n bytes from the server.
func (s *Session) countMusicIn(from netip.Addr, n int) {
	s.musicDown.Add(uint64(n + udpsock.Overhead(from)))
	s.cfg.Meter.MusicReceived(from, n)
}
