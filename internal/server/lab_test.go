package server

import (
	"hash/fnv"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/memnet"
	"squadvoice/internal/proto"
	"squadvoice/internal/udpsock"
)

// slowBubble is when a bubble test reports its real time. It never fails a
// test: how long one takes depends on the load of the machine. An idle one needs
// far less, so a line about it hints at a wait on real I/O.
const slowBubble = 2 * time.Second

// lab is the in-memory network of one bubble test. The server is on the default
// host 10.0.0.1; every device the test adds (a client, a raw socket) gets a host
// of its own, 10.0.1.1, 10.0.1.2, ...
type lab struct {
	nw       *memnet.Network
	next     atomic.Uint32
	stampsMu sync.Mutex
	stamps   map[[32]byte]*proto.Stamper
}

// stamperOf is the Init stamper of a device key: one per key, like the one a
// real device has, so that a second session of the same key stamps after the
// first (proto.DefaultStamper would be one counter for the whole process).
func stamperOf(t testing.TB, key [32]byte) *proto.Stamper {
	l := labOf(t)
	if l == nil {
		return proto.NewStamper(nil, nil)
	}
	l.stampsMu.Lock()
	defer l.stampsMu.Unlock()
	if l.stamps == nil {
		l.stamps = map[[32]byte]*proto.Stamper{}
	}
	if l.stamps[key] == nil {
		l.stamps[key] = proto.NewStamper(nil, nil)
	}
	return l.stamps[key]
}

var labs sync.Map // testing.TB -> *lab

// bubbled counts the bubble tests running. Tests never run in parallel, so it
// tells the helpers below whether they may use the bubble (virtual time) or must
// wait on the real clock (a real-socket test).
var bubbled atomic.Int32

func seedOf(name string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(name))
	return h.Sum64()
}

// bubble runs f as a deterministic integration test: inside a testing/synctest
// bubble, on a seeded memnet network (the seed is the test's name), with
// virtual time. No test inside may call t.Parallel.
func bubble(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	start := time.Now()
	bubbled.Add(1)
	defer bubbled.Add(-1)
	synctest.Test(t, func(t *testing.T) {
		l := &lab{nw: memnet.New(seedOf(t.Name()))}
		labs.Store(t, l)
		defer labs.Delete(t)
		f(t)
	})
	if d := time.Since(start); d > slowBubble {
		t.Logf("took %v of real time: a busy machine, or a wait on real I/O", d)
	}
}

// labOf is the lab of the bubble test t runs in; nil in a real-socket smoke test.
func labOf(t testing.TB) *lab {
	v, _ := labs.Load(t)
	l, _ := v.(*lab)
	return l
}

// device is a new host on the network of t (nil: the real network).
func device(t testing.TB) udpsock.Network {
	l := labOf(t)
	if l == nil {
		return nil
	}
	n := l.next.Add(1)
	return l.nw.Host(netip.AddrFrom4([4]byte{10, 0, 1, byte(n)}))
}

// netOf is the network the server of t listens on (nil: real).
func netOf(t testing.TB) udpsock.Network {
	if l := labOf(t); l != nil {
		return l.nw
	}
	return nil
}

// listenAddr is the address a test server listens on (port chosen by the network).
func listenAddr(t testing.TB) string {
	if labOf(t) != nil {
		return "10.0.0.1:0"
	}
	return "127.0.0.1:0"
}

// settle lets every goroutine of the bubble run until all are blocked. With no
// latency on the links this is "all consequences of what the test did have
// happened"; no virtual time passes.
func settle() {
	if bubbled.Load() == 0 {
		time.Sleep(realSettle)
		return
	}
	synctest.Wait()
}

// realSettle is how long a real-socket test lets traffic arrive.
const realSettle = 100 * time.Millisecond

// advance moves virtual time forward by d, then lets the bubble settle.
func advance(d time.Duration) {
	time.Sleep(d)
	settle()
}

// until fails unless f holds once the bubble has settled. It never advances
// time: what the test waits for must be a consequence of what it did.
func until(t testing.TB, what string, f func() bool) {
	t.Helper()
	if bubbled.Load() == 0 {
		eventuallyReal(t, what, f)
		return
	}
	synctest.Wait()
	if !f() {
		t.Fatalf("not true after the bubble settled: %s", what)
	}
}

// advanceUntil advances virtual time in steps of step until f holds and returns
// how long that took. It fails when max passes first. Use it only where the
// moment is the point of the test or the code under test has a timer.
func advanceUntil(t testing.TB, max, step time.Duration, what string, f func() bool) time.Duration {
	t.Helper()
	if bubbled.Load() == 0 {
		start := time.Now()
		eventuallyReal(t, what, f)
		return time.Since(start)
	}
	synctest.Wait()
	var el time.Duration
	for !f() {
		if el >= max {
			t.Fatalf("not true within %v of virtual time: %s", max, what)
		}
		time.Sleep(step)
		synctest.Wait()
		el += step
	}
	return el
}

