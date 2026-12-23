package relay

import (
	"fmt"
	"log/slog"
	"net/netip"
	"testing"

	"squadvoice/internal/memnet"
	"squadvoice/internal/proto"
)

// testMux has n rooms with one socket to read each, and 16 sessions per room.
func testMux(t testing.TB, n int) (m *mux, rooms []*muxRoom, conns []*roomConn) {
	t.Helper()
	m, err := openMux(memnet.New(1), "10.0.0.1:7788", "", true, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.close)
	for i := range n {
		r := m.newRoom([32]byte{byte(i + 1)})
		for s := range 16 {
			if !r.Claim(uint32(i*100 + s + 1)) {
				t.Fatal("claim")
			}
		}
		c, err := r.Listen("udp4", netip.AddrPort{})
		if err != nil {
			t.Fatal(err)
		}
		m.add(r)
		rooms, conns = append(rooms, r), append(conns, c.(*roomConn))
	}
	return m, rooms, conns
}

func dataFor(id uint32, size int) []byte {
	d := make([]byte, size)
	d[0] = proto.TypeData
	d[1], d[2], d[3], d[4] = byte(id>>24), byte(id>>16), byte(id>>8), byte(id)
	return d
}

func waiting(c *roomConn) int { return len(c.r.queues[c.sock]) }

// A room that does not read loses its own datagrams only.
func TestMuxAFullQueueDropsOnlyItsRoom(t *testing.T) {
	m, _, conns := testMux(t, 2)
	from := netip.MustParseAddrPort("10.0.0.2:9")
	for range 3 * roomQueue {
		m.dispatch(0, dataFor(1, 100), from)
	}
	m.dispatch(0, dataFor(101, 90), from)
	if waiting(conns[0]) != roomQueue || waiting(conns[1]) != 1 {
		t.Fatalf("%d and %d waiting", waiting(conns[0]), waiting(conns[1]))
	}
	buf := make([]byte, 2000)
	if n, a, err := conns[1].ReadFromUDPAddrPort(buf); err != nil || n != 90 || a != from {
		t.Fatal(n, a, err)
	}
	// Datagrams nobody takes: too long, too short, an unknown ID, an unknown
	// type, and an Init with no room's mac1.
	init := make([]byte, proto.InitLen)
	init[0], init[1] = proto.TypeInit, proto.Version
	for _, d := range [][]byte{dataFor(101, proto.MaxDatagram+1), dataFor(101, 8), dataFor(9999, 100), {9, 9, 9}, nil, init} {
		m.dispatch(0, d, from)
	}
	if waiting(conns[1]) != 0 {
		t.Fatal("queued")
	}
}

// A session ID is one room's.
func TestMuxSessionIDsAreOneRooms(t *testing.T) {
	m, rooms, conns := testMux(t, 2)
	a, b := rooms[0], rooms[1]
	from := netip.MustParseAddrPort("10.0.0.2:9")
	if b.Claim(1) {
		t.Fatal("two rooms claimed one ID")
	}
	b.Release(1) // not its own: nothing happens
	m.dispatch(0, dataFor(1, 100), from)
	if waiting(conns[0]) != 1 || waiting(conns[1]) != 0 {
		t.Fatal("wrong room")
	}
	a.Release(1)
	if !b.Claim(1) {
		t.Fatal("a released ID stays taken")
	}
	m.remove(b)
	if _, ok := (*m.sessions.Load())[1]; ok || len(*m.rooms.Load()) != 1 {
		t.Fatal("a removed room is still routed to")
	}
	m.dispatch(0, dataFor(101, 100), from)
	if waiting(conns[1]) != 0 {
		t.Fatal("a removed room got a datagram")
	}
	// A handshake that was under way when the room was removed gets an ID that
	// leads nowhere.
	if !b.Claim(5000) || (*m.sessions.Load())[5000] != nil {
		t.Fatal("a removed room registered an ID")
	}
	conns[1].Close()
	if _, err := conns[1].WriteToUDPAddrPort([]byte{1}, from); err == nil {
		t.Fatal("a closed room wrote")
	}
}

// cycle dispatches one datagram to the last room and takes it, as the room's
// receive loop does.
func cycle(m *mux, c *roomConn, d, buf []byte, from netip.AddrPort) {
	m.dispatch(0, d, from)
	if _, _, err := c.ReadFromUDPAddrPort(buf); err != nil {
		panic(err)
	}
}

func TestMuxDispatchAllocatesNothing(t *testing.T) {
	for _, n := range []int{1, 8} {
		m, _, conns := testMux(t, n)
		from := netip.MustParseAddrPort("10.0.0.2:9")
		d, buf := dataFor(uint32((n-1)*100+1), 200), make([]byte, 2000)
		cycle(m, conns[n-1], d, buf, from)
		if a := testing.AllocsPerRun(1000, func() { cycle(m, conns[n-1], d, buf, from) }); a != 0 {
			t.Errorf("%d rooms: %.1f allocations per datagram", n, a)
		}
	}
}

func BenchmarkMuxDispatch(b *testing.B) {
	for _, n := range []int{1, 8} {
		b.Run(fmt.Sprintf("rooms=%d", n), func(b *testing.B) {
			m, _, conns := testMux(b, n)
			from := netip.MustParseAddrPort("10.0.0.2:9")
			d, buf := dataFor(uint32((n-1)*100+1), 200), make([]byte, 2000)
			cycle(m, conns[n-1], d, buf, from)
			b.ReportAllocs()
			for b.Loop() {
				cycle(m, conns[n-1], d, buf, from)
			}
		})
	}
}
