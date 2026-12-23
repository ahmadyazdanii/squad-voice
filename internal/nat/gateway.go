package nat

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"time"

	"squadvoice/internal/udpsock"
)

// PCPPort is the UDP port PCP (RFC 6887) and NAT-PMP (RFC 6886) gateways
// listen on.
const PCPPort = 5351

// Gateway is the default gateway of this PC and the local address that
// reaches it.
type Gateway struct {
	Addr  netip.Addr
	Port  uint16 // 0: PCPPort
	Local netip.Addr
	// Network opens the socket that talks to the gateway (nil: a plain socket
	// of the operating system). Tests pass an in-memory network.
	Network udpsock.Network
}

// listen opens the socket of one exchange on an ephemeral port.
func (g Gateway) listen() (udpsock.PacketConn, error) {
	if g.Network != nil {
		return g.Network.Listen("udp4", netip.AddrPortFrom(g.Local, 0))
	}
	// Not udpsock.Listen: that changes the socket (buffer sizes, CONNRESET).
	laddr := &net.UDPAddr{}
	if g.Local.IsValid() {
		laddr.IP = g.Local.AsSlice()
	}
	conn, err := net.ListenUDP("udp4", laddr)
	if err != nil {
		return nil, err
	}
	return udpsock.Real{UDPConn: conn}, nil
}

func (g Gateway) endpoint() netip.AddrPort {
	p := g.Port
	if p == 0 {
		p = PCPPort
	}
	return netip.AddrPortFrom(g.Addr.Unmap(), p)
}

// ErrNoDefaultGateway is returned when the default gateway cannot be found.
var ErrNoDefaultGateway = errors.New("nat: no default gateway")

// ErrNoAnswer means the gateway did not answer in time.
var ErrNoAnswer = errors.New("nat: gateway did not answer")

// exchange sends req to the gateway and waits for a datagram that accept
// approves. It retransmits with a doubling timeout. Datagrams from any other
// address or port are ignored, as are those accept refuses; accept returns
// true to stop. The datagram is returned.
func exchange(ctx context.Context, g Gateway, tm Timing, req []byte, accept func([]byte) bool) ([]byte, error) {
	if !g.Addr.IsValid() {
		return nil, ErrNoDefaultGateway
	}
	conn, err := g.listen()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	ep := g.endpoint()
	buf := make([]byte, udpsock.ReadBufSize) // a datagram of any size is read whole and dropped by the checks below
	wait := tm.UDPFirst
	for try := 0; try < tm.UDPTries; try++ {
		if _, err := conn.WriteToUDPAddrPort(req, ep); err != nil {
			return nil, err
		}
		deadline := time.Now().Add(wait)
		wait *= 2
		for {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// Wake up for cancellation as well as for the retransmit deadline.
			_ = conn.SetReadDeadline(minTime(deadline, time.Now().Add(200*time.Millisecond)))
			n, from, err := conn.ReadFromUDPAddrPort(buf)
			if err != nil {
				var ne net.Error
				if errors.As(err, &ne) && ne.Timeout() {
					if time.Now().Before(deadline) {
						continue
					}
					break
				}
				return nil, err
			}
			if netip.AddrPortFrom(from.Addr().Unmap(), from.Port()) != ep {
				continue
			}
			if accept(buf[:n]) {
				return append([]byte(nil), buf[:n]...), nil
			}
		}
	}
	return nil, ErrNoAnswer
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
