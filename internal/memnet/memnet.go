// Package memnet is a deterministic in-memory UDP network that implements
// udpsock.Network. It exists so that tests of the real server, client and relay
// code can run inside a testing/synctest bubble: nothing here touches the
// operating system, every wait is a channel receive or a timer, and every random
// choice (loss, latency jitter) comes from one seeded generator.
//
// Addresses are synthetic: a Host has one IP address, sockets of a Host bind to
// that address (or the unspecified address) and to a port, and a datagram sent
// to 127.0.0.1 reaches a socket of the sender's own Host, like loopback.
package memnet

import (
	"errors"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"

	"squadvoice/internal/udpsock"
)

// MaxDatagram is the largest payload accepted by WriteToUDPAddrPort.
const MaxDatagram = 65507

// RecvQueueBytes is the receive buffer of a socket: datagrams that arrive while
// it holds this many bytes are dropped, as the operating system does.
const RecvQueueBytes = 1 << 20

// Link is the rule for datagrams sent from one host to another.
type Link struct {
	// Loss is the probability, in [0,1], that a datagram is dropped.
	Loss float64
	// Latency is the delay of every datagram; Jitter adds a uniform random delay
	// in [0,Jitter) on top, so datagrams sent close together can overtake each
	// other (reordering). With no latency and no jitter delivery is immediate.
	Latency, Jitter time.Duration
	// Blackout drops every datagram.
	Blackout bool
}

// Datagram is what an observer sees.
type Datagram struct {
	At       time.Time
	From, To netip.AddrPort
	Payload  []byte // a copy the observer may keep
	Dropped  bool   // dropped by a link rule or because nobody listens at To
}

// Network is a set of hosts and the links between them. It implements
// udpsock.Network itself, as the host 10.0.0.1.
type Network struct {
	mu       sync.Mutex
	rng      *rand.Rand
	hosts    map[netip.Addr]*Host
	links    map[[2]netip.Addr]Link
	def      Link
	observer func(Datagram)
	def1     *Host
}

// New returns an empty network whose random choices come from seed.
func New(seed uint64) *Network {
	n := &Network{
		rng:   rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
		hosts: map[netip.Addr]*Host{},
		links: map[[2]netip.Addr]Link{},
	}
	n.def1 = n.Host(netip.AddrFrom4([4]byte{10, 0, 0, 1}))
	return n
}

// Listen implements udpsock.Network on the default host 10.0.0.1.
func (n *Network) Listen(network string, addr netip.AddrPort) (udpsock.PacketConn, error) {
	return n.def1.Listen(network, addr)
}

// Host returns the host with the given address, creating it on first use. The
// result implements udpsock.Network: a socket it opens is bound to that host.
func (n *Network) Host(ip netip.Addr) *Host {
	n.mu.Lock()
	defer n.mu.Unlock()
	h := n.hosts[ip]
	if h == nil {
		h = &Host{n: n, ip: ip, socks: map[uint16]*Conn{}, next: 49152}
		n.hosts[ip] = h
	}
	return h
}

// SetDefaultLink sets the rule for host pairs without a rule of their own.
func (n *Network) SetDefaultLink(l Link) {
	n.mu.Lock()
	n.def = l
	n.mu.Unlock()
}

// SetLink sets the rule for datagrams from host from to host to (one direction).
func (n *Network) SetLink(from, to netip.Addr, l Link) {
	n.mu.Lock()
	n.links[[2]netip.Addr{from, to}] = l
	n.mu.Unlock()
}

// Observe sets a function called, outside any lock, for every datagram sent.
func (n *Network) Observe(f func(Datagram)) {
	n.mu.Lock()
	n.observer = f
	n.mu.Unlock()
}

// Host is one machine on the network.
type Host struct {
	n  *Network
	ip netip.Addr

	socks map[uint16]*Conn // guarded by n.mu
	next  uint16
}

// IP is the host's address.
func (h *Host) IP() netip.Addr { return h.ip }

// Listen implements udpsock.Network. Only IPv4 (and "udp", dual-stack, bound
// as IPv4) is supported; "udp6" fails, like a machine without IPv6.
func (h *Host) Listen(network string, addr netip.AddrPort) (udpsock.PacketConn, error) {
	if network == "udp6" {
		return nil, errors.New("memnet: IPv6 is not available")
	}
	a := addr.Addr().Unmap()
	if !a.IsValid() {
		a = netip.IPv4Unspecified()
	}
	if !a.IsUnspecified() && a != h.ip && !a.IsLoopback() {
		return nil, errors.New("memnet: cannot assign requested address")
	}
	n := h.n
	n.mu.Lock()
	defer n.mu.Unlock()
	port := addr.Port()
	if port == 0 {
		for i := 0; ; i++ {
			if i > 20000 {
				return nil, errors.New("memnet: no free port")
			}
			p := h.next
			h.next++
			if h.next == 0 {
				h.next = 49152
			}
			if p >= 49152 && h.socks[p] == nil {
				port = p
				break
			}
		}
	} else if h.socks[port] != nil {
		return nil, errors.New("memnet: address already in use")
	}
	c := &Conn{h: h, bind: a, port: port, notify: make(chan struct{}, 1)}
	h.socks[port] = c
	return c, nil
}

