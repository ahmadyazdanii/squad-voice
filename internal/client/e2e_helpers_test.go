package client_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/members"
	"squadvoice/internal/proto"
	"squadvoice/internal/server"
)

// The rooms of these tests run in a client.Bubble over memnet, with the
// product's timings. The same helpers build a room on real sockets for the smoke
// tests (no bubble there, so client.MemNet is nil).

func key(t testing.TB) proto.Keypair {
	t.Helper()
	k, err := proto.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// onNet puts a client on the network of t: in a bubble on a device of its own,
// else on loopback.
func onNet(t testing.TB, cfg client.Config) client.Config {
	cfg.Network = client.Device(t)
	cfg.Stamper = client.StamperOf(t, cfg.Key.Public)
	cfg.Bind4 = "0.0.0.0:0"
	if cfg.Network == nil {
		cfg.Bind4 = "127.0.0.1:0"
	}
	return cfg
}

// eventually waits for f. In a bubble it advances virtual time in steps of 10 ms,
// looking each time everything that can happen at that moment has happened; on
// real sockets it polls the clock.
func eventually(t testing.TB, what string, f func() bool) {
	t.Helper()
	if client.MemNet(t) == nil {
		for dl := time.Now().Add(30 * time.Second); time.Now().Before(dl); time.Sleep(5 * time.Millisecond) {
			if f() {
				return
			}
		}
		t.Fatalf("timeout waiting for %s", what)
	}
	until(t, 10*time.Second, what, f)
}

// until is eventually for a bubble, with a limit of its own; it returns how much
// virtual time passed.
func until(t testing.TB, max time.Duration, what string, f func() bool) time.Duration {
	t.Helper()
	start := time.Now()
	for {
		synctest.Wait()
		if f() {
			return time.Since(start)
		}
		if time.Since(start) >= max {
			t.Fatalf("not within %v of virtual time: %s", max, what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// node is one member of a test room: a session and what it received.
type node struct {
	t    *testing.T
	s    *client.Session
	name string
	key  proto.Keypair
	sign ed25519.PrivateKey

	mu    sync.Mutex
	voice map[uint8][][]byte // opus frames by sender user ID
	video map[uint8]int
}

func (n *node) uid() uint8 { return n.s.Status().UserID }

func (n *node) got(from uint8) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.voice[from])
}

func (n *node) last(from uint8) []byte {
	n.mu.Lock()
	defer n.mu.Unlock()
	if v := n.voice[from]; len(v) > 0 {
		return v[len(v)-1]
	}
	return nil
}

func newNode(t *testing.T, name string, k proto.Keypair, sign ed25519.PrivateKey, mod func(*client.Config)) *node {
	t.Helper()
	n := &node{t: t, name: name, key: k, sign: sign, voice: map[uint8][][]byte{}, video: map[uint8]int{}}
	cfg := onNet(t, client.Config{
		Key: k, Sign: sign, Name: name,
		OnVoice: func(u uint8, _ uint16, _ byte, opus []byte) {
			n.mu.Lock()
			n.voice[u] = append(n.voice[u], append([]byte(nil), opus...))
			n.mu.Unlock()
		},
		OnVideo: func(s uint8, _ proto.VideoHeader, _ []byte) {
			n.mu.Lock()
			n.video[s]++
			n.mu.Unlock()
		},
	})
	if mod != nil {
		mod(&cfg)
	}
	n.s = client.New(cfg)
	t.Cleanup(n.s.Close)
	return n
}

// seen is what the forwarder could see: every payload it read or wrote.
type tapped struct {
	toServer bool
	uid      uint8 // the sender (to the server) or the receiver (from it)
	p        []byte
}

type seen struct {
	mu  sync.Mutex
	all []tapped
}

func (s *seen) add(toServer bool, uid uint8, p []byte) {
	s.mu.Lock()
	s.all = append(s.all, tapped{toServer, uid, append([]byte(nil), p...)})
	s.mu.Unlock()
}

func (s *seen) contains(b []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.all {
		if bytes.Contains(t.p, b) {
			return true
		}
	}
	return false
}

func (s *seen) snapshot() []tapped {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]tapped(nil), s.all...)
}

// room is a host with its server and any number of guests.
type room struct {
	t      *testing.T
	srv    *server.Server
	host   *node
	mem    *members.Store
	tap    *seen
	hostID e2e.PublicIdentity
	roomID e2e.RoomID
	ident  proto.Keypair
	// hostSign is the host's signing key; move is the RelayMove its session hands
	// to its members (nil: none).
	hostSign ed25519.PrivateKey
	move     atomic.Pointer[[]byte]
}

func (r *room) setMove(b []byte) { r.move.Store(&b) }
func (r *room) getMove() []byte {
	if p := r.move.Load(); p != nil {
		return *p
	}
	return nil
}

func newRoom(t *testing.T) *room {
	t.Helper()
	r := &room{t: t, tap: &seen{}}
	r.ident = key(t)
	hostKey := key(t)
	_, hostSign, _ := ed25519.GenerateKey(rand.Reader)
	r.hostSign = hostSign
	rand.Read(r.roomID[:])
	mem, err := members.Open("")
	if err != nil {
		t.Fatal(err)
	}
	r.mem = mem
	r.srv = newServer(t, server.Config{
		Identity: r.ident, HostSign: hostSign.Public().(ed25519.PublicKey), Room: r.roomID,
		HostClientKey: hostKey.Public, Members: mem, Tap: r.tap.add,
	})
	srv := r.srv
	r.hostID = e2e.PublicIdentity{X25519: r.ident.Public, Ed25519: hostSign.Public().(ed25519.PublicKey)}
	epochs := &client.MemEpochs{}
	ident := r.ident
	r.host = newNode(t, "Host", hostKey, hostSign, func(c *client.Config) {
		c.E2EKey = &ident
		c.Host = &client.HostConfig{Room: r.roomID, Epochs: epochs, KeyOf: srv.UserKey, RelayMove: r.getMove}
		c.Network, c.Bind4 = nil, "127.0.0.1:0"
		if nw := client.MemNet(t); nw != nil {
			c.Network = nw
		}
	})
	connectHost(t, r.host.s, r.ident.Public, srv)
	return r
}

// newServer starts a server with the product's timings on the network of t: in a
// bubble at 10.0.0.1:7788 of the memnet, else on a free loopback port.
func newServer(t testing.TB, cfg server.Config) *server.Server {
	t.Helper()
	addr := netip.MustParseAddrPort("10.0.0.1:7788")
	if nw := client.MemNet(t); nw != nil {
		cfg.Network = nw
	} else {
		l, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr = l.LocalAddr().(*net.UDPAddr).AddrPort()
		l.Close()
	}
	cfg.Listen4, cfg.DisableIPv6, cfg.Candidates = addr.String(), true, []netip.AddrPort{addr}
	cfg.NAT = server.NATConfig{DisableSTUN: true}
	srv, err := server.Start(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	return srv
}

// hostAddr is where the host's own client reaches its server: on loopback, as
// the app does.
func hostAddr(srv *server.Server) netip.AddrPort {
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), srv.Addr().Port())
}

