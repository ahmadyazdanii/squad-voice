package udpsock

import (
	"math"
	"net/netip"
	"testing"
	"time"
)

func TestOverheadAndLoopback(t *testing.T) {
	var m Meter
	v4 := netip.MustParseAddr("203.0.113.9")
	v6 := netip.MustParseAddr("2001:db8::1")
	mapped := netip.MustParseAddr("::ffff:203.0.113.9")
	m.Sent(v4, 100)
	m.Received(v4, 50)
	if up, down := m.Totals(); up != 128 || down != 78 {
		t.Fatalf("v4 totals %d/%d", up, down)
	}
	m.Sent(v6, 100)
	m.Received(v6, 50)
	if up, down := m.Totals(); up != 128+148 || down != 78+98 {
		t.Fatalf("v6 totals %d/%d", up, down)
	}
	m.Sent(mapped, 10) // an IPv4 peer seen through a dual-stack socket
	if up, _ := m.Totals(); up != 128+148+38 {
		t.Fatalf("mapped totals %d", up)
	}
	before, bd := m.Totals()
	for _, lo := range []string{"127.0.0.1", "::1", "::ffff:127.0.0.1", "127.5.4.3"} {
		m.Sent(netip.MustParseAddr(lo), 1000)
		m.Received(netip.MustParseAddr(lo), 1000)
	}
	if up, down := m.Totals(); up != before || down != bd {
		t.Fatalf("loopback was counted: %d/%d", up-before, down-bd)
	}
	var nilm *Meter
	nilm.Sent(v4, 1)
	nilm.Received(v4, 1)
	if u, d := nilm.Totals(); u != 0 || d != 0 {
		t.Fatal("nil meter counted")
	}
	if u, d := nilm.Rates(time.Now()); u != 0 || d != 0 {
		t.Fatal("nil meter rate")
	}
}

func TestRates(t *testing.T) {
	var m Meter
	a := netip.MustParseAddr("198.51.100.4")
	t0 := time.Unix(1000, 0)
	// 50 packets per second of 100 B payload: 128 B on the wire each.
	want := 50 * 128 * 8 / 1000.0 // 51.2 kbit/s
	step := 0
	feed := func(d time.Duration) {
		n := int(d / (20 * time.Millisecond))
		if d%(20*time.Millisecond) != 0 { // 250 ms is 12.5 packets: alternate 12 and 13
			n += step & 1
			step++
		}
		for i := 0; i < n; i++ {
			m.Sent(a, 100)
		}
	}
	m.Rates(t0)
	var up, down float64
	for i := 1; i <= 12; i++ { // 3 s in 250 ms steps
		feed(250 * time.Millisecond)
		up, down = m.Rates(t0.Add(time.Duration(i) * 250 * time.Millisecond))
	}
	if math.Abs(up-want) > 0.5 || down != 0 {
		t.Fatalf("up %.2f down %.2f, want %.2f/0", up, down, want)
	}
	// The average follows a change within about 2 s.
	for i := 13; i <= 24; i++ {
		up, _ = m.Rates(t0.Add(time.Duration(i) * 250 * time.Millisecond))
	}
	if up > 0.5 {
		t.Fatalf("rate after traffic stopped: %.2f", up)
	}
	// A long pause starts over instead of reporting a stale average.
	feed(time.Second)
	if u, _ := m.Rates(t0.Add(time.Hour)); u != 0 {
		t.Fatalf("rate after a pause: %.2f", u)
	}
}

func TestMeterAllocatesNothing(t *testing.T) {
	var m Meter
	a := netip.MustParseAddr("198.51.100.4")
	if n := testing.AllocsPerRun(1000, func() { m.Sent(a, 100); m.Received(a, 100) }); n != 0 {
		t.Fatalf("%.1f allocs", n)
	}
	now := time.Now()
	if n := testing.AllocsPerRun(1000, func() { now = now.Add(300 * time.Millisecond); m.Rates(now) }); n != 0 {
		t.Fatalf("Rates: %.1f allocs", n)
	}
}

