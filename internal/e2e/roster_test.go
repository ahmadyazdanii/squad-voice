package e2e

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"
)

func TestBinding(t *testing.T) {
	a, b := newTestDevice(t, 1), newTestDevice(t, 2)
	sig, err := Bind(a.sign, a.kp.Public)
	if err != nil || len(sig) != BindingLen {
		t.Fatal(err)
	}
	if !VerifyBinding(a.pub(), sig) {
		t.Fatal("valid binding rejected")
	}
	// another device's X25519 key under a's Ed25519 key
	if VerifyBinding(PublicIdentity{X25519: b.kp.Public, Ed25519: a.pub().Ed25519}, sig) {
		t.Fatal("binding verified for a different X25519 key")
	}
	// a's X25519 key claimed by b's Ed25519 key
	if VerifyBinding(PublicIdentity{X25519: a.kp.Public, Ed25519: b.pub().Ed25519}, sig) {
		t.Fatal("binding verified for a different Ed25519 key")
	}
	// the binding is domain separated: a signature over the bare key is no binding
	raw := ed25519.Sign(a.sign, a.kp.Public[:])
	if VerifyBinding(a.pub(), raw) {
		t.Fatal("unlabelled signature accepted as binding")
	}
	for _, bad := range [][]byte{nil, sig[:63], append(bytes.Clone(sig), 0)} {
		if VerifyBinding(a.pub(), bad) {
			t.Fatal("bad length accepted")
		}
	}
	flip := bytes.Clone(sig)
	flip[10] ^= 1
	if VerifyBinding(a.pub(), flip) {
		t.Fatal("tampered binding accepted")
	}
	if VerifyBinding(PublicIdentity{X25519: a.kp.Public}, sig) {
		t.Fatal("missing Ed25519 key accepted")
	}
	if _, err := Bind(nil, a.kp.Public); err == nil {
		t.Fatal("Bind accepted a nil key")
	}
}

func TestSafetyCode(t *testing.T) {
	h, m := newTestDevice(t, 1), newTestDevice(t, 2)
	c := SafetyCode(h.pub(), m.pub())
	if len(c) != 9 || c[4] != '-' {
		t.Fatal("format", c)
	}
	if c != SafetyCode(h.pub(), m.pub()) {
		t.Fatal("not deterministic")
	}
	if c == SafetyCode(m.pub(), h.pub()) {
		t.Fatal("host and member roles not distinguished")
	}
	other := m.pub()
	other.X25519[0] ^= 1
	if c == SafetyCode(h.pub(), other) {
		t.Fatal("member X25519 key not covered")
	}
}

func TestRosterRoundTrip(t *testing.T) {
	h, a, b := newTestDevice(t, 1), newTestDevice(t, 2), newTestDevice(t, 3)
	r := testRoster(t, h, 7, a, b)
	signed, err := r.Sign(h.sign)
	if err != nil {
		t.Fatal(err)
	}
	if len(signed) > MaxSignedRosterLen {
		t.Fatal("exceeds bound")
	}
	got, err := ParseSignedRoster(signed, h.pub())
	if err != nil {
		t.Fatal(err)
	}
	if got.Epoch != 7 || got.Room != testRoom || len(got.Members) != 3 || got.Members[2].Name != "MemberB" ||
		!got.Members[1].Identity.Equal(a.pub()) {
		t.Fatalf("round trip mismatch: %+v", got)
	}
	// Largest roster fits the bound exactly.
	big := &Roster{Room: testRoom, Epoch: 1, Host: h.pub()}
	for i := 0; i < MaxMembers; i++ {
		d := newTestDevice(t, byte(10+i))
		big.Members = append(big.Members, Member{UserID: uint8(i * 7), Identity: d.pub(), Name: strings.Repeat("n", MaxNameBytes)})
	}
	bs, err := big.Sign(h.sign)
	if err != nil || len(bs) != MaxSignedRosterLen {
		t.Fatal(err, len(bs), MaxSignedRosterLen)
	}
	if _, err := ParseSignedRoster(bs, h.pub()); err != nil {
		t.Fatal(err)
	}
}