// connectHost connects the host's own client. It is on the server's host.
func connectHost(t testing.TB, s *client.Session, hostKey [32]byte, srv *server.Server) {
	t.Helper()
	if err := s.ConnectDirect(hostKey, hostAddr(srv)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "host connected", func() bool { return s.State() == client.StateConnected })
}

// join adds a guest by invite and allows it (once, or remembered).
func (r *room) join(name string, remember bool) *node {
	r.t.Helper()
	_, sign, _ := ed25519.GenerateKey(rand.Reader)
	g := newNode(r.t, name, key(r.t), sign, nil)
	code, _, err := r.srv.CreateInvite(invite.Options{})
	if err != nil {
		r.t.Fatal(err)
	}
	if err := g.s.ConnectInvite(code); err != nil {
		r.t.Fatal(err)
	}
	r.allow(g, remember)
	return g
}

// allow waits for g to knock and admits it.
func (r *room) allow(g *node, remember bool) {
	r.t.Helper()
	var id uint32
	eventually(r.t, "knock", func() bool {
		for _, p := range r.srv.Pending() {
			if p.Key == g.key.Public {
				id = p.ID
				return len(r.host.s.Joins()) > 0
			}
		}
		return false
	})
	if err := r.srv.Allow(id, remember); err != nil {
		r.t.Fatal(err)
	}
	eventually(r.t, g.name+" connected", func() bool { return g.s.State() == client.StateConnected })
}

// hears reports whether to receives opus frames sent by from, sending until it
// does (keys may still be on their way).
func hears(t *testing.T, from, to *node, within time.Duration) bool {
	t.Helper()
	dl := time.Now().Add(within)
	opus := bytes.Repeat([]byte{byte(from.uid())}, 40)
	for seq := uint16(1); time.Now().Before(dl); seq++ {
		_ = from.s.SendVoice(seq, 0, opus)
		time.Sleep(20 * time.Millisecond)
		if to.got(from.uid()) > 0 {
			return true
		}
	}
	return false
}
