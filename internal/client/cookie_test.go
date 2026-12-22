package client_test

import (
	"net/netip"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
	"squadvoice/internal/udpsock"
)

// busyHost is a fake host that is always busy: it answers every Init with a
// cookie reply (the same cookie for the same sender, like the real one) and
// records the Inits it receives, when, and whether their mac2 is valid.
type busyHost struct {
	conn    udpsock.PacketConn
	addr    netip.AddrPort
	start   time.Time
	cs      proto.CookieSecrets
	mu      sync.Mutex
	inits   []bool          // per Init: mac2 valid
	at      []time.Duration // per Init: when it arrived, since start
	mac1    [16]byte
	senders map[netip.AddrPort]bool
	// echo, when set, is the mac1 the replies carry instead of the Init's
	echo *[16]byte
	// repeat sends each reply this many times
	repeat int
}

// newSocket opens a socket on a new host of the test's network and returns it
// with the address others reach it at.
func newSocket(t *testing.T) (udpsock.PacketConn, netip.AddrPort) {
	t.Helper()
	c, err := client.Device(t).Listen("udp4", netip.MustParseAddrPort("0.0.0.0:0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c, c.(interface{ Addr() netip.AddrPort }).Addr()
}

// newBusyHost starts the fake host. setup adjusts it before it reads anything.
func newBusyHost(t *testing.T, setup func(*busyHost)) *busyHost {
	b := &busyHost{start: time.Now(), repeat: 1, senders: map[netip.AddrPort]bool{}}
	b.conn, b.addr = newSocket(t)
	setup(b)
	go func() {
		buf := make([]byte, 2000)
		for {
			n, from, err := b.conn.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			d := buf[:n]
			if n != proto.InitLen || d[0] != proto.TypeInit {
				continue
			}
			b.mu.Lock()
			valid := b.cs.CheckInitMAC2(from, d, time.Now())
			b.inits = append(b.inits, valid)
			b.at = append(b.at, time.Since(b.start))
			b.mac1 = proto.InitMAC1(d)
			b.senders[from] = true
			mac1 := b.mac1
			if b.echo != nil {
				mac1 = *b.echo
			}
			repeat := b.repeat
			b.mu.Unlock()
			if valid {
				continue // proven: a real host would answer; this one only counts
			}
			var out [proto.CookieReplyLen]byte
			r := proto.AppendCookieReply(out[:0], mac1, b.cs.Cookie(from, time.Now()))
			for i := 0; i < repeat; i++ {
				b.conn.WriteToUDPAddrPort(r, from)
			}
		}
	}()
	return b
}

func (b *busyHost) snapshot() (valid []bool, at []time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.inits), slices.Clone(b.at)
}

func connectTo(t *testing.T, to netip.AddrPort) *client.Session {
	inv := invite.Invite{HostKey: key(t).Public, HostSign: [32]byte{2}, HostDevice: [32]byte{3}, Secret: [32]byte{4},
		Candidates: []netip.AddrPort{to}}
	code, err := inv.Encode()
	if err != nil {
		t.Fatal(err)
	}
	s := client.New(onNet(t, client.Config{Key: key(t), Name: "x"}))
	t.Cleanup(s.Close)
	if err := s.ConnectInvite(code); err != nil {
		t.Fatal(err)
	}
	return s
}

// after advances virtual time by d and lets everything that follows happen.
func after(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// A cookie reply from the host we sent to makes the client repeat the same Init
// at once with mac2, and keep using the cookie for its retransmits. Replies
// cannot make it loop: the host here answers every Init, and sends every reply
// five times, and the client sends nothing but its ordinary retransmits.
func TestClientRepeatsItsInitWithTheCookieOnce(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		h := newBusyHost(t, func(b *busyHost) { b.repeat = 5 })
		connectTo(t, h.addr)
		after(1100 * time.Millisecond)
		got, at := h.snapshot()
		// The first Init, the one with the cookie at the same instant (not at the next
		// retransmit), then the retransmits every 250 ms.
		const ms = time.Millisecond
		want := []time.Duration{0, 0, 250 * ms, 500 * ms, 750 * ms, 1000 * ms}
		if !slices.Equal(at, want) {
			t.Fatalf("Inits at %v, want %v: replies must add exactly one Init", at, want)
		}
		if got[0] {
			t.Fatal("the first Init has no cookie")
		}
		for i, v := range got[1:] {
			if !v {
				t.Fatalf("Init %d after the cookie reply carries no valid mac2", i+2)
			}
		}
	})
}

// Only the candidate it sent to, and only a reply that echoes its Init's mac1,
// counts.
func TestClientIgnoresCookieRepliesItDidNotAskFor(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		wrong := [16]byte{9, 9, 9}
		h := newBusyHost(t, func(b *busyHost) { b.echo = &wrong }) // the host's own replies echo another Init's mac1
		connectTo(t, h.addr)
		after(249 * time.Millisecond)
		if got, at := h.snapshot(); len(got) != 1 {
			t.Fatalf("a reply that echoes another mac1 made the client send an Init (Inits at %v)", at)
		}
		// a correct reply, but from a socket that is not a candidate
		h.mu.Lock()
		mac1 := h.mac1
		var to netip.AddrPort
		for a := range h.senders {
			to = a
		}
		h.mu.Unlock()
		other, _ := newSocket(t)
		r := proto.AppendCookieReply(nil, mac1, h.cs.Cookie(to, time.Now()))
		if _, err := other.WriteToUDPAddrPort(r, to); err != nil {
			t.Fatal(err)
		}
		after(300 * time.Millisecond)
		got, at := h.snapshot()
		if want := []time.Duration{0, 250 * time.Millisecond, 500 * time.Millisecond}; !slices.Equal(at, want) {
			t.Fatalf("Inits at %v, want %v", at, want)
		}
		for _, valid := range got {
			if valid {
				t.Fatal("a reply from a stranger made the client send an Init with a cookie")
			}
		}
	})
}
