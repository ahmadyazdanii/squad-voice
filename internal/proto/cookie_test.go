package proto

import (
	"bytes"
	"net/netip"
	"testing"
	"time"
)

var (
	addrA = netip.MustParseAddrPort("203.0.113.5:4000")
	addrB = netip.MustParseAddrPort("203.0.113.5:4001")
)

func newInit(t testing.TB) (*Initiator, Keypair) {
	host, cli := mustKP(t), mustKP(t)
	in, err := NewInitiator(cli, host.Public, [32]byte{}, InitPayload{TimestampMs: 7, Mode: ModeMember})
	if err != nil {
		t.Fatal(err)
	}
	return in, host
}

func TestCookieReplyIsSmallerThanInit(t *testing.T) {
	if CookieReplyLen >= InitLen || CookieReplyLen >= InitBodyLen {
		t.Fatalf("reply %d must be smaller than an Init (%d, v1: %d)", CookieReplyLen, InitLen, InitBodyLen)
	}
	r := AppendCookieReply(nil, [16]byte{1}, [16]byte{2})
	if len(r) != CookieReplyLen || r[0] != TypeCookieReply || r[1] != Version {
		t.Fatalf("% x", r)
	}
}

func TestInitWithoutCookieHasZeroMAC2(t *testing.T) {
	in, host := newInit(t)
	k := MAC1Key(host.Public)
	d := in.Datagram()
	if len(d) != InitLen || !CheckInitMAC1(&k, d) {
		t.Fatal("bad init")
	}
	if !bytes.Equal(d[InitBodyLen:], make([]byte, CookieLen)) {
		t.Fatal("mac2 must be zero without a cookie")
	}
	var cs CookieSecrets
	if cs.CheckInitMAC2(addrA, d, time.Now()) {
		t.Fatal("a zero mac2 is valid")
	}
}

func TestCookieRoundTrip(t *testing.T) {
	in, host := newInit(t)
	k := MAC1Key(host.Public)
	var cs CookieSecrets
	now := time.Now()
	cookie := cs.Cookie(addrA, now)
	if cookie == cs.Cookie(addrB, now) {
		t.Fatal("cookie ignores the port")
	}
	// The cookie reply is accepted only by the Init it answers.
	reply := AppendCookieReply(nil, InitMAC1(in.Datagram()), cookie)
	got, ok := in.AcceptCookieReply(reply)
	if !ok || got != cookie {
		t.Fatal("reply to own Init refused")
	}
	other, _ := newInit(t)
	if _, ok := other.AcceptCookieReply(reply); ok {
		t.Fatal("reply to another Init accepted")
	}
	for _, bad := range [][]byte{nil, reply[:len(reply)-1], append(append([]byte(nil), reply...), 0)} {
		if _, ok := in.AcceptCookieReply(bad); ok {
			t.Fatal("malformed reply accepted")
		}
	}
	v := append([]byte(nil), reply...)
	v[1] ^= 1
	if _, ok := in.AcceptCookieReply(v); ok {
		t.Fatal("reply of another version accepted")
	}
	d := in.DatagramWithCookie(got)
	if !CheckInitMAC1(&k, d) {
		t.Fatal("mac1 must still be valid with mac2")
	}
	if !bytes.Equal(d[:InitBodyLen], in.Datagram()[:InitBodyLen]) {
		t.Fatal("only mac2 may differ")
	}
	if !cs.CheckInitMAC2(addrA, d, now) {
		t.Fatal("valid mac2 refused")
	}
	if cs.CheckInitMAC2(addrB, d, now) {
		t.Fatal("mac2 valid from another port")
	}
	if cs.CheckInitMAC2(netip.MustParseAddrPort("203.0.113.6:4000"), d, now) {
		t.Fatal("mac2 valid from another address")
	}
	// the same address seen through a dual-stack socket
	if !cs.CheckInitMAC2(netip.MustParseAddrPort("[::ffff:203.0.113.5]:4000"), d, now) {
		t.Fatal("mapped address refused")
	}
	for i := InitBodyLen; i < InitLen; i++ {
		x := append([]byte(nil), d...)
		x[i] ^= 1
		if cs.CheckInitMAC2(addrA, x, now) {
			t.Fatalf("flipped mac2 byte %d accepted", i)
		}
	}
	// mac2 covers mac1 and the Noise message too
	for _, i := range []int{3, 100, InitNoiseEnd + 1} {
		x := append([]byte(nil), d...)
		x[i] ^= 1
		if cs.CheckInitMAC2(addrA, x, now) {
			t.Fatalf("mac2 valid after changing byte %d", i)
		}
	}
	if cs.CheckInitMAC2(addrA, d[:InitBodyLen], now) {
		t.Fatal("v1 sized datagram has no mac2")
	}
}

