package e2e

import (
	"bytes"
	"crypto/ed25519"
	"sort"
	"testing"
	"time"

	"squadvoice/internal/proto"
)

// testDevice is a deterministic device made from a one-byte seed.
type testDevice struct {
	kp   proto.Keypair
	sign ed25519.PrivateKey
}

func newTestDevice(t testing.TB, n byte) testDevice {
	t.Helper()
	var priv [32]byte
	for i := range priv {
		priv[i] = n + byte(i)
	}
	kp, err := proto.KeypairFromPrivate(priv)
	if err != nil {
		t.Fatal(err)
	}
	seed := bytes.Repeat([]byte{n}, 32)
	return testDevice{kp: kp, sign: ed25519.NewKeyFromSeed(seed)}
}

func (d testDevice) pub() PublicIdentity {
	return PublicIdentity{X25519: d.kp.Public, Ed25519: d.sign.Public().(ed25519.PublicKey)}
}

// fakeClock is an injectable clock.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *fakeClock                   { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }

var testRoom = RoomID{1, 2, 3, 4, 5, 6, 7, 8}

func testRoster(t testing.TB, host testDevice, epoch uint32, others ...testDevice) *Roster {
	t.Helper()
	r := &Roster{Room: testRoom, Epoch: epoch, Host: host.pub()}
	r.Members = append(r.Members, Member{UserID: 0, Identity: host.pub(), Name: "Host", Flags: 1})
	for i, d := range others {
		r.Members = append(r.Members, Member{UserID: uint8(i + 1), Identity: d.pub(), Name: "Member" + string(rune('A'+i)), Flags: uint16(i)})
	}
	return r
}

func testRegistry(t testing.TB, owner testDevice, version uint32, members ...testDevice) *Registry {
	t.Helper()
	r := &Registry{Room: testRoom, Version: version, Owner: owner.pub()}
	for i, d := range members {
		r.Entries = append(r.Entries, RegistryEntry{Identity: d.pub(), Name: "Reg" + string(rune('A'+i)), Flags: RegistryCanJoinWithoutOwner})
	}
	sortRegistry(r)
	return r
}

// sortRegistry puts entries into the canonical (ascending X25519) order.
func sortRegistry(r *Registry) {
	sort.Slice(r.Entries, func(i, j int) bool {
		return bytes.Compare(r.Entries[i].Identity.X25519[:], r.Entries[j].Identity.X25519[:]) < 0
	})
}

// testSign is the device signing key the content tests seal with, and testPub
// the key the keyring is told to verify with.
var (
	testSign = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x5A}, 32))
	testPub  = testSign.Public().(ed25519.PublicKey)
)
