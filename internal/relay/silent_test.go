package relay_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"math/rand"
	"net/netip"
	"testing"
	"time"

	"squadvoice/internal/memnet"
	"squadvoice/internal/proto"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relaywire"
	"squadvoice/internal/udpsock"
)

// probe is a raw datagram socket of its own host on the in-memory network: it
// sends what a stranger sends, and what the relay sends back to it is read from
// the network's record, not from a socket with a timeout, so that "nothing came
// back" is an exact statement about the whole time that passed.
type probe struct {
	t    *testing.T
	g    *rig
	sock udpsock.PacketConn
	addr netip.AddrPort
	seen int // position in the record: what came before it has been looked at
}

// newProbe opens a socket on the host with the given address.
func newProbe(t *testing.T, g *rig, host netip.Addr) *probe {
	t.Helper()
	c, err := g.nw.Host(host).Listen("udp4", netip.MustParseAddrPort("0.0.0.0:0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	p := &probe{t: t, g: g, sock: c, addr: netip.AddrPortFrom(host, c.LocalAddrPort().Port())}
	p.seen = g.wire.mark()
	return p
}

var strangerHost = netip.MustParseAddr("10.0.9.9")

func (p *probe) send(b []byte) { p.sock.WriteToUDPAddrPort(b, p.g.r.Addr.Candidates[0]) }

// replies are the datagrams the relay sent to this probe since the last look.
func (p *probe) replies() []memnet.Datagram {
	p.t.Helper()
	settle()
	out := p.g.wire.after(p.seen, func(d memnet.Datagram) bool { return d.To == p.addr })
	p.seen = p.g.wire.mark()
	return out
}

// silent lets d of virtual time pass and asserts that the relay sent this probe
// nothing at all since the last look: not during d, and not at once.
func (p *probe) silent(d time.Duration, what string) {
	p.t.Helper()
	time.Sleep(d)
	if r := p.replies(); len(r) != 0 {
		p.t.Fatalf("%s: the relay answered with %d datagram(s), the first %d bytes: % x", what, len(r), len(r[0].Payload), r[0].Payload[:min(len(r[0].Payload), 16)])
	}
}

// onlyCookies lets d pass and asserts that everything the relay sent back is a
// cookie reply (the answer to a busy relay, smaller than the Init it answers),
// and returns how many.
func (p *probe) onlyCookies(d time.Duration, what string) int {
	p.t.Helper()
	time.Sleep(d)
	r := p.replies()
	for _, dg := range r {
		if len(dg.Payload) != proto.CookieReplyLen || dg.Payload[0] != proto.TypeCookieReply {
			p.t.Fatalf("%s: the relay answered with %d bytes: % x", what, len(dg.Payload), dg.Payload[:min(len(dg.Payload), 16)])
		}
	}
	return len(r)
}

// mac1 re-seals an Init's mac1 so the datagram passes the first check.
func mac1(key [32]byte, d []byte) {
	k := proto.MAC1Key(key)
	m := hmac.New(sha256.New, k[:])
	m.Write(d[:proto.InitNoiseEnd])
	copy(d[proto.InitNoiseEnd:proto.InitBodyLen], m.Sum(nil)[:16])
}

func TestRelayIsSilentToEveryoneWithoutACredential(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		p := newProbe(t, g, strangerHost)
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
		p.silent(5*time.Second, "random packets")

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
		p.silent(5*time.Second, "an Init without the relay key")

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
			p.silent(5*time.Second, "a credential-less Init "+string(rune('a'+i)))
		}
		// the member Init of a key that is not a member, with an invite secret as psk
		secret := g.invite(invOpts()).Secret
		p.replies() // (the invite above was the owner's business, not the probe's)
		in2, _ := proto.NewInitiator(stranger.Key, key, secret, proto.InitPayload{TimestampMs: 20, Mode: proto.ModeMember})
		p.send(in2.Datagram())
		p.silent(5*time.Second, "member mode with an invite psk")

		// an Init of another version that does know the relay's key gets the one-datagram answer
		other := append([]byte(nil), in.Datagram()...)
		other[1] = 9
		mac1(key, other)
		p.send(other)
		r := p.replies()
		if len(r) != 1 || len(r[0].Payload) != proto.UpdateRequiredLen || r[0].Payload[0] != proto.TypeUpdateRequired {
			t.Fatalf("update required: %d datagram(s) %v", len(r), r)
		}
		p.silent(5*time.Second, "after the update-required answer")

		// nothing of this left state behind
		if info := g.r.Srv().RelayInfo(); info.Members != 1 || info.Waiting != 0 {
			t.Fatalf("state after the probes: %+v", info)
		}
		// and an invite still opens the waiting room for the right person
		d1 := relaytest.NewDevice(t)
		inv := g.invite(invOpts())
		if _, err := g.r.DialInvite(d1, inv); err != nil {
			t.Fatal(err)
		}
		g.waitWaiting(1)
	})
}

// A flood of Inits that pass mac1 (the attacker has the address) costs the relay
// no reply and bounded work; afterwards the relay still serves. The attacker is
// on the owner's address, so that the per-address limit is the one in play.
func TestHandshakeFloodStaysWithinLimits(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		p := newProbe(t, g, g.r.DeviceHost(g.owner.Device).IP())
		rng := rand.New(rand.NewSource(3))
		stranger := relaytest.NewDevice(t)
		sent := 0
		// 300 rounds of two Inits, one every 4 ms: 600 Inits in 1.2 s of virtual time
		for i := 0; i < 300; i++ {
			var psk [32]byte
			in, _ := proto.NewInitiator(stranger.Key, g.r.Addr.Key, psk, proto.InitPayload{TimestampMs: uint64(sent + 1), Mode: proto.ModeMember})
			p.send(in.Datagram())
			b := make([]byte, proto.InitLen)
			rng.Read(b)
			b[0], b[1] = proto.TypeInit, proto.Version
			mac1(g.r.Addr.Key, b)
			p.send(b)
			sent += 2
			time.Sleep(4 * time.Millisecond)
		}
		// The relay may say that it is busy (a cookie reply, never more than one small
		// datagram per Init it received), and nothing else.
		if n := p.onlyCookies(5*time.Second, "the flood"); n > sent {
			t.Fatalf("%d replies to %d Inits", n, sent)
		}
		// the per-address limit refills (5/s) and the owner can still connect
		time.Sleep(1500 * time.Millisecond)
		c := g.r.DialOwner(g.owner)
		waitAdmitted(t, c)
	})
}

func TestRelayAddressDoesNotLeakTheClaimCode(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		// the SQR1 address alone (relay key and addresses) is not enough to claim:
		// a claim needs the code (and after the claim nothing works at all).
		a := g.r.Addr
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
	})
}
