package relay_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"math/rand"
	"net"
	"net/netip"
	"testing"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relaywire"
)

type probe struct {
	t    *testing.T
	conn *net.UDPConn
	to   netip.AddrPort
}

func newProbe(t *testing.T, to netip.AddrPort) *probe {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return &probe{t: t, conn: c, to: to}
}

// onlyCookies asserts that everything that comes back within d is a cookie reply
// (the answer to a busy relay, smaller than the Init it answers), and returns how many.
func (p *probe) onlyCookies(d time.Duration, what string) int {
	p.t.Helper()
	buf := make([]byte, 2000)
	n := 0
	for end := time.Now().Add(d); time.Now().Before(end); {
		p.conn.SetReadDeadline(end)
		m, _, err := p.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			break
		}
		if m != proto.CookieReplyLen || buf[0] != proto.TypeCookieReply {
			p.t.Fatalf("%s: the relay answered with %d bytes: % x", what, m, buf[:min(m, 16)])
		}
		n++
	}
	return n
}

func (p *probe) send(b []byte) { p.conn.WriteToUDPAddrPort(b, p.to) }

// silent asserts that nothing at all comes back within d.
func (p *probe) silent(d time.Duration, what string) {
	p.t.Helper()
	buf := make([]byte, 2000)
	p.conn.SetReadDeadline(time.Now().Add(d))
	if n, _, err := p.conn.ReadFromUDPAddrPort(buf); err == nil {
		p.t.Fatalf("%s: the relay answered with %d bytes: % x", what, n, buf[:min(n, 16)])
	}
}

// mac1 re-seals an Init's mac1 so the datagram passes the first check.
func mac1(key [32]byte, d []byte) {
	k := proto.MAC1Key(key)
	m := hmac.New(sha256.New, k[:])
	m.Write(d[:proto.InitNoiseEnd])
	copy(d[proto.InitNoiseEnd:proto.InitBodyLen], m.Sum(nil)[:16])
}

func TestRelayIsSilentToEveryoneWithoutACredential(t *testing.T) {
	t.Parallel()
	g := newRig(t, relaytest.Options{})
	to := g.r.Run.Addr
	p := newProbe(t, to)
	rng := rand.New(rand.NewSource(7))

	// random packets of every first byte and many sizes
	p.send(nil)
	for ty := 0; ty < 256; ty++ {
		p.send([]byte{byte(ty)})
		b := make([]byte, 20+rng.Intn(400))
		rng.Read(b)
		b[0] = byte(ty)
		p.send(b)
	}
	// a STUN binding request must not be answered either
	stun := make([]byte, 20)
	stun[1], stun[4], stun[5], stun[6], stun[7] = 1, 0x21, 0x12, 0xA4, 0x42
	p.send(stun)
	p.silent(500*time.Millisecond, "random packets")

	// a well formed v2 Init made without the relay's public key (so its mac1 is wrong)
	stranger := relaytest.NewDevice(t)
	var wrong [32]byte
	rng.Read(wrong[:])
	in, err := proto.NewInitiator(stranger.Key, wrong, [32]byte{}, proto.InitPayload{TimestampMs: 1, Mode: proto.ModeMember})
	if err != nil {
		t.Fatal(err)
	}
	p.send(in.Datagram())
	// the same Init with the right mac1 but encrypted to another key: garbage to the relay
	d := append([]byte(nil), in.Datagram()...)
	mac1(g.r.Addr.Key, d)
	p.send(d)
	p.silent(500*time.Millisecond, "an Init without the relay key")

	// with the relay's key, but without a credential: member mode with an unknown
	// key, an invite that does not exist, a claim with a wrong proof
	key := g.r.Addr.Key
	var zero [32]byte
	var proof [32]byte
	rng.Read(proof[:])
	for i, pl := range []proto.InitPayload{
		{TimestampMs: 10, Mode: proto.ModeMember},
		{TimestampMs: 11, Mode: proto.ModeInvite, InviteID: [8]byte{1, 2, 3, 4, 5, 6, 7, 8}},
		{TimestampMs: 12, Mode: proto.ModeClaim, Claim: proof},
	} {
		in, err := proto.NewInitiator(stranger.Key, key, zero, pl)
		if err != nil {
			t.Fatal(err)
		}
		p.send(in.Datagram())
		p.silent(300*time.Millisecond, "a credential-less Init "+string(rune('a'+i)))
	}
	// the member Init of a key that is not a member, with an invite secret as psk
	secret := g.invite(invOpts()).Secret
	in2, _ := proto.NewInitiator(stranger.Key, key, secret, proto.InitPayload{TimestampMs: 20, Mode: proto.ModeMember})
	p.send(in2.Datagram())
	p.silent(300*time.Millisecond, "member mode with an invite psk")

	// an Init of another version that does know the relay's key gets the one-datagram answer
	other := append([]byte(nil), in.Datagram()...)
	other[1] = 9
	mac1(key, other)
	p.send(other)
	buf := make([]byte, 100)
	p.conn.SetReadDeadline(time.Now().Add(time.Second))
	n, _, err := p.conn.ReadFromUDPAddrPort(buf)
	if err != nil || n != proto.UpdateRequiredLen || buf[0] != proto.TypeUpdateRequired {
		t.Fatalf("update required: %d bytes %v", n, err)
	}
	p.silent(200*time.Millisecond, "after the update-required answer")

	// nothing of this left state behind
	if info := g.r.Srv().RelayInfo(); info.Members != 1 || info.Waiting != 0 {
		t.Fatalf("state after the probes: %+v", info)
	}
	// and an invite still opens the waiting room for the right person
	d1 := relaytest.NewDevice(t)
	inv := g.invite(invOpts())
	c, err := g.r.DialInvite(d1, inv)
	if err != nil {
		t.Fatal(err)
	}
	_ = c
	g.waitWaiting(1)
}

