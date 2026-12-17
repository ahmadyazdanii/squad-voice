package e2e

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"
)

func TestRegistryRoundTrip(t *testing.T) {
	o, a, b := newTestDevice(t, 1), newTestDevice(t, 2), newTestDevice(t, 3)
	r := testRegistry(t, o, 4, a, b)
	signed, err := r.Sign(o.sign)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseSignedRegistry(signed, o.pub())
	if err != nil || got.Version != 4 || got.Room != testRoom || len(got.Entries) != 2 {
		t.Fatal(err)
	}
	e, ok := got.Find(a.kp.Public)
	if !ok || !e.Identity.Equal(a.pub()) || e.Flags&RegistryCanJoinWithoutOwner == 0 {
		t.Fatal("entry lookup")
	}
	if _, ok := got.Find([32]byte{9}); ok {
		t.Fatal("found a stranger")
	}
	// an empty registry is valid (owner removed everyone)
	es, _ := testRegistry(t, o, 5).Sign(o.sign)
	if r, err := ParseSignedRegistry(es, o.pub()); err != nil || len(r.Entries) != 0 {
		t.Fatal(err)
	}
	// full registry hits the bound exactly
	big := &Registry{Room: testRoom, Version: 1, Owner: o.pub()}
	for i := 0; i < MaxRegistryEntries; i++ {
		big.Entries = append(big.Entries, RegistryEntry{Identity: newTestDevice(t, byte(10+i)).pub(), Name: strings.Repeat("n", MaxNameBytes)})
	}
	sortRegistry(big)
	for i := 0; i < MaxEndedPassesInRegistry; i++ {
		big.Ended = append(big.Ended, PassID{byte(i), 1})
	}
	bs, err := big.Sign(o.sign)
	if err != nil || len(bs) != MaxSignedRegistry || MaxSignedRegistry != 6995 {
		t.Fatal(err, len(bs), MaxSignedRegistry)
	}
	// it still fits seven chunks of 1000 bytes and the pairwise plaintext limit
	if MaxSignedRegistry > 7*1000 || MaxSignedRegistry+1 > MaxPairPlain {
		t.Fatal("the largest registry does not fit the transports")
	}
	if _, err := ParseSignedRegistry(bs, o.pub()); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryRejects(t *testing.T) {
	o, a, b, evil := newTestDevice(t, 1), newTestDevice(t, 2), newTestDevice(t, 3), newTestDevice(t, 99)
	good := testRegistry(t, o, 4, a, b)
	signed, _ := good.Sign(o.sign)
	body, _ := good.marshalBody()

	forged := append(bytes.Clone(body), ed25519.Sign(evil.sign, signedInput(LabelRegistry, body))...)
	if _, err := ParseSignedRegistry(forged, o.pub()); !errors.Is(err, ErrBadSignature) {
		t.Fatal("forged:", err)
	}
	// a rules/roster/other-domain signature over the same bytes is no registry signature
	for _, label := range []string{LabelRules, LabelRoster, ""} {
		x := append(bytes.Clone(body), ed25519.Sign(o.sign, signedInput(label, body))...)
		if _, err := ParseSignedRegistry(x, o.pub()); !errors.Is(err, ErrBadSignature) {
			t.Fatalf("signature with domain %q accepted: %v", label, err)
		}
	}
	if _, err := ParseSignedRegistry(signed, evil.pub()); !errors.Is(err, ErrWrongOwner) {
		t.Fatal("other pinned owner accepted:", err)
	}
	for i := range signed {
		m := bytes.Clone(signed)
		m[i] ^= 1
		if _, err := ParseSignedRegistry(m, o.pub()); err == nil {
			t.Fatalf("bit flip at %d accepted", i)
		}
	}
	for _, m := range [][]byte{nil, signed[:len(signed)-1], append(bytes.Clone(signed), 0)} {
		if _, err := ParseSignedRegistry(m, o.pub()); err == nil {
			t.Fatal("bad length accepted")
		}
	}
	mk := func(f func(r *Registry)) *Registry {
		r := testRegistry(t, o, 4, a, b)
		f(r)
		return r
	}
	invalid := map[string]*Registry{
		"unsorted":         mk(func(r *Registry) { r.Entries[0], r.Entries[1] = r.Entries[1], r.Entries[0] }),
		"duplicate X25519": mk(func(r *Registry) { r.Entries[1].Identity.X25519 = r.Entries[0].Identity.X25519 }),
		"duplicate Ed25519": mk(func(r *Registry) {
			r.Entries[1].Identity.Ed25519 = r.Entries[0].Identity.Ed25519
		}),
		"bad name":     mk(func(r *Registry) { r.Entries[0].Name = "x‎y" }),
		"empty name":   mk(func(r *Registry) { r.Entries[0].Name = "" }),
		"zero X25519":  mk(func(r *Registry) { r.Entries[0].Identity.X25519 = [32]byte{} }),
		"too many":     mk(func(r *Registry) { r.Entries = append(r.Entries, make([]RegistryEntry, MaxRegistryEntries)...) }),
		"no owner key": mk(func(r *Registry) { r.Owner.Ed25519 = nil }),
	}
	for name, r := range invalid {
		if _, err := r.Sign(o.sign); err == nil {
			t.Errorf("%s: Sign accepted an invalid registry", name)
		}
	}
	// validly signed but unsorted: swap the two encoded entries
	e0 := registryHeaderLen
	e1 := e0 + registryEntryFixed + len(good.Entries[0].Name)
	sw := append(bytes.Clone(body[:e0]), body[e1:]...)
	sw = append(sw, body[e0:e1]...)
	sw = append(sw, ed25519.Sign(o.sign, signedInput(LabelRegistry, sw))...)
	if _, err := ParseSignedRegistry(sw, o.pub()); err == nil {
		t.Fatal("signed but unsorted registry accepted")
	}
	if _, err := good.Sign(evil.sign); err == nil {
		t.Fatal("signed with another key")
	}
}

func TestRegistryTrackerNoRollback(t *testing.T) {
	o, a, evil := newTestDevice(t, 1), newTestDevice(t, 2), newTestDevice(t, 99)
	tr := NewRegistryTracker(testRoom, o.pub())
	sign := func(v uint32, room RoomID, signer testDevice) []byte {
		r := testRegistry(t, signer, v, a)
		r.Room = room
		s, err := r.Sign(signer.sign)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if _, err := tr.Accept(sign(0, testRoom, o)); !errors.Is(err, ErrVersionStale) {
		t.Fatal("version 0:", err)
	}
	if r, err := tr.Accept(sign(5, testRoom, o)); err != nil || tr.Version() != 5 || tr.Current() != r {
		t.Fatal(err)
	}
	if _, err := tr.Accept(sign(5, testRoom, o)); !errors.Is(err, ErrVersionStale) {
		t.Fatal("same version:", err)
	}
	if _, err := tr.Accept(sign(4, testRoom, o)); !errors.Is(err, ErrVersionStale) {
		t.Fatal("rollback:", err)
	}
	if _, err := tr.Accept(sign(9, RoomID{7}, o)); !errors.Is(err, ErrWrongRoom) {
		t.Fatal("other room:", err)
	}
	if _, err := tr.Accept(sign(9, testRoom, evil)); err == nil {
		t.Fatal("other owner")
	}
	if tr.Version() != 5 {
		t.Fatal("rejected documents moved the version")
	}
	if _, err := tr.Accept(sign(6, testRoom, o)); err != nil {
		t.Fatal(err)
	}
	// a rules document is not a registry
	rs, _ := (&Rules{Room: testRoom, Version: 99, Owner: o.pub()}).Sign(o.sign)
	if _, err := tr.Accept(rs); err == nil {
		t.Fatal("rules accepted as a registry")
	}
}

func testRules(o testDevice, v uint32) *Rules {
	return &Rules{Room: testRoom, Version: v, Owner: o.pub(), Share: PolicyOwnerOnly, Music: PolicyNobody, VideoLimitKbps: 4000, Locked: true}
}

func TestRulesRoundTripAndRejects(t *testing.T) {
	o, evil := newTestDevice(t, 1), newTestDevice(t, 99)
	signed, err := testRules(o, 3).Sign(o.sign)
	if err != nil || len(signed) != SignedRulesLen {
		t.Fatal(err, len(signed))
	}
	got, err := ParseSignedRules(signed, o.pub())
	if err != nil || !(got.Share == PolicyOwnerOnly && got.Music == PolicyNobody && got.VideoLimitKbps == 4000 && got.Locked && got.Version == 3) {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	// defaults: auto limit, unlocked, everyone
	d := &Rules{Room: testRoom, Version: 1, Owner: o.pub()}
	ds, _ := d.Sign(o.sign)
	if g, err := ParseSignedRules(ds, o.pub()); err != nil || g.Locked || g.VideoLimitKbps != 0 || g.Share != PolicyEveryone {
		t.Fatal(err)
	}
	for i := range signed {
		m := bytes.Clone(signed)
		m[i] ^= 1
		if _, err := ParseSignedRules(m, o.pub()); err == nil {
			t.Fatalf("bit flip at %d accepted", i)
		}
	}
	for _, m := range [][]byte{nil, signed[:len(signed)-1], append(bytes.Clone(signed), 0)} {
		if _, err := ParseSignedRules(m, o.pub()); err == nil {
			t.Fatal("bad length accepted")
		}
	}
	if _, err := ParseSignedRules(signed, evil.pub()); !errors.Is(err, ErrWrongOwner) {
		t.Fatal("other owner:", err)
	}
	// invalid values cannot be signed, and signed invalid values cannot be parsed
	bad := testRules(o, 1)
	bad.Share = 3
	if _, err := bad.Sign(o.sign); err == nil {
		t.Fatal("policy 3 signed")
	}
	body, _ := testRules(o, 1).marshalBody()
	for name, mut := range map[string]func(b []byte){
		"lock=2":   func(b []byte) { b[83] = 2 },
		"policy=9": func(b []byte) { b[77] = 9 },
		"format=2": func(b []byte) { b[0] = 2 },
	} {
		m := bytes.Clone(body)
		mut(m)
		x := append(m, ed25519.Sign(o.sign, signedInput(LabelRules, m))...)
		if _, err := ParseSignedRules(x, o.pub()); err == nil {
			t.Errorf("%s: validly signed invalid rules accepted", name)
		}
	}
	// domain separation against the registry label
	x := append(bytes.Clone(body), ed25519.Sign(o.sign, signedInput(LabelRegistry, body))...)
	if _, err := ParseSignedRules(x, o.pub()); !errors.Is(err, ErrBadSignature) {
		t.Fatal("registry-domain signature accepted:", err)
	}
	if _, err := testRules(o, 1).Sign(evil.sign); err == nil {
		t.Fatal("signed with another key")
	}
}

func TestRulesTrackerNoRollback(t *testing.T) {
	o, evil := newTestDevice(t, 1), newTestDevice(t, 99)
	tr := NewRulesTracker(testRoom, o.pub())
	s := func(v uint32) []byte { b, _ := testRules(o, v).Sign(o.sign); return b }
	if _, err := tr.Accept(s(0)); !errors.Is(err, ErrVersionStale) {
		t.Fatal(err)
	}
	if r, err := tr.Accept(s(2)); err != nil || tr.Current() != r || tr.Version() != 2 {
		t.Fatal(err)
	}
	for _, v := range []uint32{2, 1} {
		if _, err := tr.Accept(s(v)); !errors.Is(err, ErrVersionStale) {
			t.Fatal("rollback to", v, err)
		}
	}
	other := testRules(o, 9)
	other.Room = RoomID{5}
	ob, _ := other.Sign(o.sign)
	if _, err := tr.Accept(ob); !errors.Is(err, ErrWrongRoom) {
		t.Fatal(err)
	}
	eb, _ := testRules(evil, 9).Sign(evil.sign)
	if _, err := tr.Accept(eb); err == nil {
		t.Fatal("other owner")
	}
	if _, err := tr.Accept(s(3)); err != nil {
		t.Fatal(err)
	}
}

func TestRelayMove(t *testing.T) {
	o, evil := newTestDevice(t, 1), newTestDevice(t, 99)
	addr := []byte("an SQR1 address in binary form")
	m := &RelayMove{Room: testRoom, Version: 2, Address: addr}
	signed, err := m.Sign(o.sign)
	if err != nil {
		t.Fatal(err)
	}
	if typ, _ := PairMessageType(signed); typ != MsgRelayMove {
		t.Fatal("type")
	}
	got, err := VerifyRelayMove(signed, testRoom, o.pub().Ed25519)
	if err != nil || got.Version != 2 || !bytes.Equal(got.Address, addr) || got.Room != testRoom {
		t.Fatal(err)
	}
	// every byte is covered: by structure, by the signature, or by the type check
	for i := range signed {
		x := bytes.Clone(signed)
		x[i] ^= 1
		if _, err := VerifyRelayMove(x, testRoom, o.pub().Ed25519); err == nil {
			t.Fatalf("bit flip at %d accepted", i)
		}
	}
	for n := 0; n < len(signed); n++ {
		if _, err := VerifyRelayMove(signed[:n], testRoom, o.pub().Ed25519); err == nil {
			t.Fatalf("truncation to %d accepted", n)
		}
	}
	if _, err := VerifyRelayMove(append(bytes.Clone(signed), 0), testRoom, o.pub().Ed25519); err == nil {
		t.Fatal("trailing byte")
	}
	if _, err := VerifyRelayMove(signed, testRoom, evil.pub().Ed25519); !errors.Is(err, ErrBadSignature) {
		t.Fatal("other owner:", err)
	}
	if _, err := VerifyRelayMove(signed, RoomID{4}, o.pub().Ed25519); !errors.Is(err, ErrWrongRoom) {
		t.Fatal("replay into another room:", err)
	}
	if _, err := VerifyRelayMove(signed, testRoom, nil); err == nil {
		t.Fatal("no owner key")
	}
	// domain separation: a registry-domain signature over the same part is refused
	part, _ := m.signedPart()
	x := append([]byte{MsgRelayMove}, part...)
	x = append(x, ed25519.Sign(o.sign, signedInput(LabelRegistry, part))...)
	if _, err := VerifyRelayMove(x, testRoom, o.pub().Ed25519); err == nil {
		t.Fatal("wrong-domain signature accepted")
	}
	// address bounds
	for _, a := range [][]byte{nil, make([]byte, MaxRelayAddress+1)} {
		if _, err := (&RelayMove{Room: testRoom, Version: 1, Address: a}).Sign(o.sign); err == nil {
			t.Fatal("bad address signed")
		}
	}
	if s, err := (&RelayMove{Room: testRoom, Version: 1, Address: make([]byte, MaxRelayAddress)}).Sign(o.sign); err != nil {
		t.Fatal(err)
	} else if _, err := VerifyRelayMove(s, testRoom, o.pub().Ed25519); err != nil {
		t.Fatal(err)
	}
	// tracker: newest version only
	tr := NewRelayMoveTracker(testRoom, o.pub().Ed25519)
	sg := func(v uint32) []byte {
		b, _ := (&RelayMove{Room: testRoom, Version: v, Address: addr}).Sign(o.sign)
		return b
	}
	if _, err := tr.Accept(sg(0)); !errors.Is(err, ErrVersionStale) {
		t.Fatal(err)
	}
	if _, err := tr.Accept(sg(3)); err != nil {
		t.Fatal(err)
	}
	for _, v := range []uint32{3, 2} {
		if _, err := tr.Accept(sg(v)); !errors.Is(err, ErrVersionStale) {
			t.Fatal("rollback", v)
		}
	}
	if _, err := tr.Accept(sg(4)); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryEndedPasses(t *testing.T) {
	o, a := newTestDevice(t, 1), newTestDevice(t, 2)
	r := testRegistry(t, o, 3, a)
	r.Ended = []PassID{{1}, {2}, {3}}
	signed, err := r.Sign(o.sign)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseSignedRegistry(signed, o.pub())
	if err != nil || len(got.Ended) != 3 || got.Ended[0] != (PassID{1}) || got.Ended[2] != (PassID{3}) {
		t.Fatal(err, got)
	}
	// a duplicate, too many, and a count that does not match the bytes are malformed
	for name, ended := range map[string][]PassID{"duplicate": {{1}, {1}}, "too many": make([]PassID, MaxEndedPassesInRegistry+1)} {
		for i := range ended {
			if name == "too many" {
				ended[i] = PassID{byte(i), 9}
			}
		}
		bad := testRegistry(t, o, 4, a)
		bad.Ended = ended
		if _, err := bad.Sign(o.sign); err == nil {
			t.Fatalf("%s: signed", name)
		}
	}
	body := signed[:len(signed)-ed25519.SignatureSize]
	for _, mut := range []func([]byte) []byte{
		func(b []byte) []byte { b[len(b)-8*3-1] = 4; return b },               // count too high for the bytes
		func(b []byte) []byte { b[len(b)-8*3-1] = 2; return b },               // count too low
		func(b []byte) []byte { return append(b, 0) },                         // trailing byte
		func(b []byte) []byte { copy(b[len(b)-8:], b[len(b)-16:]); return b }, // duplicate
	} {
		b := mut(bytes.Clone(body))
		forged := append(b, ed25519.Sign(o.sign, signedInput(LabelRegistry, b))...)
		if _, err := ParseSignedRegistry(forged, o.pub()); err == nil {
			t.Fatal("a malformed ended list was accepted")
		}
	}
}

func TestRegistryMinPass(t *testing.T) {
	o, a := newTestDevice(t, 1), newTestDevice(t, 2)
	r := testRegistry(t, o, 3, a)
	r.MinPass = 0x01020304
	r.Ended = []PassID{{7}}
	signed, err := r.Sign(o.sign)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseSignedRegistry(signed, o.pub())
	if err != nil || got.MinPass != 0x01020304 || len(got.Ended) != 1 {
		t.Fatal(err, got)
	}
	// it sits right before the ended count
	n := len(signed) - ed25519.SignatureSize
	if want := []byte{1, 2, 3, 4, 1}; !bytes.Equal(signed[n-8-len(want):n-8], want) {
		t.Fatalf("layout: % x", signed[n-8-len(want):n-8])
	}
	// a registry that is cut inside the number is malformed
	body := signed[:n]
	cut := bytes.Clone(body[:n-8-1-2])
	if _, err := ParseSignedRegistry(append(cut, ed25519.Sign(o.sign, signedInput(LabelRegistry, cut))...), o.pub()); err == nil {
		t.Fatal("a registry cut inside the minimum was accepted")
	}
	// EndsPass: below the minimum, or listed
	g := newTestDevice(t, 5)
	for _, c := range []struct {
		issue uint32
		id    PassID
		ends  bool
	}{{0x01020303, PassID{1}, true}, {0x01020304, PassID{1}, false}, {0x01020304, PassID{7}, true}, {0x7fffffff, PassID{8}, false}} {
		p := &GuestPass{Room: testRoom, ID: c.id, Issue: c.issue, Guest: g.pub(), Name: "G"}
		if got.EndsPass(p) != c.ends {
			t.Fatalf("issue %x id %v: ends = %v", c.issue, c.id, !c.ends)
		}
	}
}