func TestRosterRejects(t *testing.T) {
	h, a, b, evil := newTestDevice(t, 1), newTestDevice(t, 2), newTestDevice(t, 3), newTestDevice(t, 99)
	good := testRoster(t, h, 5, a, b)
	signed, _ := good.Sign(h.sign)

	// bad signature: signed by someone else, or a flipped bit anywhere
	r2 := testRoster(t, h, 5, a, b)
	bad, err := (&Roster{Room: r2.Room, Epoch: r2.Epoch, Host: evil.pub(), Members: r2.Members}).Sign(evil.sign)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseSignedRoster(bad, h.pub()); !errors.Is(err, ErrRosterHost) {
		t.Fatal("roster naming another host accepted:", err)
	}
	// forged: evil body claims host h but is signed by evil
	body, _ := good.marshalBody()
	forged := append(bytes.Clone(body), ed25519.Sign(evil.sign, rosterSigInput(body))...)
	if _, err := ParseSignedRoster(forged, h.pub()); !errors.Is(err, ErrBadSignature) {
		t.Fatal("forged signature accepted:", err)
	}
	// unlabelled signature (no domain) is not accepted
	nolabel := append(bytes.Clone(body), ed25519.Sign(h.sign, body)...)
	if _, err := ParseSignedRoster(nolabel, h.pub()); !errors.Is(err, ErrBadSignature) {
		t.Fatal("signature without domain label accepted:", err)
	}
	for i := range signed {
		m := bytes.Clone(signed)
		m[i] ^= 0x01
		if _, err := ParseSignedRoster(m, h.pub()); err == nil {
			t.Fatalf("bit flip at byte %d accepted", i)
		}
	}
	// truncated and extended
	if _, err := ParseSignedRoster(signed[:len(signed)-1], h.pub()); err == nil {
		t.Fatal("truncated roster accepted")
	}
	if _, err := ParseSignedRoster(append(bytes.Clone(signed), 0), h.pub()); err == nil {
		t.Fatal("trailing byte accepted")
	}
	if _, err := ParseSignedRoster(nil, h.pub()); err == nil {
		t.Fatal("empty accepted")
	}

	// structural rules, checked on Sign (marshal validates) ...
	mk := func(f func(r *Roster)) *Roster {
		r := testRoster(t, h, 5, a, b)
		f(r)
		return r
	}
	invalid := map[string]*Roster{
		"duplicate user id":   mk(func(r *Roster) { r.Members[2].UserID = r.Members[1].UserID }),
		"unsorted":            mk(func(r *Roster) { r.Members[1], r.Members[2] = r.Members[2], r.Members[1] }),
		"duplicate X25519":    mk(func(r *Roster) { r.Members[2].Identity.X25519 = r.Members[1].Identity.X25519 }),
		"duplicate Ed25519":   mk(func(r *Roster) { r.Members[2].Identity.Ed25519 = r.Members[1].Identity.Ed25519 }),
		"empty name":          mk(func(r *Roster) { r.Members[1].Name = "" }),
		"long name":           mk(func(r *Roster) { r.Members[1].Name = strings.Repeat("x", MaxNameBytes+1) }),
		"unsanitised name":    mk(func(r *Roster) { r.Members[1].Name = "a‮b" }),
		"invalid utf8":        mk(func(r *Roster) { r.Members[1].Name = "a\xffb" }),
		"zero X25519":         mk(func(r *Roster) { r.Members[1].Identity.X25519 = [32]byte{} }),
		"short Ed25519":       mk(func(r *Roster) { r.Members[1].Identity.Ed25519 = r.Members[1].Identity.Ed25519[:31] }),
		"too many members":    mk(func(r *Roster) { r.Members = append(r.Members, make([]Member, MaxMembers)...) }),
		"missing host Ed key": mk(func(r *Roster) { r.Host.Ed25519 = nil }),
	}
	for name, r := range invalid {
		if _, err := r.Sign(h.sign); err == nil {
			t.Errorf("%s: Sign accepted an invalid roster", name)
		}
	}
	// ... and on decode: hand-build a validly signed but non-canonical body by
	// swapping two members in the encoded bytes (host signs whatever it likes).
	body, _ = good.marshalBody()
	m1 := rosterHeaderLen + 1 + 32 + 32 + 2 + 1 + len(good.Members[0].Name) // start of member 1
	m2 := m1 + rosterMemberFixed + len(good.Members[1].Name)
	swapped := append(bytes.Clone(body[:m1]), body[m2:]...)
	swapped = append(swapped, body[m1:m2]...)
	sw := append(bytes.Clone(swapped), ed25519.Sign(h.sign, rosterSigInput(swapped))...)
	if _, err := ParseSignedRoster(sw, h.pub()); err == nil {
		t.Fatal("validly signed but unsorted roster accepted")
	}
	// trailing garbage inside the signed body
	pad := append(bytes.Clone(body), 0)
	ps := append(bytes.Clone(pad), ed25519.Sign(h.sign, rosterSigInput(pad))...)
	if _, err := ParseSignedRoster(ps, h.pub()); err == nil {
		t.Fatal("signed body with trailing byte accepted")
	}
	// Sign refuses a key that is not the host's
	if _, err := good.Sign(evil.sign); err == nil {
		t.Fatal("signed with the wrong key")
	}
}

func TestRosterTracker(t *testing.T) {
	h, a, evil := newTestDevice(t, 1), newTestDevice(t, 2), newTestDevice(t, 99)
	tr := NewRosterTracker(testRoom, h.pub())
	sign := func(epoch uint32, room RoomID, signer testDevice) []byte {
		r := testRoster(t, h, epoch, a)
		r.Room = room
		r.Host = signer.pub()
		s, err := r.Sign(signer.sign)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if _, err := tr.Accept(sign(0, testRoom, h)); !errors.Is(err, ErrRosterStale) {
		t.Fatal("epoch 0 accepted:", err)
	}
	if r, err := tr.Accept(sign(3, testRoom, h)); err != nil || r.Epoch != 3 || tr.Epoch() != 3 || tr.Current() != r {
		t.Fatal(err)
	}
	if _, err := tr.Accept(sign(3, testRoom, h)); !errors.Is(err, ErrRosterStale) {
		t.Fatal("equal epoch accepted:", err)
	}
	if _, err := tr.Accept(sign(2, testRoom, h)); !errors.Is(err, ErrRosterStale) {
		t.Fatal("lower epoch accepted:", err)
	}
	if _, err := tr.Accept(sign(9, RoomID{9}, h)); !errors.Is(err, ErrRosterRoom) {
		t.Fatal("other room accepted:", err)
	}
	if _, err := tr.Accept(sign(9, testRoom, evil)); err == nil {
		t.Fatal("roster from another host accepted")
	}
	if tr.Epoch() != 3 {
		t.Fatal("rejected rosters changed the epoch")
	}
	if _, err := tr.Accept(sign(4, testRoom, h)); err != nil {
		t.Fatal(err)
	}
}
