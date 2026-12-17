package e2e

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"testing"
)

func testPass(t testing.TB, g testDevice) *GuestPass {
	t.Helper()
	return &GuestPass{Room: testRoom, ID: PassID{1, 2, 3, 4, 5, 6, 7, 8}, Issue: 3, Guest: g.pub(), Name: "Guest"}
}

func TestGuestPass(t *testing.T) {
	o, g, other, evil := newTestDevice(t, 1), newTestDevice(t, 2), newTestDevice(t, 3), newTestDevice(t, 99)
	signed, err := testPass(t, g).Sign(o.sign)
	if err != nil || len(signed) != MinSignedGuestPassLen-1+len("Guest") {
		t.Fatal(err, len(signed))
	}
	owner := o.pub().Ed25519
	p, err := VerifyGuestPass(signed, testRoom, owner)
	if err != nil || p.ID != (PassID{1, 2, 3, 4, 5, 6, 7, 8}) || !p.MatchesGuest(g.pub()) {
		t.Fatal(err)
	}
	if p.MatchesGuest(other.pub()) {
		t.Fatal("matches another identity")
	}
	// every bit flip, truncation and extension is refused
	for i := range signed {
		m := bytes.Clone(signed)
		m[i] ^= 1
		if _, err := VerifyGuestPass(m, testRoom, owner); err == nil {
			t.Fatalf("bit flip at %d accepted", i)
		}
	}
	for n := 0; n < len(signed); n++ {
		if _, err := VerifyGuestPass(signed[:n], testRoom, owner); err == nil {
			t.Fatalf("truncation to %d accepted", n)
		}
	}
	if _, err := VerifyGuestPass(append(bytes.Clone(signed), 0), testRoom, owner); err == nil {
		t.Fatal("trailing byte accepted")
	}
	if _, err := VerifyGuestPass(signed, RoomID{9}, owner); !errors.Is(err, ErrWrongRoom) {
		t.Fatal("other room:", err)
	}
	if _, err := VerifyGuestPass(signed, testRoom, evil.pub().Ed25519); !errors.Is(err, ErrBadSignature) {
		t.Fatal("other owner:", err)
	}
	if _, err := VerifyGuestPass(signed, testRoom, nil); err == nil {
		t.Fatal("no owner key")
	}
	// domain separation
	body := signed[:len(signed)-ed25519.SignatureSize]
	for _, label := range []string{LabelRegistry, LabelRules, LabelRoster, ""} {
		x := append(bytes.Clone(body), ed25519.Sign(o.sign, signedInput(label, body))...)
		if _, err := VerifyGuestPass(x, testRoom, owner); err == nil {
			t.Fatalf("signature with domain %q accepted", label)
		}
	}
	// a pass signed by a guest for themselves is no pass
	self, _ := testPass(t, g).Sign(g.sign)
	if _, err := VerifyGuestPass(self, testRoom, owner); err == nil {
		t.Fatal("self-signed pass accepted")
	}
	if _, err := (&GuestPass{Room: testRoom, Name: "x"}).Sign(o.sign); err == nil {
		t.Fatal("pass without guest identity signed")
	}
	// the name is part of what is signed, and must be a canonical name
	for _, name := range []string{"", " pad ", string(make([]byte, MaxNameBytes+1)), "bad\x00name"} {
		pp := testPass(t, g)
		pp.Name = name
		if _, err := pp.Sign(o.sign); err == nil {
			t.Fatalf("pass with name %q signed", name)
		}
	}
	if p.Name != "Guest" {
		t.Fatalf("name %q", p.Name)
	}
}

func TestPassSet(t *testing.T) {
	o, g, other := newTestDevice(t, 1), newTestDevice(t, 2), newTestDevice(t, 3)
	owner := o.pub().Ed25519
	signed, _ := testPass(t, g).Sign(o.sign)
	set := NewPassSet()
	p, err := set.Admit(signed, testRoom, owner, g.pub())
	if err != nil {
		t.Fatal(err)
	}
	// presented by another device: refused
	if _, err := set.Admit(signed, testRoom, owner, other.pub()); !errors.Is(err, ErrWrongGuest) {
		t.Fatal("other guest identity:", err)
	}
	// it still works for the guest until it ends (reconnect after a drop)
	if _, err := set.Admit(signed, testRoom, owner, g.pub()); err != nil {
		t.Fatal(err)
	}
	set.End(p.ID)
	set.End(p.ID) // idempotent
	if set.Len() != 1 || !set.Ended(p.ID) {
		t.Fatal("not recorded once")
	}
	if _, err := set.Admit(signed, testRoom, owner, g.pub()); !errors.Is(err, ErrPassEnded) {
		t.Fatal("ended pass admitted:", err)
	}
	// another pass for the same guest is a different pass
	p2 := testPass(t, g)
	p2.ID = PassID{9}
	s2, _ := p2.Sign(o.sign)
	if _, err := set.Admit(s2, testRoom, owner, g.pub()); err != nil {
		t.Fatal(err)
	}
}

func TestPassSetBound(t *testing.T) {
	set := NewPassSet()
	id := func(n int) PassID { return PassID{byte(n), byte(n >> 8), 1} }
	for n := 0; n < MaxEndedPasses+50; n++ {
		set.End(id(n))
	}
	if set.Len() != MaxEndedPasses {
		t.Fatal("size", set.Len())
	}
	if set.Ended(id(0)) || set.Ended(id(49)) {
		t.Fatal("oldest entries not evicted")
	}
	if !set.Ended(id(50)) || !set.Ended(id(MaxEndedPasses+49)) {
		t.Fatal("newest entries lost")
	}
}

// Passes carry an issue number; a minimum kills every lower one for good.
func TestGuestPassIssueNumberAndMinimum(t *testing.T) {
	o, g := newTestDevice(t, 1), newTestDevice(t, 2)
	owner := o.pub().Ed25519
	p := testPass(t, g)
	signed, err := p.Sign(o.sign)
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyGuestPass(signed, testRoom, owner)
	if err != nil || got.Issue != 3 {
		t.Fatalf("issue %d, %v", got.Issue, err)
	}
	// the number is signed: changing it breaks the signature
	for i := 17; i < 21; i++ {
		x := bytes.Clone(signed)
		x[i] ^= 1
		if _, err := VerifyGuestPass(x, testRoom, owner); err == nil {
			t.Fatal("a pass with another issue number verified")
		}
	}
	// there is no pass without a number
	p.Issue = 0
	if _, err := p.Sign(o.sign); err == nil {
		t.Fatal("a pass without an issue number was signed")
	}
	set := NewPassSet()
	if _, err := set.Admit(signed, testRoom, owner, g.pub()); err != nil {
		t.Fatal(err)
	}
	set.RaiseMin(3) // the pass itself is the lowest that lives
	if _, err := set.Admit(signed, testRoom, owner, g.pub()); err != nil {
		t.Fatal("a pass at the minimum is dead:", err)
	}
	set.RaiseMin(4)
	if _, err := set.Admit(signed, testRoom, owner, g.pub()); !errors.Is(err, ErrPassEnded) {
		t.Fatal("a pass below the minimum was admitted:", err)
	}
	set.RaiseMin(2) // never goes back
	if set.Min() != 4 {
		t.Fatalf("minimum went back to %d", set.Min())
	}
	if !set.Dead(got) || set.Ended(got.ID) {
		t.Fatal("dead by number, not by ID")
	}
}
