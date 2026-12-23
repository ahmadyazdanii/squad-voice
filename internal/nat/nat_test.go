package nat

import (
	"context"
	"encoding/binary"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"
)

func xorResp(tx []byte, ap netip.AddrPort, xor bool) []byte {
	var val []byte
	port := ap.Port()
	ip4 := ap.Addr().As4()
	if xor {
		port ^= 0x2112
		m := []byte{0x21, 0x12, 0xA4, 0x42}
		for i := range ip4 {
			ip4[i] ^= m[i]
		}
	}
	val = append([]byte{0, 1, byte(port >> 8), byte(port)}, ip4[:]...)
	typ := uint16(attrMapped)
	if xor {
		typ = attrXorMapped
	}
	attr := binary.BigEndian.AppendUint16(nil, typ)
	attr = binary.BigEndian.AppendUint16(attr, uint16(len(val)))
	attr = append(attr, val...)
	h := binary.BigEndian.AppendUint16(nil, stunBindingResp)
	h = binary.BigEndian.AppendUint16(h, uint16(len(attr)))
	h = binary.BigEndian.AppendUint32(h, stunMagic)
	h = append(h, tx...)
	return append(h, attr...)
}

func TestSTUNQuery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := netip.MustParseAddrPort("198.51.100.1:3478")
		pub := netip.MustParseAddrPort("203.0.113.9:54321")
		var s *STUN
		sent := make(chan []byte, 8)
		s = NewSTUN(func(to netip.AddrPort, b []byte) error {
			if to != server {
				t.Errorf("sent to %v", to)
			}
			sent <- append([]byte(nil), b...)
			return nil
		})
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		go func() {
			req := <-sent
			if len(req) != 20 || req[0] != 0 || req[1] != 1 {
				t.Errorf("bad request %x", req)
			}
			tx := req[8:20]
			// wrong source address: ignored
			if s.Handle(netip.MustParseAddrPort("198.51.100.2:3478"), xorResp(tx, pub, true)) {
				t.Error("accepted response from the wrong address")
			}
			// wrong transaction: not consumed
			bad := xorResp(tx, pub, true)
			bad[10] ^= 1
			if s.Handle(server, bad) {
				t.Error("accepted wrong txid")
			}
			// garbage
			s.Handle(server, []byte{1, 2, 3})
			s.Handle(server, make([]byte, 20))
			if !s.Handle(netip.AddrPortFrom(netip.MustParseAddr("::ffff:198.51.100.1"), 3478), xorResp(tx, pub, true)) {
				t.Error("rejected the genuine response")
			}
		}()
		got, err := s.Query(ctx, server)
		if err != nil || got != pub {
			t.Fatal(got, err)
		}
		if len(s.pending) != 0 {
			t.Fatal("pending leaked")
		}
	})
}

func TestSTUNPlainMappedAndTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := netip.MustParseAddrPort("198.51.100.1:3478")
		pub := netip.MustParseAddrPort("203.0.113.9:1000")
		var s *STUN
		s = NewSTUN(func(to netip.AddrPort, b []byte) error {
			go s.Handle(server, xorResp(b[8:20], pub, false))
			return nil
		})
		if got, err := s.Query(context.Background(), server); err != nil || got != pub {
			t.Fatal(got, err)
		}
		s2 := NewSTUN(func(netip.AddrPort, []byte) error { return nil })
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		start := time.Now()
		if _, err := s2.Query(ctx, server); err != ErrSTUNTimeout {
			t.Fatal(err)
		}
		if d := time.Since(start); d != 3*time.Second {
			t.Fatalf("gave up after %v", d)
		}
	})
}

func TestSTUNParserNoPanic(t *testing.T) {
	good := xorResp(make([]byte, 12), netip.MustParseAddrPort("1.2.3.4:5"), true)
	for i := 0; i <= len(good); i++ {
		for _, b := range [][]byte{good[:i], append(append([]byte(nil), good[:i]...), 0xFF, 0xFF)} {
			if len(b) >= 20 {
				parseMapped(b)
			}
		}
	}
	for i := 20; i < len(good); i++ {
		b := append([]byte(nil), good...)
		b[i] = 0xFF
		parseMapped(b)
	}
}

