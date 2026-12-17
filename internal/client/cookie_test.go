package client_test

import (
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
)

// busyHost is a fake host that is always busy: it answers every Init with a
// cookie reply (the same cookie for the same sender, like the real one) and
// records the Inits it receives and whether their mac2 is valid.
type busyHost struct {
	conn    *net.UDPConn
	cs      proto.CookieSecrets
	mu      sync.Mutex
	inits   []bool // per Init: mac2 valid
	plain   int
	mac1    [16]byte
	senders map[netip.AddrPort]bool
	// echo, when set, is the mac1 the replies carry instead of the Init's
	echo *[16]byte
	// replyTimes sends each reply this many times
	repeat int
}

func newBusyHost(t *testing.T) *busyHost {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	b := &busyHost{conn: c, repeat: 1, senders: map[netip.AddrPort]bool{}}
	t.Cleanup(func() { c.Close() })
	go func() {
		buf := make([]byte, 2000)
		for {
			n, from, err := c.ReadFromUDPAddrPort(buf)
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
				c.WriteToUDPAddrPort(r, from)
			}
		}
	}()
	return b
}

func (b *busyHost) addr() netip.AddrPort { return b.conn.LocalAddr().(*net.UDPAddr).AddrPort() }

func (b *busyHost) snapshot() (valid []bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]bool(nil), b.inits...)
}

func connectTo(t *testing.T, to netip.AddrPort, tm client.Timings) *client.Session {
	inv := invite.Invite{HostKey: key(t).Public, HostSign: [32]byte{2}, HostDevice: [32]byte{3}, Secret: [32]byte{4},
		Candidates: []netip.AddrPort{to}}
	code, err := inv.Encode()
	if err != nil {
		t.Fatal(err)
	}
	s := client.New(client.Config{Key: key(t), Name: "x", Timings: tm, Bind4: "127.0.0.1:0"})
	t.Cleanup(s.Close)
	if err := s.ConnectInvite(code); err != nil {
		t.Fatal(err)
	}
	return s
}

func slowTimings() client.Timings {
	tm := timings()
	tm.HandshakeTimeout, tm.HandshakeRetransmit = 1500*time.Millisecond, 400*time.Millisecond
	return tm
}

// A cookie reply from the host we sent to makes the client repeat the same Init
// at once with mac2, and keep using the cookie for its retransmits. Replies
// cannot make it loop: the host here answers every Init, and sends every reply
// five times, and the client sends nothing but its ordinary retransmits.
func TestClientRepeatsItsInitWithTheCookieOnce(t *testing.T) {
	h := newBusyHost(t)
	h.repeat = 5
	start := time.Now()
	connectTo(t, h.addr(), slowTimings())
	eventually(t, "the Init with a cookie", func() bool { return len(h.snapshot()) >= 2 })
	if d := time.Since(start); d > 300*time.Millisecond {
		t.Fatalf("the Init with mac2 came after %v: it must be sent at once, not at the next retransmit", d)
	}
	time.Sleep(1100 * time.Millisecond) // two more retransmits
	got := h.snapshot()
	if got[0] {
		t.Fatal("the first Init has no cookie")
	}
	for i, v := range got[1:] {
		if !v {
			t.Fatalf("Init %d after the cookie reply carries no valid mac2", i+2)
		}
	}
	if len(got) < 3 || len(got) > 5 { // 1 plain, 1 at once, retransmits at 400, 800 (and 1200) ms
		t.Fatalf("%d Inits: replies made the client send more than one extra Init", len(got))
	}
}

// Only the candidate it sent to, and only a reply that echoes its Init's mac1,
// counts.
func TestClientIgnoresCookieRepliesItDidNotAskFor(t *testing.T) {
	h := newBusyHost(t)
	wrong := [16]byte{9, 9, 9}
	h.echo = &wrong // the host's own replies echo another Init's mac1
	connectTo(t, h.addr(), slowTimings())
	eventually(t, "first Init", func() bool { return len(h.snapshot()) >= 1 })
	time.Sleep(250 * time.Millisecond)
	if n := len(h.snapshot()); n != 1 {
		t.Fatalf("a reply that echoes another mac1 made the client send %d Inits", n)
	}
	// a correct reply, but from a socket that is not a candidate
	h.mu.Lock()
	mac1 := h.mac1
	var to netip.AddrPort
	for a := range h.senders {
		to = a
	}
	h.mu.Unlock()
	other := rawUDP(t)
	r := proto.AppendCookieReply(nil, mac1, h.cs.Cookie(to, time.Now()))
	other.WriteToUDPAddrPort(r, to)
	time.Sleep(250 * time.Millisecond)
	for _, valid := range h.snapshot() {
		if valid {
			t.Fatal("a reply from a stranger made the client send an Init with a cookie")
		}
	}
}

func rawUDP(t *testing.T) *net.UDPConn {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}
