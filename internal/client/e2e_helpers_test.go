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
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/members"
	"squadvoice/internal/proto"
	"squadvoice/internal/server"
)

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
	cfg := client.Config{
		Key: k, Sign: sign, Name: name, Timings: timings(), Bind4: "127.0.0.1:0",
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
	}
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
	l, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.LocalAddr().(*net.UDPAddr).AddrPort()
	l.Close()
	srv, err := server.Start(server.Config{
		Identity: r.ident, HostSign: hostSign.Public().(ed25519.PublicKey), Room: r.roomID,
		HostClientKey: hostKey.Public, Members: mem, Tap: r.tap.add,
		Listen4: addr.String(), DisableIPv6: true, Candidates: []netip.AddrPort{addr},
		NAT: server.NATConfig{DisableUPnP: true, DisableSTUN: true},
		Timings: server.Timings{
			UnconfirmedTTL: 800 * time.Millisecond, SilenceTimeout: 1500 * time.Millisecond,
			WaitingTimeout: 5 * time.Second, RosterInterval: 100 * time.Millisecond,
			StatusInterval: 100 * time.Millisecond, Tick: 20 * time.Millisecond, LinkStatsInterval: 100 * time.Millisecond,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	r.srv = srv
	r.hostID = e2e.PublicIdentity{X25519: r.ident.Public, Ed25519: hostSign.Public().(ed25519.PublicKey)}
	epochs := &client.MemEpochs{}
	ident := r.ident
	r.host = newNode(t, "Host", hostKey, hostSign, func(c *client.Config) {
		c.E2EKey = &ident
		c.Host = &client.HostConfig{Room: r.roomID, Epochs: epochs, KeyOf: srv.UserKey, RelayMove: r.getMove}
	})
	if err := r.host.s.ConnectDirect(r.ident.Public, srv.Addr()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "host connected", func() bool { return r.host.s.State() == client.StateConnected })
	return r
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
