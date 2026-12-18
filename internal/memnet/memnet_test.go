package memnet

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"testing"
	"testing/synctest"
	"time"
)

var (
	hostA = netip.MustParseAddr("10.0.0.2")
	hostB = netip.MustParseAddr("10.0.0.3")
)

func listen(t *testing.T, h *Host, port uint16) *Conn {
	t.Helper()
	c, err := h.Listen("udp4", netip.AddrPortFrom(netip.IPv4Unspecified(), port))
	if err != nil {
		t.Fatal(err)
	}
	return c.(*Conn)
}

func read(t *testing.T, c *Conn) (string, netip.AddrPort) {
	t.Helper()
	buf := make([]byte, 100)
	n, from, err := c.ReadFromUDPAddrPort(buf)
	if err != nil {
		t.Fatal(err)
	}
	return string(buf[:n]), from
}

func TestDeliveryInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := New(1)
		a, b := listen(t, n.Host(hostA), 0), listen(t, n.Host(hostB), 7000)
		for _, s := range []string{"one", "two", "three"} {
			if _, err := a.WriteToUDPAddrPort([]byte(s), b.Addr()); err != nil {
				t.Fatal(err)
			}
		}
		for _, want := range []string{"one", "two", "three"} {
			got, from := read(t, b)
			if got != want || from != a.Addr() {
				t.Fatalf("got %q from %v, want %q from %v", got, from, want, a.Addr())
			}
		}
	})
}

func TestLoopbackReachesOwnHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := New(1).Host(hostA)
		a, b := listen(t, h, 0), listen(t, h, 7000)
		a.WriteToUDPAddrPort([]byte("x"), netip.MustParseAddrPort("127.0.0.1:7000"))
		if got, _ := read(t, b); got != "x" {
			t.Fatal(got)
		}
	})
}

func TestLatencyIsVirtualTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := New(1)
		n.SetDefaultLink(Link{Latency: 40 * time.Millisecond})
		a, b := listen(t, n.Host(hostA), 0), listen(t, n.Host(hostB), 7000)
		start := time.Now()
		a.WriteToUDPAddrPort([]byte("x"), b.Addr())
		read(t, b)
		if d := time.Since(start); d != 40*time.Millisecond {
			t.Fatalf("took %v, want 40ms", d)
		}
	})
}

// outcome sends 200 datagrams over a lossy, jittery link and returns what
// arrived, in order.
func outcome(t *testing.T, seed uint64) []string {
	var got []string
	synctest.Test(t, func(t *testing.T) {
		n := New(seed)
		n.SetDefaultLink(Link{Loss: 0.3, Latency: 10 * time.Millisecond, Jitter: 30 * time.Millisecond})
		a, b := listen(t, n.Host(hostA), 0), listen(t, n.Host(hostB), 7000)
		for i := 0; i < 200; i++ {
			a.WriteToUDPAddrPort([]byte{byte(i)}, b.Addr())
			time.Sleep(time.Millisecond)
		}
		time.Sleep(time.Second)
		b.SetReadDeadline(time.Now())
		buf := make([]byte, 10)
		for {
			k, _, err := b.ReadFromUDPAddrPort(buf)
			if err != nil {
				break
			}
			got = append(got, string(buf[:k]))
		}
	})
	return got
}

func TestLossAndReorderAreDeterministicPerSeed(t *testing.T) {
	x, y, z := outcome(t, 7), outcome(t, 7), outcome(t, 8)
	if len(x) == 0 || len(x) == 200 {
		t.Fatalf("loss not applied: %d of 200 arrived", len(x))
	}
	if len(x) != len(y) {
		t.Fatalf("same seed, different outcome: %d vs %d", len(x), len(y))
	}
	for i := range x {
		if x[i] != y[i] {
			t.Fatalf("same seed, different outcome at %d", i)
		}
	}
	same := len(x) == len(z)
	for i := 0; same && i < len(x); i++ {
		same = x[i] == z[i]
	}
	if same {
		t.Fatal("different seeds gave the same outcome")
	}
	sorted := true
	for i := 1; i < len(x); i++ {
		if x[i][0] < x[i-1][0] {
			sorted = false
		}
	}
	if sorted {
		t.Fatal("jitter did not reorder anything")
	}
}

func TestBlackoutIsPerDirection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := New(1)
		n.SetLink(hostA, hostB, Link{Blackout: true})
		a, b := listen(t, n.Host(hostA), 7000), listen(t, n.Host(hostB), 7000)
		a.WriteToUDPAddrPort([]byte("lost"), b.Addr())
		b.WriteToUDPAddrPort([]byte("ok"), a.Addr())
		if got, _ := read(t, a); got != "ok" {
			t.Fatal(got)
		}
		b.SetReadDeadline(time.Now().Add(time.Second))
		if _, _, err := b.ReadFromUDPAddrPort(make([]byte, 10)); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("got %v, want a timeout", err)
		}
	})
}

func TestReadDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := listen(t, New(1).Host(hostA), 0)
		start := time.Now()
		c.SetReadDeadline(start.Add(250 * time.Millisecond))
		_, _, err := c.ReadFromUDPAddrPort(make([]byte, 10))
		var ne net.Error
		if !errors.As(err, &ne) || !ne.Timeout() {
			t.Fatalf("got %v, want a timeout error", err)
		}
		if d := time.Since(start); d != 250*time.Millisecond {
			t.Fatalf("timed out after %v", d)
		}
		// A deadline set while a reader waits applies to it, and a cleared one does not.
		go func() { time.Sleep(time.Second); c.SetReadDeadline(time.Now()) }()
		c.SetReadDeadline(time.Time{})
		if _, _, err := c.ReadFromUDPAddrPort(make([]byte, 10)); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("got %v", err)
		}
	})
}

func TestCloseWakesReaderAndFreesPort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := New(1).Host(hostA)
		c := listen(t, h, 7000)
		done := make(chan error, 1)
		go func() { _, _, err := c.ReadFromUDPAddrPort(make([]byte, 10)); done <- err }()
		synctest.Wait()
		c.Close()
		if err := <-done; !errors.Is(err, net.ErrClosed) {
			t.Fatalf("got %v, want net.ErrClosed", err)
		}
		if _, err := c.WriteToUDPAddrPort([]byte("x"), c.Addr()); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("write after close: %v", err)
		}
		listen(t, h, 7000) // the port is free again
	})
}

func TestObserverAndTruncation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := New(1)
		var seen []Datagram
		n.Observe(func(d Datagram) { seen = append(seen, d) })
		a, b := listen(t, n.Host(hostA), 0), listen(t, n.Host(hostB), 7000)
		a.WriteToUDPAddrPort([]byte("abcdef"), b.Addr())
		buf := make([]byte, 3)
		k, _, err := b.ReadFromUDPAddrPort(buf)
		if err != nil || string(buf[:k]) != "abc" {
			t.Fatalf("got %q, %v", buf[:k], err)
		}
		if len(seen) != 1 || string(seen[0].Payload) != "abcdef" || seen[0].From != a.Addr() || seen[0].To != b.Addr() {
			t.Fatalf("observer saw %+v", seen)
		}
	})
}

func TestListenErrors(t *testing.T) {
	h := New(1).Host(hostA)
	if _, err := h.Listen("udp6", netip.MustParseAddrPort("[::]:0")); err == nil {
		t.Fatal("udp6 should fail")
	}
	listen(t, h, 7000)
	if _, err := h.Listen("udp4", netip.MustParseAddrPort("0.0.0.0:7000")); err == nil {
		t.Fatal("second bind of a port should fail")
	}
}
