package proto

import (
	"math/rand"
	"testing"
	"time"
)

const sec = int64(time.Second)

func TestLossMeterPerfectAndMinimumSample(t *testing.T) {
	var m LossMeter
	if _, ok := m.Percent(0); ok {
		t.Fatal("empty meter reports")
	}
	now := 1000 * sec
	for c := uint32(1); c <= LossMinSample-1; c++ {
		m.Observe(c, now)
	}
	if _, ok := m.Percent(now); ok {
		t.Fatal("reported below the minimum sample")
	}
	m.Observe(LossMinSample, now)
	if p, ok := m.Percent(now); !ok || p != 0 {
		t.Fatalf("perfect link: %d %v", p, ok)
	}
}

func TestLossMeterCountsGaps(t *testing.T) {
	var m LossMeter
	now := 1000 * sec
	got := 0
	for c := uint32(1); c <= 200; c++ {
		if c%10 == 5 { // 10% never arrive
			continue
		}
		m.Observe(c, now+int64(c)*int64(time.Millisecond)*20)
		got++
	}
	p, ok := m.Percent(now + 200*int64(time.Millisecond)*20)
	if !ok || p < 9 || p > 11 {
		t.Fatalf("loss %d%% ok=%v, want about 10%%", p, ok)
	}
}

func TestLossMeterReorderAndLateAreNotLoss(t *testing.T) {
	var m LossMeter
	now := 1000 * sec
	// pairs swapped, plus a late straggler that arrives much later
	for c := uint32(1); c <= 100; c += 2 {
		m.Observe(c+1, now)
		m.Observe(c, now+int64(time.Millisecond))
	}
	var n LossMeter
	for c := uint32(1); c <= 60; c++ {
		if c == 30 {
			continue
		}
		n.Observe(c, now)
	}
	n.Observe(30, now+int64(2*time.Second)) // arrives two seconds late
	if p, ok := m.Percent(now + sec); !ok || p != 0 {
		t.Fatalf("swapped pairs counted as %d%%", p)
	}
	if p, ok := n.Percent(now + 3*sec); !ok || p != 0 {
		t.Fatalf("late packet counted as %d%%", p)
	}
}

func TestLossMeterWindowSlides(t *testing.T) {
	var m LossMeter
	now := 5000 * sec
	c := uint32(0)
	// 5 s with 50% loss, then a clean stream
	for i := 0; i < 5*50; i++ {
		c++
		if i%2 == 0 {
			m.Observe(c, now+int64(i)*20*int64(time.Millisecond))
		}
	}
	t5 := now + 5*sec
	if p, ok := m.Percent(t5); !ok || p < 45 || p > 55 {
		t.Fatalf("lossy phase %d%%", p)
	}
	for i := 0; i < 30*50; i++ {
		c++
		m.Observe(c, t5+int64(i)*20*int64(time.Millisecond))
	}
	// 30 s later the lossy phase has left the 15 s window
	if p, ok := m.Percent(t5 + 30*sec); !ok || p != 0 {
		t.Fatalf("old loss still reported: %d%% ok=%v", p, ok)
	}
	// and a silent link stops reporting at all
	if _, ok := m.Percent(t5 + 60*sec); ok {
		t.Fatal("idle link still reports")
	}
}

func TestLossMeterQuietPingOnlyLink(t *testing.T) {
	var m LossMeter
	now := 100 * sec
	c := uint32(0)
	for s := 0; s < 12; s++ { // one datagram per second
		c++
		m.Observe(c, now+int64(s)*sec)
	}
	if p, ok := m.Percent(now + 12*sec); !ok || p != 0 {
		t.Fatalf("quiet link: %d%% ok=%v", p, ok)
	}
	c += 2 // two lost in a row
	m.Observe(c+1, now+13*sec)
	if p, ok := m.Percent(now + 13*sec); !ok || p < 10 || p > 20 {
		t.Fatalf("quiet link with 2 losses of 15: %d%%", p)
	}
}

func TestLossMeterRandomReorderModel(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	var m LossMeter
	now := 9000 * sec
	var arr []uint32
	for c := uint32(1); c <= 1000; c++ {
		arr = append(arr, c)
	}
	// local shuffles of up to 8 positions, 5% real loss
	lost := 0
	var out []uint32
	for i := 0; i < len(arr); {
		n := min(1+rng.Intn(8), len(arr)-i)
		blk := append([]uint32(nil), arr[i:i+n]...)
		rng.Shuffle(len(blk), func(a, b int) { blk[a], blk[b] = blk[b], blk[a] })
		out = append(out, blk...)
		i += n
	}
	for i, c := range out {
		if rng.Float64() < 0.05 && c != 1000 {
			lost++
			continue
		}
		m.Observe(c, now+int64(i)*int64(time.Millisecond)) // all within 1 s
	}
	p, ok := m.Percent(now + sec)
	want := lost * 100 / 1000
	if !ok || p < want-1 || p > want+1 {
		t.Fatalf("loss %d%%, want about %d%%", p, want)
	}
}