func TestPrioritizeAndLocal(t *testing.T) {
	ifs := []Iface{
		{Name: "Ethernet", Up: true, Addrs: []netip.Prefix{
			netip.MustParsePrefix("192.168.1.20/24"),
			netip.MustParsePrefix("169.254.3.4/16"),
			netip.MustParsePrefix("fe80::1/64"),
			netip.MustParsePrefix("2001:db8::5/64"),
			netip.MustParsePrefix("fd00::5/64"),
		}},
		{Name: "Radmin VPN", Up: true, Addrs: []netip.Prefix{netip.MustParsePrefix("26.4.5.6/8")}},
		{Name: "Loopback Pseudo-Interface 1", Up: true, Addrs: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/8")}},
		{Name: "vEthernet (WSL)", Up: true, Addrs: []netip.Prefix{netip.MustParsePrefix("172.20.0.1/20")}},
		{Name: "Wi-Fi", Up: false, Addrs: []netip.Prefix{netip.MustParsePrefix("10.9.9.9/24")}},
		{Name: "Tailscale", Up: true, Addrs: []netip.Prefix{netip.MustParsePrefix("100.101.102.103/10")}},
	}
	lan, vpn, v6 := Local(ifs, 7788)
	if len(lan) != 1 || lan[0].Addr().String() != "192.168.1.20" {
		t.Fatal(lan)
	}
	if len(vpn) != 2 || len(v6) != 1 {
		t.Fatal(vpn, v6)
	}
	pub := netip.MustParseAddrPort("203.0.113.9:7788")
	got := Prioritize(Sources{
		STUN:   []netip.AddrPort{pub},
		UPnP:   []netip.AddrPort{pub, netip.MustParseAddrPort("203.0.113.9:7790")},
		Manual: []netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:7788"), netip.MustParseAddrPort("[::ffff:203.0.113.9]:7788")},
		LAN:    lan, VPN: vpn, IPv6: v6,
	})
	want := []string{"203.0.113.9:7788", "203.0.113.9:7790", "192.168.1.20:7788", "26.4.5.6:7788", "100.101.102.103:7788", "[2001:db8::5]:7788"}
	if len(got) != len(want) {
		t.Fatal(got)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Fatalf("%d: %v want %s", i, got[i], want[i])
		}
	}
	var many []netip.AddrPort
	for i := 1; i < 30; i++ {
		many = append(many, netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, 0, byte(i)}), 1))
	}
	if n := len(Prioritize(Sources{LAN: many})); n != MaxCandidates {
		t.Fatal(n)
	}
}

func FuzzSTUNHandle(f *testing.F) {
	server := netip.MustParseAddrPort("198.51.100.1:3478")
	f.Add(xorResp(make([]byte, 12), netip.MustParseAddrPort("1.2.3.4:5"), true))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		s := NewSTUN(func(netip.AddrPort, []byte) error { return nil })
		s.Handle(server, b)
		if len(b) >= 20 {
			parseMapped(b)
		}
	})
}

func fakeSearch(d time.Duration, keys ...string) searchFn {
	return func(ctx context.Context) []IGDClient {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return nil
		}
		var out []IGDClient
		for _, k := range keys {
			out = append(out, IGDClient{Key: k})
		}
		return out
	}
}

// Regression: five searches that each take "2 s" must not share one
// sequential 3 s budget; only the last finds the (IGD1) gateway.
func TestDiscoverRunsSearchesConcurrently(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := 2 * time.Second
		fns := []searchFn{fakeSearch(d), fakeSearch(d), fakeSearch(d), fakeSearch(d), fakeSearch(d, "igd1")}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		start := time.Now()
		got := discoverWith(ctx, fns, discoverGrace)
		if len(got) != 1 || got[0].Key != "igd1" {
			t.Fatalf("got %+v", got)
		}
		if took := time.Since(start); took != d {
			t.Fatalf("took %v, want the %v of one search", took, d)
		}
	})
}

func TestDiscoverOrderDedupeAndGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := 500 * time.Millisecond
		fns := []searchFn{
			fakeSearch(3*d, "a", "b"), // preferred but slower
			fakeSearch(d, "b", "c"),   // duplicate of b
			fakeSearch(40*d, "late"),  // beyond the grace period
		}
		start := time.Now()
		got := discoverWith(context.Background(), fns, 4*d)
		var keys []string
		for _, c := range got {
			keys = append(keys, c.Key)
		}
		if len(keys) != 3 || keys[0] != "a" || keys[1] != "b" || keys[2] != "c" {
			t.Fatalf("keys %v", keys)
		}
		// The grace period starts with the first answer.
		if took := time.Since(start); took != 5*d {
			t.Fatalf("took %v, want %v: did not stop after the grace period", took, 5*d)
		}
	})
}
