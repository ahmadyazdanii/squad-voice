package server

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"net/netip"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/members"
	"squadvoice/internal/proto"
	"squadvoice/internal/udpsock"
)

func kp(t testing.TB) proto.Keypair {
	t.Helper()
	k, err := proto.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func srvTimings() Timings {
	return Timings{
		UnconfirmedTTL: 800 * time.Millisecond, SilenceTimeout: 1500 * time.Millisecond,
		WaitingTimeout: 5 * time.Second, RosterInterval: 100 * time.Millisecond,
		StatusInterval: 100 * time.Millisecond, Tick: 20 * time.Millisecond,
		LinkStatsInterval: 100 * time.Millisecond,
	}
}

func cliTimings() client.Timings {
	return client.Timings{
		HandshakeTimeout: 450 * time.Millisecond, HandshakeRetransmit: 50 * time.Millisecond,
		PingInterval: 100 * time.Millisecond, SilenceTimeout: 600 * time.Millisecond,
		BackoffStart: 30 * time.Millisecond, BackoffMax: 150 * time.Millisecond,
		ReconnectGiveUp: 2 * time.Second,
	}
}

type host struct {
	t        testing.TB
	srv      *Server
	ident    proto.Keypair
	sign     ed25519.PrivateKey
	epochs   *client.MemEpochs
	roomID   e2e.RoomID
	hostKey  proto.Keypair
	mem      *members.Store
	memPath  string
	cli      *client.Session
	hostUID  atomic.Uint32
	tapFn    func(toServer bool, uid uint8, p []byte)
	pairMu   sync.Mutex
	pairTo   map[[2]uint8]int // PairS2C payloads the forwarder sent: [receiver, sender]
	voiceMu  sync.Mutex
	voiceGot map[uint8]int
}

type hostOpts struct {
	ident   *proto.Keypair
	memPath string
	listen  string
	meter   *udpsock.Meter
	tm      func(*Timings)        // adjusts the server's test timings
	cliTm   func(*client.Timings) // adjusts the timings of the host's own client
	tap     func(toServer bool, uid uint8, p []byte)
	nw      udpsock.Network // the network of the server (nil: real); the host's own client uses it too
}

// newHost starts a server on 127.0.0.1 and the hosting user's own client.
func newHost(t testing.TB, o hostOpts) *host {
	t.Helper()
	h := &host{t: t, hostKey: kp(t), voiceGot: map[uint8]int{}, pairTo: map[[2]uint8]int{}}
	if o.memPath == "" {
		o.memPath = filepath.Join(t.TempDir(), "members.json")
	}
	h.memPath = o.memPath
	// Candidates must contain the bound port, which is only known after
	// Start; restart the config through a tiny two-step.
	ident := kp(t)
	if o.ident != nil {
		ident = *o.ident
	}
	h.ident = ident
	_, h.sign, _ = ed25519.GenerateKey(rand.Reader)
	h.epochs = &client.MemEpochs{}
	room := e2e.RoomID{1, 2, 3, 4, 5, 6, 7, 8}
	h.roomID = room
	mem, err := members.Open(o.memPath)
	if err != nil {
		t.Fatal(err)
	}
	h.mem = mem
	listen := "127.0.0.1:0"
	if o.listen != "" {
		listen = o.listen
	}
	// Bind first, then publish the bound address as the invite candidate, so
	// no other test can grab the port in between.
	tm := srvTimings()
	if o.tm != nil {
		o.tm(&tm)
	}
	h.tapFn = func(toServer bool, uid uint8, p []byte) {
		if !toServer && len(p) > 1 && p[0] == proto.MsgVoiceS2C && uid != 0 && uid == uint8(h.hostUID.Load()) {
			h.voiceMu.Lock()
			h.voiceGot[p[1]]++
			h.voiceMu.Unlock()
		}
		if !toServer && len(p) > 1 && p[0] == proto.MsgPairS2C {
			h.pairMu.Lock()
			h.pairTo[[2]uint8{uid, p[1]}]++
			h.pairMu.Unlock()
		}
		if o.tap != nil {
			o.tap(toServer, uid, p)
		}
	}
	h.srv, err = Start(Config{
		Tap:      h.tapFn,
		Identity: ident, HostSign: h.sign.Public().(ed25519.PublicKey), Room: room, HostClientKey: h.hostKey.Public, Members: mem,
		Listen4: listen, DisableIPv6: true, Network: o.nw, Candidates: []netip.AddrPort{}, Timings: tm, Meter: o.meter,
	})
	if err != nil {
		t.Fatal(err)
	}
	addr := h.srv.Addr()
	h.srv.netMu.Lock()
	h.srv.netSt.Candidates = []netip.AddrPort{addr}
	h.srv.netMu.Unlock()
	t.Cleanup(h.srv.Stop)
	ctm := cliTimings()
	if o.cliTm != nil {
		o.cliTm(&ctm)
	}
	h.cli = client.New(client.Config{
		Key: h.hostKey, E2EKey: &ident, Sign: h.sign, Name: "Host", Timings: ctm,
		Host: &client.HostConfig{Room: room, Epochs: h.epochs, KeyOf: h.srv.UserKey}, Network: o.nw,
	})
	if err := h.cli.ConnectDirect(ident.Public, addr); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.cli.Close)
	waitState(t, h.cli, client.StateConnected)
	h.hostUID.Store(uint32(h.cli.Status().UserID))
	return h
}

