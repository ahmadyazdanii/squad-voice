package relay

import (
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/udpsock"
)

// One socket, several rooms (docs/14, 14.3). The mux owns the sockets and hands
// every datagram to the one room it is for: an Init to the room whose key its
// mac1 was made with, a Data datagram to the room that has its session ID.
// Everything else is dropped without an answer. Which room that is follows from
// what the sender can make and never from anything it names.
//
// Each room is a server.Server of its own that reads from a queue, so no room
// ever waits for what another one is doing: a room that is behind loses its own
// datagrams only.

// roomQueue is how many received datagrams wait for a room at most.
const roomQueue = 1024

type mux struct {
	socks []udpsock.PacketConn // udp4, and udp6 if there is one

	// Read without a lock for every datagram; a change makes a new copy, under mu.
	rooms    atomic.Pointer[[]*muxRoom]
	sessions atomic.Pointer[map[uint32]*muxRoom]
	mu       sync.Mutex

	closed atomic.Bool
	wg     sync.WaitGroup
}

// openMux opens the sockets as a server alone would (see server.Start). Nothing
// is read until serve.
func openMux(nw udpsock.Network, l4, l6 string, no6 bool, log *slog.Logger) (*mux, error) {
	nw = udpsock.Or(nw)
	a4, err := netip.ParseAddrPort(l4)
	if err != nil || !a4.Addr().Is4() {
		return nil, errors.New("relay: bad listen address")
	}
	c4, err := nw.Listen("udp4", a4)
	if err != nil {
		return nil, err
	}
	m := &mux{socks: []udpsock.PacketConn{c4}}
	m.rooms.Store(&[]*muxRoom{})
	m.sessions.Store(&map[uint32]*muxRoom{})
	if !no6 {
		if a6, err := netip.ParseAddrPort(l6); err == nil && a6.Addr().Is6() {
			if c6, err := nw.Listen("udp6", a6); err == nil {
				m.socks = append(m.socks, c6)
			} else {
				log.Info("ipv6 listener unavailable", "err", err)
			}
		}
	}
	return m, nil
}

func (m *mux) serve() {
	for i, c := range m.socks {
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			m.receive(i, c)
		}()
	}
}

func (m *mux) receive(sock int, c udpsock.PacketConn) {
	buf := make([]byte, udpsock.ReadBufSize) // an oversized datagram is an ordinary drop, never a read error
	var re udpsock.ReadErrors
	for {
		n, from, err := c.ReadFromUDPAddrPort(buf)
		if err != nil {
			if m.closed.Load() || re.Handle(err) {
				return
			}
			continue
		}
		re.OK()
		m.dispatch(sock, buf[:n], from)
	}
}

// dispatch hands one datagram to its room. It is on the voice path: no
// allocation and no lock (the queues' own apart).
func (m *mux) dispatch(sock int, d []byte, from netip.AddrPort) {
	if len(d) == 0 || len(d) > proto.MaxDatagram {
		return
	}
	switch d[0] {
	case proto.TypeData:
		if id, ok := proto.DatagramSessionID(d); ok {
			if r := (*m.sessions.Load())[id]; r != nil {
				r.push(sock, d, from)
			}
		}
	case proto.TypeInit:
		for _, r := range *m.rooms.Load() {
			if proto.CheckInitMAC1(&r.mac1, d) || proto.CheckOtherVersionInit(&r.mac1, d) {
				r.push(sock, d, from)
				return
			}
		}
	}
}

// close closes the sockets and waits for the receive loops. The rooms are
// stopped first: their goodbyes go through these sockets.
func (m *mux) close() {
	m.closed.Store(true)
	for _, c := range m.socks {
		c.Close()
	}
	m.wg.Wait()
}

// newRoom makes the seat of a room with this public key. It gets no datagram
// until add.
func (m *mux) newRoom(key [32]byte) *muxRoom {
	r := &muxRoom{m: m, mac1: proto.MAC1Key(key), free: make(chan *packetBuf, roomQueue), removed: make(chan struct{})}
	for i := range m.socks {
		r.queues[i] = make(chan packet, roomQueue)
	}
	return r
}

func (m *mux) add(r *muxRoom) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := append(slices.Clone(*m.rooms.Load()), r)
	m.rooms.Store(&list)
}

