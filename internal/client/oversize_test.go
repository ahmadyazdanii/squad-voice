package client_test

import (
	"bytes"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"
)

// floodTo sends datagrams of size bytes to target at about rate per second
// until stop is closed. On Windows a datagram larger than the receive buffer
// used to make every read fail, and eight failures in a row put the only
// receive goroutine to sleep.
func floodTo(t *testing.T, target netip.AddrPort, size, rate int, stop <-chan struct{}) *atomic.Int64 {
	var sent atomic.Int64
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		defer c.Close()
		b := make([]byte, size)
		b[0] = 0x10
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

// delivered runs one room, optionally floods the guest's socket, and returns
// how many voice frames of the host reached the guest in dur.
func delivered(t *testing.T, size int, dur time.Duration) (got int, flooded int64) {
	r := newRoom(t)
	g := r.join("Guest", true)
	if !hears(t, r.host, g, 10*time.Second) {
		t.Fatal("the guest does not hear the host")
	}
	stop := make(chan struct{})
	defer close(stop)
	var sent *atomic.Int64
	if size > 0 {
		to := g.s.TestLocalAddr()
		if !to.IsValid() {
			t.Fatal("no local address")
		}
		sent = floodTo(t, to, size, 2000, stop)
		time.Sleep(100 * time.Millisecond)
	}
	before := g.got(r.host.uid())
	opus := bytes.Repeat([]byte{7}, 40)
	end := time.Now().Add(dur)
	for seq := uint16(1000); time.Now().Before(end); seq++ {
		_ = r.host.s.SendVoice(seq, 0, opus)
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if sent != nil {
		flooded = sent.Load()
	}
	return g.got(r.host.uid()) - before, flooded
}

// TestOversizedDatagramsDoNotSilenceTheClient: a stranger who finds the
// client's port and sends datagrams bigger than its read buffer must not stop
// the room's voice from reaching it. Judged against a control run.
func TestOversizedDatagramsDoNotSilenceTheClient(t *testing.T) {
	const dur = 2 * time.Second
	control, _ := delivered(t, 0, dur)
	if control < 60 {
		t.Fatalf("control run delivered only %d frames", control)
	}
	for _, size := range []int{1501, 9000} {
		got, flooded := delivered(t, size, dur)
		t.Logf("size %d: flooded %d, voice %d/%d", size, flooded, got, control)
		if flooded < 1000 {
			t.Fatalf("size %d: the flood only sent %d datagrams", size, flooded)
		}
		if got*10 < control*8 {
			t.Fatalf("size %d: flood silenced the client: %d/%d frames", size, got, control)
		}
	}
}