func (h *host) addr() netip.AddrPort { return h.srv.Addr() }

func (h *host) invite(t testing.TB, o invite.Options) string {
	t.Helper()
	code, _, err := h.srv.CreateInvite(o)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func (h *host) voiceFrom(u uint8) int {
	h.voiceMu.Lock()
	defer h.voiceMu.Unlock()
	return h.voiceGot[u]
}

type peer struct {
	*client.Session
	key   proto.Keypair
	mu    sync.Mutex
	voice map[uint8]int
	last  atomic.Int64
}

func newPeer(t *testing.T, name string) *peer {
	return newPeerKey(t, name, kp(t))
}

func newPeerKey(t *testing.T, name string, key proto.Keypair) *peer {
	return newPeerTm(t, name, key, nil)
}

// newPeerTm is newPeerKey with the client timings adjusted by tm.
func newPeerTm(t *testing.T, name string, key proto.Keypair, tm func(*client.Timings)) *peer {
	return newPeerNet(t, name, key, tm, nil)
}

// newPeerNet is newPeerTm on the network nw (nil: real).
func newPeerNet(t *testing.T, name string, key proto.Keypair, tm func(*client.Timings), nw udpsock.Network) *peer {
	t.Helper()
	p := &peer{key: key, voice: map[uint8]int{}}
	bind := "127.0.0.1:0"
	if nw != nil {
		bind = "0.0.0.0:0"
	}
	ctm := cliTimings()
	if tm != nil {
		tm(&ctm)
	}
	p.Session = client.New(client.Config{
		Key: key, Name: name, Timings: ctm, Bind4: bind, Network: nw,
		OnVoice: func(u uint8, _ uint16, _ byte, _ []byte) {
			p.mu.Lock()
			p.voice[u]++
			p.mu.Unlock()
		},
	})
	t.Cleanup(p.Close)
	return p
}

func (p *peer) got(u uint8) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.voice[u]
}

func eventually(t testing.TB, d time.Duration, what string, f func() bool) {
	t.Helper()
	dl := time.Now().Add(d)
	for time.Now().Before(dl) {
		if f() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

type stater interface{ State() client.State }

func waitState(t testing.TB, c stater, want client.State) {
	t.Helper()
	eventually(t, 10*time.Second, "state "+want.String(), func() bool { return c.State() == want })
}

func waitEnded(t testing.TB, c *client.Session, want client.Reason) {
	t.Helper()
	eventually(t, 10*time.Second, "ended "+want.String(), func() bool {
		st := c.Status()
		return st.State == client.StateEnded
	})
	if got := c.Status().Reason; got != want {
		t.Fatalf("ended with %v, want %v", got, want)
	}
}

func waitPending(t testing.TB, h *host, n int) []PendingInfo {
	t.Helper()
	var p []PendingInfo
	eventually(t, 10*time.Second, "pending", func() bool { p = h.srv.Pending(); return len(p) == n })
	return p
}

// join connects p by invite and approves it (remember or once).
func (h *host) join(t *testing.T, p *peer, remember bool) {
	t.Helper()
	if err := p.ConnectInvite(h.invite(t, invite.Options{})); err != nil {
		t.Fatal(err)
	}
	pend := waitPending(t, h, 1)
	if err := h.srv.Allow(pend[0].ID, remember); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, client.StateConnected)
}

// retarget rewrites an invite's candidate list.
func retarget(t testing.TB, code string, to netip.AddrPort) string {
	t.Helper()
	inv, err := invite.Decode(code)
	if err != nil {
		t.Fatal(err)
	}
	inv.Candidates = []netip.AddrPort{to}
	out, err := inv.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func invOpts() invite.Options { return invite.Options{} }

// room is the saved room a guest rejoins this host with (it carries the pins a
// v2 invite would have given it).
func (h *host) room() client.Room {
	r := client.Room{HostKey: h.ident.Public, Candidates: []netip.AddrPort{h.addr()}, HostDevice: h.ident.Public, RoomID: h.roomID}
	copy(r.HostSign[:], h.sign.Public().(ed25519.PublicKey))
	return r
}

// bytes32 is a non-zero 32 byte key for tests that need a host signing key but
// never use it.
func bytes32(b byte) []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = b + byte(i)
	}
	return k
}

// srvLoss is the loss shown for uid in the forwarder's own view.
func srvLoss(h *host, uid uint8) int {
	for _, u := range h.srv.Users() {
		if u.ID == uid {
			return u.LossPct
		}
	}
	return -1
}

func macOf(key [32]byte, data []byte) []byte {
	m := hmac.New(sha256.New, key[:])
	m.Write(data)
	return m.Sum(nil)
}
