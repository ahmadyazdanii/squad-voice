// Package udpsock opens UDP sockets with the options SquadVoice needs.
package udpsock

import (
	"net"
	"net/netip"
)

// BufferSize is the socket buffer size requested for both directions.
const BufferSize = 256 << 10

// Listen opens a UDP socket (network is "udp4" or "udp6"). On Windows it
// disables SIO_UDP_CONNRESET so that an ICMP port-unreachable caused by one
// peer does not make later reads fail with WSAECONNRESET.
func Listen(network string, addr netip.AddrPort) (*net.UDPConn, error) {
	c, err := net.ListenUDP(network, net.UDPAddrFromAddrPort(addr))
	if err != nil {
		return nil, err
	}
	_ = c.SetReadBuffer(BufferSize)
	_ = c.SetWriteBuffer(BufferSize)
	if err := disableConnReset(c); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}
