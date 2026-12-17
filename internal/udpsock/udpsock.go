// Package udpsock opens UDP sockets with the options SquadVoice needs.
package udpsock

import (
	"net"
	"net/netip"
)

// Socket buffer sizes requested.
//
// The receive buffer is what is left of a room while the receive loop waits for
// a processor, which on a PC that runs a game can take 10 to 20 ms. With 256 KiB
// a stranger's flood of 9000 byte datagrams filled it in that time and pushed out
// a third of the voice; it is empty otherwise, so its size adds no delay.
const (
	ReadBufferSize  = 1 << 20
	WriteBufferSize = 256 << 10
)

// Listen opens a UDP socket (network is "udp4" or "udp6"). On Windows it
// disables SIO_UDP_CONNRESET so that an ICMP port-unreachable caused by one
// peer does not make later reads fail with WSAECONNRESET.
func Listen(network string, addr netip.AddrPort) (*net.UDPConn, error) {
	c, err := net.ListenUDP(network, net.UDPAddrFromAddrPort(addr))
	if err != nil {
		return nil, err
	}
	_ = c.SetReadBuffer(ReadBufferSize)
	_ = c.SetWriteBuffer(WriteBufferSize)
	if err := disableConnReset(c); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}
