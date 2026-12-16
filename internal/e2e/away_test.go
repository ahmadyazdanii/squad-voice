package e2e

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

func TestAwayEpochSpace(t *testing.T) {
	if IsAwayEpoch(1) || IsAwayEpoch(AwayEpochBit-1) || !IsAwayEpoch(AwayEpoch(1)) || !IsAwayEpoch(AwayEpoch(MaxAwayCounter)) {
		t.Fatal("epoch spaces")
	}
	if AwayEpoch(1) <= AwayEpochBit-1 {
		t.Fatal("away epochs must order after every host epoch")
	}
}

// Within one space AddSwitch is Add; across spaces it replaces the current key
// whatever the numbers say, and the old key is kept for the grace period.
func TestKeyringAddSwitch(t *testing.T) {
	now := time.Unix(1000, 0)
	kr := NewKeyring(func() time.Time { return now })
	host, _ := NewSenderKey(ClassRoom, 7, 0)
	if err := kr.AddSwitch(3, host); err != nil {
		t.Fatal(err)
	}
	away, _ := NewSenderKey(ClassRoom, AwayEpoch(1), 0)
	if err := kr.AddSwitch(3, away); err != nil {
		t.Fatal(err)
	}
	// the host key stays readable for the grace period
	s := NewSealer(host)
	pkt, err := s.SealPacket(StreamVoice, []byte("h"), []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kr.OpenPacket(3, StreamVoice, 7, []byte("h"), pkt); err != nil {
		t.Fatal("old key not usable in its grace period:", err)
	}
	// back to the host space: the away key is replaced the same way
	host2, _ := NewSenderKey(ClassRoom, 9, 0)
	if err := kr.AddSwitch(3, host2); err != nil {
		t.Fatal(err)
	}
	// within the away space the order is enforced
	away2, _ := NewSenderKey(ClassRoom, AwayEpoch(3), 0)
	if err := kr.AddSwitch(3, away2); err != nil {
		t.Fatal(err)
	}
	away1b, _ := NewSenderKey(ClassRoom, AwayEpoch(2), 0)
	if err := kr.AddSwitch(3, away1b); !errors.Is(err, ErrStaleKey) {
		t.Fatalf("an older away key was accepted: %v", err)
	}
	// plain Add never crosses
	host3, _ := NewSenderKey(ClassRoom, 11, 0)
	if err := kr.Add(3, host3); !errors.Is(err, ErrStaleKey) {
		t.Fatalf("Add crossed the spaces: %v", err)
	}
	// the same name with another secret is a conflict, never a replacement
	dup := away2
	dup.Secret[0] ^= 1
	if err := kr.AddSwitch(3, dup); !errors.Is(err, ErrKeyConflict) {
		t.Fatalf("conflicting key: %v", err)
	}
	now = now.Add(KeyGrace + time.Second)
	if _, err := kr.OpenPacket(3, StreamVoice, 7, []byte("h"), pkt); err == nil {
		t.Fatal("old key still usable after the grace period")
	}
}

func TestRosterTrackerRefusesAwayEpochs(t *testing.T) {
	h := newTestDevice(t, 1)
	tr := NewRosterTracker(testRoom, h.pub())
	r := &Roster{Room: testRoom, Epoch: AwayEpoch(1), Host: h.pub(), Members: []Member{{UserID: 1, Identity: h.pub(), Name: "H"}}}
	b, err := r.Sign(h.sign)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Accept(b); err == nil {
		t.Fatal("a roster with an away epoch was accepted")
	}
	r.Epoch = 5
	b, _ = r.Sign(h.sign)
	if _, fresh, err := tr.AcceptOrCurrent(b); err != nil || !fresh {
		t.Fatal(err, fresh)
	}
	if got, fresh, err := tr.AcceptOrCurrent(b); err != nil || fresh || got.Epoch != 5 {
		t.Fatal("a repeat must be reported, not accepted again", err, fresh)
	}
	r.Epoch = 4
	b, _ = r.Sign(h.sign)
	if _, _, err := tr.AcceptOrCurrent(b); err == nil {
		t.Fatal("older roster accepted")
	}
}

func TestDocMessages(t *testing.T) {
	o, g := newTestDevice(t, 1), newTestDevice(t, 2)
	if r, ru, err := DecodeDocHave(MarshalDocHave(7, 9)); err != nil || r != 7 || ru != 9 {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{nil, {MsgDocHave}, make([]byte, 10), append([]byte{MsgDocHave}, make([]byte, 7)...)} {
		if _, _, err := DecodeDocHave(bad); err == nil {
			t.Fatalf("DocHave %x accepted", bad)
		}
	}
	reg := &Registry{Room: testRoom, Version: 2, Owner: o.pub(), Entries: []RegistryEntry{{Identity: g.pub(), Name: "Bob"}}}
	sr, _ := reg.Sign(o.sign)
	m, err := MarshalDocRegistry(sr)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := PeekRegistryVersion(sr); !ok || v != 2 {
		t.Fatal(v, ok)
	}
	if got, err := DecodeDocRegistry(m); err != nil || !bytes.Equal(got, sr) {
		t.Fatal(err)
	}
	if _, err := DecodeDocRegistry(append(m, 1)); err == nil {
		t.Fatal("registry with a trailing byte")
	}
	ru, _ := (&Rules{Room: testRoom, Version: 4, Owner: o.pub()}).Sign(o.sign)
	mr, err := MarshalDocRules(ru)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := PeekRulesVersion(ru); !ok || v != 4 {
		t.Fatal(v, ok)
	}
	if got, err := DecodeDocRules(mr); err != nil || !bytes.Equal(got, ru) {
		t.Fatal(err)
	}
	pass, _ := testPass(t, g).Sign(o.sign)
	mp, err := MarshalGuestPass(pass)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := DecodeGuestPass(mp); err != nil || !bytes.Equal(got, pass) {
		t.Fatal(err)
	}
	id := PassID{1, 2, 3}
	if got, err := DecodePassEnd(MarshalPassEnd(id)); err != nil || got != id {
		t.Fatal(err)
	}
	if _, err := DecodePassEnd(MarshalPassEnd(id)[:5]); err == nil {
		t.Fatal("short PassEnd")
	}
	// a document of one kind is not another kind
	if _, err := DecodeDocRules(mr[:len(mr)-1]); err == nil {
		t.Fatal("truncated rules")
	}
	if _, err := DecodeDocRegistry(mr); err == nil {
		t.Fatal("rules decoded as a registry")
	}
}

func FuzzDocMessages(f *testing.F) {
	o, g := newTestDevice(f, 1), newTestDevice(f, 2)
	pass, _ := testPass(f, g).Sign(o.sign)
	mp, _ := MarshalGuestPass(pass)
	f.Add(mp)
	f.Add(MarshalDocHave(1, 2))
	f.Add(MarshalPassEnd(PassID{1}))
	f.Fuzz(func(t *testing.T, b []byte) {
		DecodeDocHave(b)
		DecodeDocRegistry(b)
		DecodeDocRules(b)
		DecodeGuestPass(b)
		DecodePassEnd(b)
		PeekRegistryVersion(b)
		PeekRulesVersion(b)
	})
}