func TestSessionRecvLossFromCounters(t *testing.T) {
	p, _ := handshake(t, [32]byte{}, [32]byte{})
	now := time.Now()
	for i := 0; i < 100; i++ {
		d, _ := p.client.AppendData(nil, []byte{MsgPing})
		if i%4 == 1 { // 25% lost
			continue
		}
		if _, _, err := p.server.Open(nil, d); err != nil {
			t.Fatal(err)
		}
	}
	pct, ok := p.server.RecvLoss(now)
	if !ok || pct < 23 || pct > 27 {
		t.Fatalf("uplink loss %d%% ok=%v", pct, ok)
	}
	// a rejected (forged or replayed) datagram does not count as received
	d, _ := p.client.AppendData(nil, []byte{MsgPing})
	d[len(d)-1] ^= 1
	p.server.Open(nil, d)
	if _, ok := p.client.RecvLoss(now); ok {
		t.Fatal("client received nothing yet")
	}
	// the other direction is measured separately
	for i := 0; i < 30; i++ {
		d, _ := p.server.AppendData(nil, []byte{MsgPong})
		p.client.Open(nil, d)
	}
	if pct, ok := p.client.RecvLoss(now); !ok || pct != 0 {
		t.Fatalf("downlink %d%% ok=%v", pct, ok)
	}
}

func TestLossMeterNoAlloc(t *testing.T) {
	var m LossMeter
	c := uint32(0)
	n := testing.AllocsPerRun(1000, func() {
		c++
		m.Observe(c, int64(c)*int64(time.Millisecond)*100)
		m.Percent(int64(c) * int64(time.Millisecond) * 100)
	})
	if n != 0 {
		t.Fatal(n)
	}
}

func TestLinkStatsAndPingBitRoundTrip(t *testing.T) {
	b := AppendLinkStats(nil, LinkStats{LossPercent: 7, JitterMs: 300})
	if len(b) != LinkStatsLen || b[0] != 0x08 {
		t.Fatal(b)
	}
	l, err := ParseLinkStats(b)
	if err != nil || l != (LinkStats{7, 300}) {
		t.Fatal(l, err)
	}
	for _, bad := range [][]byte{nil, b[:3], append(append([]byte(nil), b...), 0), {0x07, 0, 0, 0}} {
		if _, err := ParseLinkStats(bad); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	// A v1.0.0 Ping (state bits 0 and 1 only) still parses, and the new bit
	// does not change the layout.
	old := AppendPing(nil, Ping{TimestampMs: 1, State: PingMuted | PingDeafened, RTTMs: 5, LossPercent: 3})
	nu := AppendPing(nil, Ping{TimestampMs: 1, State: PingMuted | PingLinkLoss, RTTMs: 5, LossPercent: 3})
	if len(old) != PingLen || len(nu) != PingLen || old[9] != 3 || nu[9] != 5 {
		t.Fatal(old, nu)
	}
	if PingLinkLoss != 4 || MsgLinkStats != 8 {
		t.Fatal("wire constants changed")
	}
}

// Payloads exactly as v1.0.0 encodes them (docs/02-protocol.md, 2.9.2) still
// parse, and what we encode with the old fields is byte-identical.
func TestV100PayloadsGolden(t *testing.T) {
	// (v2 adds the 8 byte roaming echo at the end of the Ping, zero before the first Pong.)
	ping := []byte{0x03, 0, 0, 0, 0, 0, 0, 0x01, 0x2C, 0x03, 0x00, 0x2A, 0x07, 0, 0, 0, 0, 0, 0, 0, 0}
	p, err := ParsePing(ping)
	if err != nil || p != (Ping{TimestampMs: 300, State: PingMuted | PingDeafened, RTTMs: 42, LossPercent: 7}) {
		t.Fatal(p, err)
	}
	if got := AppendPing(nil, p); string(got) != string(ping) {
		t.Fatalf("% x", got)
	}
	// The roster of protocol v2 has no names; the v1 layout (with names) is refused.
	if _, _, err := ParseRoster([]byte{0x05, 0, 0, 0, 9, 1, 0x07, 0x08, 0x00, 0x14, 0x02, 0x02, 'H', 'i'}, nil); err == nil {
		t.Fatal("v1 roster accepted")
	}
	roster := []byte{0x05, 0, 0, 0, 9, 1, 0x07, 0x08, 0x00, 0x14, 0x02}
	rev, us, err := ParseRoster(roster, nil)
	if err != nil || rev != 9 || len(us) != 1 || us[0] != (RosterEntry{ID: 7, Flags: FlagHost, Ping: 20, Loss: 2}) {
		t.Fatal(rev, us, err)
	}
	if got := AppendRoster(nil, 9, us); string(got) != string(roster) {
		t.Fatalf("% x", got)
	}
	// A v1.0.0 receiver's switch has no case 0x08; the byte values below are
	// what it would skip.
	if b := AppendLinkStats(nil, LinkStats{LossPercent: 2, JitterMs: 0x0102}); string(b) != string([]byte{0x08, 0x02, 0x01, 0x02}) {
		t.Fatalf("% x", b)
	}
}
