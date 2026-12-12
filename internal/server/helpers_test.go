package server

import (
	"net/netip"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/client"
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
	hostKey  proto.Keypair
	mem      *members.Store
	memPath  string
	cli      *client.Session
	voiceMu  sync.Mutex
	voiceGot map[uint8]int
}

type hostOpts struct {
	ident   *proto.Keypair
	memPath string
	listen  string
	meter   *udpsock.Meter
}

// newHost starts a server on 127.0.0.1 and the hosting user's own client.
func newHost(t testing.TB, o hostOpts) *host {
	t.Helper()
	h := &host{t: t, hostKey: kp(t), voiceGot: map[uint8]int{}}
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
	h.srv, err = Start(Config{
		Identity: ident, HostClientKey: h.hostKey.Public, Members: mem,
		Listen4: listen, DisableIPv6: true, Candidates: []netip.AddrPort{}, Timings: srvTimings(), Meter: o.meter,
	})
	if err != nil {
		t.Fatal(err)
	}
	addr := h.srv.Addr()
	h.srv.netMu.Lock()
	h.srv.netSt.Candidates = []netip.AddrPort{addr}
	h.srv.netMu.Unlock()
	t.Cleanup(h.srv.Stop)
	h.cli = client.New(client.Config{
		Key: h.hostKey, Name: "Host", Timings: cliTimings(),
		OnVoice: func(u uint8, _ uint16, _ byte, _ []byte) {
			h.voiceMu.Lock()
			h.voiceGot[u]++
			h.voiceMu.Unlock()
		},
	})
	if err := h.cli.ConnectDirect(ident.Public, addr); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.cli.Close)
	waitState(t, h.cli, client.StateConnected)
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
	t.Helper()
	p := &peer{key: key, voice: map[uint8]int{}}
	p.Session = client.New(client.Config{
		Key: key, Name: name, Timings: cliTimings(), Bind4: "127.0.0.1:0",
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

// eventually polls f until it holds, for at most d (stretched under the race
// detector). Every wait helper below (waitState, waitEnded, waitPending, the
// share helpers) goes through it.
func eventually(t testing.TB, d time.Duration, what string, f func() bool) {
	t.Helper()
	dl := time.Now().Add(slow(d))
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
	eventually(t, 5*time.Second, "state "+want.String(), func() bool { return c.State() == want })
}

func waitEnded(t testing.TB, c *client.Session, want client.Reason) {
	t.Helper()
	eventually(t, 5*time.Second, "ended "+want.String(), func() bool {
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
	eventually(t, 5*time.Second, "pending", func() bool { p = h.srv.Pending(); return len(p) == n })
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