// rawConn is a datagram socket for tests that speak the wire protocol by hand.
type rawConn struct {
	udpsock.PacketConn
	addr netip.AddrPort // where others reach it
}

// rawSocket opens a socket on a host of its own (a bubble test) or on loopback
// (a real-socket smoke test).
func rawSocket(t testing.TB) *rawConn {
	t.Helper()
	nw := device(t)
	bind := "0.0.0.0:0"
	if nw == nil {
		nw, bind = udpsock.RealNetwork{}, "127.0.0.1:0"
	}
	c, err := nw.Listen("udp4", netip.MustParseAddrPort(bind))
	if err != nil {
		t.Fatal(err)
	}
	rc := &rawConn{PacketConn: c, addr: c.LocalAddrPort()}
	if a, ok := c.(interface{ Addr() netip.AddrPort }); ok {
		rc.addr = a.Addr()
	}
	t.Cleanup(func() { c.Close() })
	return rc
}

// recorder keeps every datagram of the network, for exact assertions about what
// was and was not sent.
type recorder struct {
	mu  sync.Mutex
	all []memnet.Datagram
}

// record starts recording the network of t (one recorder per test).
func record(t testing.TB) *recorder {
	r := &recorder{}
	labOf(t).nw.Observe(func(d memnet.Datagram) {
		r.mu.Lock()
		r.all = append(r.all, d)
		r.mu.Unlock()
	})
	return r
}

// sentBy returns the datagrams sent from the socket at addr.
func (r *recorder) sentBy(addr netip.AddrPort) (out []memnet.Datagram) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.all {
		if d.From == addr {
			out = append(out, d)
		}
	}
	return
}

// sentTo returns the datagrams sent to the socket at addr.
func (r *recorder) sentTo(addr netip.AddrPort) (out []memnet.Datagram) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.all {
		if d.To == addr {
			out = append(out, d)
		}
	}
	return
}

// startServer starts a server on the network of t: in a bubble test over memnet
// (a listen address on 127.0.0.1 moves to the server's host), else on real sockets.
func startServer(t testing.TB, cfg Config) (*Server, error) {
	if cfg.Network == nil {
		cfg.Network = netOf(t)
	}
	if cfg.Network != nil && cfg.Listen4 == "127.0.0.1:0" {
		cfg.Listen4 = listenAddr(t)
	}
	if cfg.Network != nil && cfg.Candidates == nil && len(cfg.NAT.STUNServers) == 0 {
		cfg.NAT.DisableSTUN = true // no lookup of a real STUN server from a bubble
	}
	return Start(cfg)
}

// newClient is client.New on the network of t: in a bubble test on a device of
// its own, else on loopback.
func newClient(t testing.TB, cfg client.Config) *client.Session {
	if cfg.Stamper == nil {
		cfg.Stamper = stamperOf(t, cfg.Key.Public)
	}
	if cfg.Network == nil {
		cfg.Network = device(t)
	}
	if cfg.Network != nil {
		cfg.Bind4 = "0.0.0.0:0"
	} else if cfg.Bind4 == "" {
		cfg.Bind4 = "127.0.0.1:0"
	}
	return client.New(cfg)
}

// soon is advanceUntil for waits on a timer of the product that the test does
// not examine (a reconnect attempt, a join request that rides on the next
// ping): virtual time passes in 10 ms steps up to d, and the test fails if
// the condition still does not hold.
func soon(t testing.TB, d time.Duration, what string, f func() bool) {
	t.Helper()
	advanceUntil(t, d, 10*time.Millisecond, what, f)
}

// silentGone advances virtual time until the room of h holds n users, which
// must happen within the silence timeout plus one maintenance tick of the last
// datagram of the one who went silent.
func silentGone(t testing.TB, h *host, n int) {
	t.Helper()
	soon(t, h.srv.tm.SilenceTimeout+2*h.srv.tm.Tick, "the silent user to expire", func() bool { return len(h.srv.Users()) == n })
}

// settled is advanceUntil for what the server does on its own timers right
// after the test's action: the pacer's 2 ms video tick, the 100 ms maintenance
// tick (caps, music info, track data). The bound is 250 ms of virtual time, two
// and a half maintenance ticks.
func settled(t testing.TB, what string, f func() bool) {
	t.Helper()
	advanceUntil(t, 250*time.Millisecond, 2*time.Millisecond, what, f)
}