// Conn is a socket of a Host. It implements udpsock.PacketConn.
type Conn struct {
	h    *Host
	bind netip.Addr // the address it was asked to bind (loopback, the host address or unspecified)
	port uint16

	notify chan struct{} // capacity 1: something changed (data, deadline, close)

	mu       sync.Mutex
	queue    []queued
	bytes    int
	closed   bool
	deadline time.Time
	timer    *time.Timer
}

type queued struct {
	from netip.AddrPort
	data []byte
}

var _ udpsock.PacketConn = (*Conn)(nil)

func (c *Conn) wake() {
	select {
	case c.notify <- struct{}{}:
	default:
	}
}

// LocalAddrPort implements udpsock.PacketConn: the address it was bound to and its port.
func (c *Conn) LocalAddrPort() netip.AddrPort {
	return netip.AddrPortFrom(c.bind, c.port)
}

// Addr is the address other hosts send to.
func (c *Conn) Addr() netip.AddrPort { return netip.AddrPortFrom(c.h.ip, c.port) }

func opErr(op string, err error) error { return &net.OpError{Op: op, Net: "udp", Err: err} }

// ReadFromUDPAddrPort implements udpsock.PacketConn. A datagram longer than b
// is truncated and the rest is lost (the behaviour on Linux; on Windows the
// read also fails, which the product treats as an ordinary drop).
func (c *Conn) ReadFromUDPAddrPort(b []byte) (int, netip.AddrPort, error) {
	for {
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return 0, netip.AddrPort{}, opErr("read", net.ErrClosed)
		}
		if len(c.queue) > 0 {
			q := c.queue[0]
			c.queue[0] = queued{}
			c.queue = c.queue[1:]
			c.bytes -= len(q.data)
			c.mu.Unlock()
			return copy(b, q.data), q.from, nil
		}
		if !c.deadline.IsZero() && !time.Now().Before(c.deadline) {
			c.mu.Unlock()
			return 0, netip.AddrPort{}, opErr("read", os.ErrDeadlineExceeded)
		}
		c.mu.Unlock()
		<-c.notify
	}
}

// SetReadDeadline implements udpsock.PacketConn. It wakes a blocked reader.
func (c *Conn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return opErr("set", net.ErrClosed)
	}
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.deadline = t
	if !t.IsZero() {
		if d := time.Until(t); d > 0 {
			c.timer = time.AfterFunc(d, c.wake)
		}
	}
	c.wake()
	return nil
}

// Close implements udpsock.PacketConn. Blocked readers fail with net.ErrClosed.
func (c *Conn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return opErr("close", net.ErrClosed)
	}
	c.closed = true
	c.queue, c.bytes = nil, 0
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.mu.Unlock()
	n := c.h.n
	n.mu.Lock()
	if c.h.socks[c.port] == c {
		delete(c.h.socks, c.port)
	}
	n.mu.Unlock()
	c.wake()
	return nil
}

func (c *Conn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// WriteToUDPAddrPort implements udpsock.PacketConn.
func (c *Conn) WriteToUDPAddrPort(b []byte, to netip.AddrPort) (int, error) {
	if c.isClosed() {
		return 0, opErr("write", net.ErrClosed)
	}
	if len(b) > MaxDatagram {
		return 0, opErr("write", errors.New("message too long"))
	}
	n := c.h.n
	to = netip.AddrPortFrom(to.Addr().Unmap(), to.Port())
	dstIP := to.Addr()
	srcIP := c.h.ip
	if dstIP.IsLoopback() || dstIP.IsUnspecified() {
		// Loopback: the datagram stays on this host and arrives from 127.0.0.1.
		dstIP, srcIP = c.h.ip, netip.AddrFrom4([4]byte{127, 0, 0, 1})
	}
	data := append([]byte(nil), b...)
	from := netip.AddrPortFrom(srcIP, c.port)

	n.mu.Lock()
	l, ok := n.links[[2]netip.Addr{c.h.ip, dstIP}]
	if !ok {
		l = n.def
	}
	drop := l.Blackout || (l.Loss > 0 && n.rng.Float64() < l.Loss)
	delay := l.Latency
	if l.Jitter > 0 {
		delay += time.Duration(n.rng.Int64N(int64(l.Jitter)))
	}
	obs := n.observer
	n.mu.Unlock()

	if obs != nil {
		obs(Datagram{At: time.Now(), From: from, To: to, Payload: append([]byte(nil), data...), Dropped: drop})
	}
	if drop {
		return len(b), nil
	}
	deliver := func() { n.deliver(dstIP, to.Port(), from, data) }
	if delay <= 0 {
		deliver()
	} else {
		time.AfterFunc(delay, deliver)
	}
	return len(b), nil
}

// deliver puts the datagram in the receive queue of the socket at ip:port.
func (n *Network) deliver(ip netip.Addr, port uint16, from netip.AddrPort, data []byte) {
	n.mu.Lock()
	h := n.hosts[ip]
	var dst *Conn
	if h != nil {
		dst = h.socks[port]
	}
	n.mu.Unlock()
	if dst == nil {
		return // nobody listens: UDP drops silently (the ICMP error is not simulated)
	}
	dst.mu.Lock()
	if dst.closed || dst.bytes+len(data) > RecvQueueBytes {
		dst.mu.Unlock()
		return
	}
	dst.queue = append(dst.queue, queued{from: from, data: data})
	dst.bytes += len(data)
	dst.mu.Unlock()
	dst.wake()
}