// A flood of Inits that pass mac1 (the attacker has the address) costs the relay
// no reply and bounded work; afterwards the relay still serves.
func TestHandshakeFloodStaysWithinLimits(t *testing.T) {
	t.Parallel()
	g := newRig(t, relaytest.Options{})
	p := newProbe(t, g.r.Run.Addr)
	rng := rand.New(rand.NewSource(3))
	stranger := relaytest.NewDevice(t)
	end := time.Now().Add(1200 * time.Millisecond)
	sent := 0
	// at least 200 Inits, however slow the machine is
	for sent < 200 || time.Now().Before(end) {
		var psk [32]byte
		in, _ := proto.NewInitiator(stranger.Key, g.r.Addr.Key, psk, proto.InitPayload{TimestampMs: uint64(sent + 1), Mode: proto.ModeMember})
		p.send(in.Datagram())
		b := make([]byte, proto.InitLen)
		rng.Read(b)
		b[0], b[1] = proto.TypeInit, proto.Version
		mac1(g.r.Addr.Key, b)
		p.send(b)
		sent += 2
	}
	// The relay may say that it is busy (a cookie reply, never more than one small
	// datagram per Init it received), and nothing else.
	if n := p.onlyCookies(500*time.Millisecond, "the flood"); n > sent {
		t.Fatalf("%d replies to %d Inits", n, sent)
	}
	// the per-IP limit refills (5/s) and the owner can still connect
	time.Sleep(1500 * time.Millisecond)
	c := g.r.DialOwner(g.owner)
	waitAdmitted(t, c)
}

func TestRelayAddressDoesNotLeakTheClaimCode(t *testing.T) {
	t.Parallel()
	g := newRig(t, relaytest.Options{})
	// the SQR1 address alone (relay key and addresses) is not enough to claim:
	// a claim needs the code (and after the claim nothing works at all).
	a := relaywire.Address{Key: g.r.Addr.Key, Candidates: g.r.Addr.Candidates}
	s, err := a.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := relaywire.DecodeAddress(s); err != nil || got.Key != a.Key {
		t.Fatal(err)
	}
	if _, err := g.r.TryClaim(relaytest.NewOwner(t), "0000-0000-0000-0000"); err == nil {
		t.Fatal("a guessed code was answered")
	}
}
