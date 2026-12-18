package udpsock

import (
	"net"
	"net/netip"
	"time"
)

// PacketConn is the part of a UDP socket the product uses. The real socket
// implements it (see RealNetwork); tests use an in-memory network (package
// memnet) so that they run on virtual time without any real I/O.
//
// ReadFromUDPAddrPort returns net.ErrClosed (possibly wrapped) once Close has
// been called, and a timeout error (net.Error with Timeout() true) once the
// read deadline has passed.
type PacketConn interface {
	ReadFromUDPAddrPort(b []byte) (n int, from netip.AddrPort, err error)
	WriteToUDPAddrPort(b []byte, to netip.AddrPort) (int, error)
	// LocalAddrPort is the address the socket is bound to (for an unspecified
	// bind, the unspecified address with the real port).
	LocalAddrPort() netip.AddrPort
	SetReadDeadline(t time.Time) error
	Close() error
}

// Network opens PacketConns. A nil Network in a Config means RealNetwork.
type Network interface {
	// Listen binds a socket; network is "udp4" or "udp6".
	Listen(network string, addr netip.AddrPort) (PacketConn, error)
}

// RealNetwork is the operating system's UDP network, opened with Listen.
type RealNetwork struct{}

// Listen implements Network.
func (RealNetwork) Listen(network string, addr netip.AddrPort) (PacketConn, error) {
	c, err := Listen(network, addr)
	if err != nil {
		return nil, err
	}
	return Real{c}, nil
}

// Or returns n, or RealNetwork when n is nil.
func Or(n Network) Network {
	if n == nil {
		return RealNetwork{}
	}
	return n
}

// Real is a PacketConn on a real socket.
type Real struct{ *net.UDPConn }

// LocalAddrPort implements PacketConn.
func (r Real) LocalAddrPort() netip.AddrPort {
	return r.UDPConn.LocalAddr().(*net.UDPAddr).AddrPort()
}

// Socket returns the operating system socket behind c, for the calls that need
// one (Windows QoS), and false for any other kind of PacketConn.
func Socket(c PacketConn) (*net.UDPConn, bool) {
	if r, ok := c.(Real); ok {
		return r.UDPConn, true
	}
	return nil, false
}
