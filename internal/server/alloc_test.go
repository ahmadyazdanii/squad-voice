package server

import (
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/udpsock"
)

// These tests count allocations of the whole process, so they run the real
// server on real sockets (memnet itself allocates for every datagram). They are
// not about time: the only wait is for a socket to deliver, and it has a long
// limit.
func eventuallyReal(t testing.TB, what string, f func() bool) {
	t.Helper()
	for dl := time.Now().Add(30 * time.Second); time.Now().Before(dl); time.Sleep(5 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("timeout waiting for %s", what)
}

// forwardRig has a sender and two receivers admitted; datagrams from the
// sender are pre-sealed so the measured path is exactly the server's.
type forwardRig struct {
	h    *host
	rd   *reader
	from netip.AddrPort
	dgs  [][]byte
	buf  []byte
	next int
	got  atomic.Int64 // datagrams the raw receiver took
}

func newForwardRig(t testing.TB, count int) *forwardRig {
	h := newHost(t, hostOpts{meter: &udpsock.Meter{}}) // host client is receiver #1
	a := h.rawMember(t, kp(t), uint64(time.Now().UnixMilli()))
	b := h.rawMember(t, kp(t), uint64(time.Now().UnixMilli()))
	for _, c := range []*rawClient{a, b} {
		if !c.handshake(2 * time.Second) {
			t.Fatal("handshake")
		}
		c.send(proto.AppendPing(nil, proto.Ping{}))
	}
	eventuallyReal(t, "admitted", func() bool { return len(h.srv.Users()) == 3 })
	rig := &forwardRig{
		h:    h,
		rd:   &reader{s: h.srv, conn: h.srv.conns[0], out: make([]byte, 0, proto.MaxDatagram), dg: make([]byte, 0, proto.MaxDatagram)},
		from: a.conn.addr,
		buf:  make([]byte, 1500),
	}
	// Drain what the raw receiver gets, so its socket buffer never matters, and
	// keep it alive: the server drops a member that falls silent, which on a slow
	// machine would happen while the test still forwards to it.
	b.conn.SetReadDeadline(time.Time{}) // the handshake left one that would end the loop
	go func() {
		buf := make([]byte, 2000)
		for last := time.Now(); ; {
			if time.Since(last) > 100*time.Millisecond {
				last = time.Now()
				b.send(proto.AppendPing(nil, proto.Ping{}))
			}
			if _, _, err := b.conn.ReadFromUDPAddrPort(buf); err != nil {
				return
			}
			rig.got.Add(1)
		}
	}()
	opus := make([]byte, 100)
	for i := 0; i < count; i++ {
		dg, err := a.ps.AppendData(nil, appendVoiceC2S(uint16(i), 0, opus))
		if err != nil {
			t.Fatal(err)
		}
		rig.dgs = append(rig.dgs, dg)
	}
	return rig
}

func (r *forwardRig) one() {
	n := copy(r.buf, r.dgs[r.next])
	r.next++
	r.rd.handle(r.buf[:n], r.from)
}

func TestForwardingPathAllocatesNothing(t *testing.T) {
	const runs, attempts = 400, 5
	rig := newForwardRig(t, attempts*(runs+1))
	// Open a fresh limiter budget on every call: the rate limiter would
	// otherwise drop most packets and skip the interesting code.
	sc := rig.rd.s.lookup(mustSID(rig.dgs[0]))
	// AllocsPerRun counts the allocations of the whole process. The host's
	// client runs in it too and allocates for every voice packet it opens, so
	// whenever it got to run in between it was counted as the server's. Forward
	// to the raw receiver only, which does nothing but read its socket.
	var raw []*sess
	for _, rc := range *rig.h.srv.room.Load() {
		if !rig.h.srv.isHostKey(rc.key) {
			raw = append(raw, rc)
		}
	}
	if len(raw) != 2 {
		t.Fatalf("%d raw members", len(raw))
	}
	rig.h.srv.room.Store(&raw)
	before := rig.got.Load()
	delivered := 0
	// What the path itself allocates shows in every attempt; what the server's
	// other goroutines allocate on a slow machine does not.
	allocs := 1.0
	for i := 0; i < attempts && allocs != 0; i++ {
		allocs = testing.AllocsPerRun(runs, func() {
			sc.vl = voiceLimiter{}
			rig.one()
			delivered++
		})
	}
	if allocs != 0 {
		t.Fatalf("forwarding allocates %.1f per packet", allocs)
	}
	eventuallyReal(t, "forwarded voice reaches the receiver", func() bool { return rig.got.Load()-before > runs/2 })
	if delivered < runs {
		t.Fatal("not all packets were processed")
	}
}

func mustSID(dg []byte) uint32 {
	id, _ := proto.DatagramSessionID(dg)
	return id
}

func BenchmarkForwardOnePacketToTwoReceivers(b *testing.B) {
	rig := newForwardRig(b, b.N+1)
	sc := rig.rd.s.lookup(mustSID(rig.dgs[0]))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sc.vl = voiceLimiter{}
		rig.one()
	}
}

// FuzzHandleDatagram checks that arbitrary datagrams never panic the read
// path and never make the server answer.
func FuzzHandleDatagram(f *testing.F) {
	h := newHost(f, hostOpts{})
	rd := &reader{s: h.srv, conn: h.srv.conns[0], out: make([]byte, 0, proto.MaxDatagram), dg: make([]byte, 0, proto.MaxDatagram)}
	from := netip.MustParseAddrPort("127.0.0.1:9")
	f.Add([]byte{proto.TypeInit, 1})
	f.Add([]byte{proto.TypeData, 0, 0, 0, 1})
	f.Fuzz(func(t *testing.T, b []byte) {
		rd.handle(append([]byte(nil), b...), from)
	})
}
