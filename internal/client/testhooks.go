package client

import (
	"net"
	"net/netip"

	"squadvoice/internal/e2e"
	"squadvoice/internal/proto"
)

// Hooks for the tests of this package and of the packages above it (the engine).
// They only reach what a program that links the client already holds.

// TestKeyring returns the keyring the session opens content with.
func (s *Session) TestKeyring() *e2e.Keyring { return s.mp.Load().kr }

// TestDetachKeyring takes the keys the session holds away from it, as a
// member that is removed from the room but keeps what it has learned would
// keep them. The session gets an empty keyring. Call it while no content
// flows to the session.
func (s *Session) TestDetachKeyring() *e2e.Keyring {
	m := s.mp.Load()
	old := m.kr
	m.kr = e2e.NewKeyring(nil)
	return old
}

// OpenVoiceWith opens a server-to-client voice payload with kr, the way a
// receiver does.
func OpenVoiceWith(kr *e2e.Keyring, pl []byte) (uid uint8, opus []byte, err error) {
	uid, v, err := proto.ParseVoiceS2C(pl)
	if err != nil {
		return 0, nil, err
	}
	opus, err = kr.OpenPacket(uid, e2e.StreamVoice, v.Epoch, aadVoice(v.Epoch, v.Seq, v.Flags), v.Sealed)
	return uid, opus, err
}

// TestLocalAddr returns the loopback address of the session's first UDP
// socket (the port a stranger would have to find to send to it), or the zero
// value when it has no link.
func (s *Session) TestLocalAddr() netip.AddrPort {
	l := s.link.Load()
	if l == nil || len(l.socks) == 0 {
		return netip.AddrPort{}
	}
	a := l.socks[0].conn.LocalAddr().(*net.UDPAddr).AddrPort()
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), a.Port())
}