// remove takes a room out: from now on nothing reaches it. It can still send,
// which is how its members get a goodbye.
func (m *mux) remove(r *muxRoom) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.gone {
		return
	}
	r.gone = true
	list := slices.DeleteFunc(slices.Clone(*m.rooms.Load()), func(o *muxRoom) bool { return o == r })
	m.rooms.Store(&list)
	ids := maps.Clone(*m.sessions.Load())
	maps.DeleteFunc(ids, func(_ uint32, o *muxRoom) bool { return o == r })
	m.sessions.Store(&ids)
	close(r.removed)
}

type packetBuf [proto.MaxDatagram]byte

type packet struct {
	buf  *packetBuf
	n    int
	from netip.AddrPort
}

// muxRoom is one room's side of the mux: the udpsock.Network its server opens
// its sockets on, and its server.SessionIDs.
type muxRoom struct {
	m    *mux
	mac1 [32]byte

	queues  [2]chan packet
	free    chan *packetBuf // buffers that are not in a queue
	made    atomic.Int32    // buffers there are, at most roomQueue
	removed chan struct{}
	gone    bool // guarded by mux.mu
}

// push copies a datagram into the room's queue, or drops it when the room is
// roomQueue datagrams behind.
func (r *muxRoom) push(sock int, d []byte, from netip.AddrPort) {
	var b *packetBuf
	select {
	case b = <-r.free:
	default:
		if r.made.Add(1) > roomQueue {
			r.made.Add(-1)
			return
		}
		b = new(packetBuf)
	}
	select {
	case r.queues[sock] <- packet{buf: b, n: copy(b[:], d), from: from}:
	default:
		r.free <- b
	}
}

// Claim implements server.SessionIDs.
func (r *muxRoom) Claim(id uint32) bool {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	ids := *r.m.sessions.Load()
	if o := ids[id]; o != nil {
		return o == r
	}
	if r.gone {
		return true // a room that is being removed: the ID leads nowhere
	}
	next := maps.Clone(ids)
	next[id] = r
	r.m.sessions.Store(&next)
	return true
}

// Release implements server.SessionIDs.
func (r *muxRoom) Release(id uint32) {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	ids := *r.m.sessions.Load()
	if ids[id] != r {
		return
	}
	next := maps.Clone(ids)
	delete(next, id)
	r.m.sessions.Store(&next)
}

// Listen implements udpsock.Network: the room's view of one of the mux's sockets.
func (r *muxRoom) Listen(network string, _ netip.AddrPort) (udpsock.PacketConn, error) {
	sock := 0
	if network == "udp6" {
		sock = 1
	}
	if sock >= len(r.m.socks) {
		return nil, errors.New("relay: no such socket")
	}
	return &roomConn{r: r, sock: sock, closed: make(chan struct{})}, nil
}

// roomConn reads a room's queue and writes to the shared socket.
type roomConn struct {
	r      *muxRoom
	sock   int
	closed chan struct{}
	once   sync.Once
}

func (c *roomConn) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

func (c *roomConn) ReadFromUDPAddrPort(b []byte) (int, netip.AddrPort, error) {
	q, removed := c.r.queues[c.sock], c.r.removed
	for {
		select {
		case <-c.closed:
			return 0, netip.AddrPort{}, net.ErrClosed
		case p := <-q:
			n, from := copy(b, p.buf[:p.n]), p.from
			c.r.free <- p.buf
			select {
			case <-removed:
				continue // what was still waiting for a removed room is not read
			default:
				return n, from, nil
			}
		}
	}
}

func (c *roomConn) WriteToUDPAddrPort(b []byte, to netip.AddrPort) (int, error) {
	if c.isClosed() {
		return 0, net.ErrClosed
	}
	return c.r.m.socks[c.sock].WriteToUDPAddrPort(b, to)
}

func (c *roomConn) LocalAddrPort() netip.AddrPort { return c.r.m.socks[c.sock].LocalAddrPort() }

// SetReadDeadline is not there: a server never sets one on its sockets.
func (c *roomConn) SetReadDeadline(time.Time) error { return errors.ErrUnsupported }

func (c *roomConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}
