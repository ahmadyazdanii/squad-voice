package client

import (
	"net/netip"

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
	var b [5 + proto.MaxMusicApp]byte
	return l.sendPayload(proto.AppendMusicState(b[:0], st))
}

// SendMusicMeta sends the track text or a chunk of the album art.
func (s *Session) SendMusicMeta(m proto.MusicMeta) error {
	l, err := s.linkOrErr()
	if err != nil {
		return err
	}
	var b [4 + 2 + proto.MaxMusicTitle + proto.MaxMusicArtist + 3 + proto.MusicArtChunk]byte
	return l.sendMusic(proto.AppendMusicMeta(b[:0], m))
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
	return l.sendMusic(pl)
}

// countMusicIn counts a received music datagram of n bytes from the server.
func (s *Session) countMusicIn(from netip.Addr, n int) {
	s.musicDown.Add(uint64(n + udpsock.Overhead(from)))
	s.cfg.Meter.MusicReceived(from, n)
}