func TestCookieSecretRotation(t *testing.T) {
	in, _ := newInit(t)
	var cs CookieSecrets
	t0 := time.Unix(1_000_000, 0)
	d := in.DatagramWithCookie(cs.Cookie(addrA, t0))
	if !cs.CheckInitMAC2(addrA, d, t0.Add(CookieLife-time.Second)) {
		t.Fatal("cookie invalid before the first rotation")
	}
	// after one rotation the previous secret still validates
	if !cs.CheckInitMAC2(addrA, d, t0.Add(CookieLife+time.Second)) {
		t.Fatal("cookie must survive one rotation")
	}
	// a cookie given just before a rotation lives at least CookieLife
	t1 := t0.Add(CookieLife + 30*time.Second)
	d1 := in.DatagramWithCookie(cs.Cookie(addrA, t1))
	if !cs.CheckInitMAC2(addrA, d1, t1.Add(CookieLife)) {
		t.Fatal("a cookie must be valid for at least CookieLife")
	}
	// two rotations later it is gone
	if cs.CheckInitMAC2(addrA, d, t0.Add(2*CookieLife+time.Second)) {
		t.Fatal("cookie valid after two rotations")
	}
	// the clock jumping back must not keep old secrets alive
	if cs.CheckInitMAC2(addrA, d, t0.Add(-time.Hour)) {
		t.Fatal("cookie valid after a clock jump")
	}
}

func TestCookieJar(t *testing.T) {
	var j CookieJar
	now := time.Now()
	c1, c2 := [16]byte{1}, [16]byte{2}
	if _, ok := j.Get(addrA, 5, now); ok {
		t.Fatal("empty jar")
	}
	if !j.Put(addrA, 5, c1, now) {
		t.Fatal("first cookie is new")
	}
	if j.Put(addrA, 5, c1, now.Add(time.Second)) {
		t.Fatal("the same cookie again is not new: a repeated reply must not make the client repeat itself")
	}
	if !j.Put(addrA, 5, c2, now.Add(time.Second)) {
		t.Fatal("a different cookie is new")
	}
	if c, ok := j.Get(addrA, 5, now.Add(time.Second)); !ok || c != c2 {
		t.Fatal("get")
	}
	if _, ok := j.Get(addrA, 6, now); ok {
		t.Fatal("cookie of another local port")
	}
	if _, ok := j.Get(addrB, 5, now); ok {
		t.Fatal("cookie of another host")
	}
	if _, ok := j.Get(addrA, 5, now.Add(time.Second+CookieLife)); ok {
		t.Fatal("cookie kept longer than CookieLife")
	}
	for i := 0; i < 5*maxJar; i++ {
		j.Put(netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, byte(i >> 8), byte(i)}), 1), 1, c1, now)
	}
	if len(j.m) > maxJar {
		t.Fatalf("jar grew to %d", len(j.m))
	}
}

// Other versions' Inits (v1 had no mac2) are still recognised for the
// update-required answer.
func TestOtherVersionInitSizes(t *testing.T) {
	in, host := newInit(t)
	k := MAC1Key(host.Public)
	for _, n := range []int{InitBodyLen, InitLen} {
		d := append([]byte(nil), in.Datagram()[:n]...)
		d[1] = 1
		m := computeMAC1(&k, d[:InitNoiseEnd])
		copy(d[InitNoiseEnd:], m[:])
		if !CheckOtherVersionInit(&k, d) {
			t.Fatalf("v1 Init of %d bytes not recognised", n)
		}
	}
	if CheckOtherVersionInit(&k, in.Datagram()[:InitBodyLen-1]) || CheckOtherVersionInit(&k, append(in.Datagram(), 0)) {
		t.Fatal("odd sizes recognised")
	}
}

func FuzzCookie(f *testing.F) {
	in, host := newInit(f)
	cs := &CookieSecrets{}
	now := time.Unix(1_000_000, 0)
	ck := cs.Cookie(addrA, now)
	f.Add(AppendCookieReply(nil, in.MAC1(), ck))
	f.Add(in.DatagramWithCookie(ck))
	f.Add(in.Datagram())
	f.Add([]byte{TypeCookieReply})
	k := MAC1Key(host.Public)
	f.Fuzz(func(t *testing.T, b []byte) {
		if m1, c, err := ParseCookieReply(b); err == nil {
			if !bytes.Equal(AppendCookieReply(nil, m1, c), b) {
				t.Fatal("cookie reply does not round trip")
			}
		}
		if _, ok := in.AcceptCookieReply(b); ok {
			// accepted only if it echoes this Init's mac1
			if m1, _, _ := ParseCookieReply(b); m1 != in.MAC1() {
				t.Fatal("accepted a reply for another Init")
			}
		}
		cs.CheckInitMAC2(addrA, b, now)
		CheckInitMAC1(&k, b)
		CheckOtherVersionInit(&k, b)
		var j CookieJar
		j.Put(addrA, 1, [16]byte{b0(b)}, now)
	})
}

func b0(b []byte) byte {
	if len(b) == 0 {
		return 0
	}
	return b[0]
}

func TestPingEchoRoundTrip(t *testing.T) {
	p := Ping{TimestampMs: 5, State: PingMuted, RTTMs: 7, LossPercent: 1, Echo: [TokenLen]byte{1, 2, 3, 4, 5, 6, 7, 8}}
	b := AppendPing(nil, p)
	if len(b) != PingLen {
		t.Fatal(len(b))
	}
	got, err := ParsePing(b)
	if err != nil || got != p {
		t.Fatal(got, err)
	}
	if _, err := ParsePing(b[:13]); err == nil {
		t.Fatal("a Ping without an echo is not accepted")
	}
}