func BenchmarkMeterSent(b *testing.B) {
	var m Meter
	a := netip.MustParseAddr("198.51.100.4")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		m.Sent(a, 100)
	}
}

// Video bytes are a part of the totals: marked after Sent or Received, never
// on loopback, and their rate is smoothed like the totals.
func TestVideoPart(t *testing.T) {
	var m Meter
	a := netip.MustParseAddr("198.51.100.4")
	m.Sent(a, 100)
	m.Sent(a, 1000)
	m.VideoSent(a, 1000)
	m.Received(a, 500)
	m.VideoReceived(a, 500)
	if u, d := m.Totals(); u != 128+1028 || d != 528 {
		t.Fatalf("totals %d/%d", u, d)
	}
	if u, d := m.VideoTotals(); u != 1028 || d != 528 {
		t.Fatalf("video totals %d/%d", u, d)
	}
	lo := netip.MustParseAddr("127.0.0.1")
	m.Sent(lo, 1000)
	m.VideoSent(lo, 1000)
	m.Received(lo, 1000)
	m.VideoReceived(lo, 1000)
	if u, d := m.VideoTotals(); u != 1028 || d != 528 {
		t.Fatalf("loopback video counted: %d/%d", u, d)
	}
	var nilm *Meter
	nilm.VideoSent(a, 1)
	nilm.VideoReceived(a, 1)
	if u, d := nilm.VideoTotals(); u != 0 || d != 0 {
		t.Fatal("nil meter counted video")
	}

	// 25 video packets and 50 voice packets per second.
	var r Meter
	t0 := time.Unix(1000, 0)
	r.AllRates(t0)
	var got Rates
	for i := 1; i <= 12; i++ {
		for j := 0; j < 12+i&1; j++ {
			r.Sent(a, 100) // voice
		}
		for j := 0; j < 6+i&1; j++ {
			r.Sent(a, 1172)
			r.VideoSent(a, 1172)
		}
		got = r.AllRates(t0.Add(time.Duration(i) * 250 * time.Millisecond))
	}
	if got.VideoUp < 200 || got.VideoUp > got.Up || got.Up-got.VideoUp < 20 {
		t.Fatalf("rates %+v", got)
	}
	if got.VideoDown != 0 {
		t.Fatalf("video down %v", got.VideoDown)
	}
}

// Music player bytes are a part of the totals like video, counted on their own,
// and never on loopback.
func TestMusicPart(t *testing.T) {
	var m Meter
	a := netip.MustParseAddr("198.51.100.4")
	m.Sent(a, 100)
	m.Sent(a, 300)
	m.MusicSent(a, 300)
	m.Received(a, 200)
	m.MusicReceived(a, 200)
	m.Sent(a, 1000)
	m.VideoSent(a, 1000)
	if u, d := m.MusicTotals(); u != 328 || d != 228 {
		t.Fatalf("music totals %d/%d", u, d)
	}
	if u, _ := m.VideoTotals(); u != 1028 {
		t.Fatalf("video totals changed: %d", u)
	}
	lo := netip.MustParseAddr("::1")
	m.Sent(lo, 500)
	m.MusicSent(lo, 500)
	m.MusicReceived(lo, 500)
	if u, d := m.MusicTotals(); u != 328 || d != 228 {
		t.Fatalf("loopback music counted: %d/%d", u, d)
	}
	var nilm *Meter
	nilm.MusicSent(a, 1)
	nilm.MusicReceived(a, 1)
	if u, d := nilm.MusicTotals(); u != 0 || d != 0 {
		t.Fatal("nil meter counted music")
	}
	// 50 music packets of 120 bytes per second give about 50 kbit/s.
	var r Meter
	t0 := time.Unix(1000, 0)
	r.AllRates(t0)
	var got Rates
	for i := 1; i <= 12; i++ {
		for j := 0; j < 12; j++ {
			r.Sent(a, 120)
			r.MusicSent(a, 120)
		}
		got = r.AllRates(t0.Add(time.Duration(i) * 250 * time.Millisecond))
	}
	if got.MusicUp < 40 || got.MusicUp > got.Up || got.MusicDown != 0 {
		t.Fatalf("rates %+v", got)
	}
}
