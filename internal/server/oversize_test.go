//go:build smoke

package server

import (
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/proto"
)

// Real-socket smoke test (go test -tags smoke): it needs the operating system's
// UDP stack, which is the point of it.

// oversizeFlood sends datagrams of size bytes to target at about rate per
// second until stop is closed, and returns how many it sent. On Windows a
// datagram larger than the reader's buffer makes the receive call fail with
// WSAEMSGSIZE, which used to put the only receive goroutine to sleep.
func oversizeFlood(t testing.TB, target netip.AddrPort, size, rate int, stop <-chan struct{}) *atomic.Int64 {
	var sent atomic.Int64
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		defer c.Close()
		b := make([]byte, size)
		b[0] = proto.TypeData // looks like something the server would look at
		start := time.Now()
		for {
			select {
			case <-stop:
				return
			default:
			}
			want := int64(time.Since(start).Seconds() * float64(rate))
			for sent.Load() < want {
				if _, err := c.WriteToUDPAddrPort(b, target); err != nil {
					return
				}
				sent.Add(1)
			}
			time.Sleep(time.Millisecond)
		}
	}()
	return &sent
}

// memberTraffic runs one authenticated member for dur against a fresh host:
// pings (each is answered with a Pong) and voice (relayed to the host's own
// client). With size > 0 a stranger floods the server's port meanwhile. It
// returns what was delivered.
func memberTraffic(t *testing.T, size int, dur time.Duration) (pongs, voice int, flooded int64) {
	h := newHost(t, hostOpts{})
	a := h.rawMember(t, kp(t), uint64(time.Now().UnixMilli()))
	if !a.handshake(2 * time.Second) {
		t.Fatal("handshake")
	}
	a.send(proto.AppendPing(nil, proto.Ping{TimestampMs: 1}))
	eventuallyReal(t, "admitted", func() bool { return len(h.srv.Users()) == 2 })
	a.conn.SetReadDeadline(time.Time{})
	var got atomic.Int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		buf := make([]byte, 2000)
		for {
			n, _, err := a.conn.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			if pl, _, err := a.ps.Open(nil, buf[:n]); err == nil && len(pl) > 0 && pl[0] == proto.MsgPong {
				got.Add(1)
			}
		}
	}()
	stop := make(chan struct{})
	var sent *atomic.Int64
	if size > 0 {
		sent = oversizeFlood(t, h.addr(), size, 2000, stop)
		time.Sleep(100 * time.Millisecond) // let the flood start
	}
	base := h.voiceFrom(a.uid)
	got.Store(0)
	opus := make([]byte, 100)
	end := time.Now().Add(dur)
	for i := 0; time.Now().Before(end); i++ {
		a.send(appendVoiceC2S(uint16(i), 0, opus))
		if i%5 == 0 { // 10 pings per second, the control rate
			a.send(proto.AppendPing(nil, proto.Ping{TimestampMs: uint64(i + 2)}))
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	close(stop)
	a.conn.Close()
	wg.Wait()
	if sent != nil {
		flooded = sent.Load()
	}
	return int(got.Load()), h.voiceFrom(a.uid) - base, flooded
}

// TestSmokeOversizedDatagramsDoNotSilenceTheRoom is the permanent test of the
// WSAEMSGSIZE finding: a stranger who sends datagrams bigger than the read
// buffer must not stop a member's pings and voice. It compares against a
// control run without the flood and does not depend on tight timing.
func TestSmokeOversizedDatagramsDoNotSilenceTheRoom(t *testing.T) {
	const dur = 2 * time.Second
	cPongs, cVoice, _ := memberTraffic(t, 0, dur)
	if cPongs < 10 || cVoice < 40 {
		t.Fatalf("control run delivered too little: %d pongs, %d voice", cPongs, cVoice)
	}
	for _, size := range []int{1501, 9000} {
		pongs, voice, flooded := memberTraffic(t, size, dur)
		t.Logf("size %d: flooded %d, pongs %d/%d, voice %d/%d", size, flooded, pongs, cPongs, voice, cVoice)
		if flooded < 1000 {
			t.Fatalf("size %d: the flood only sent %d datagrams", size, flooded)
		}
		// The fault left next to nothing. Half is the limit, not more: 9000 byte
		// datagrams are 144 Mbit/s, and when other processes hold every core the
		// socket buffer can overflow for a moment whatever the loop does.
		if pongs*2 < cPongs || voice*2 < cVoice {
			t.Fatalf("size %d: flood silenced the room: pongs %d/%d, voice %d/%d", size, pongs, cPongs, voice, cVoice)
		}
	}
}
