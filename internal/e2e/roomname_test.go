package e2e

import (
	"bytes"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"squadvoice/internal/proto"
)

func signedName(t testing.TB, owner testDevice, room RoomID, version uint32, name string) []byte {
	t.Helper()
	b, err := (&RoomName{Room: room, Version: version, Owner: owner.pub(), Name: name}).Sign(owner.sign)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// forgedName signs any bytes as a name, as a broken or hostile owner could.
func forgedName(owner testDevice, name []byte) []byte {
	b := []byte{roomNameFormat}
	b = append(b, testRoom[:]...)
	b = binary.BigEndian.AppendUint32(b, 1)
	id := owner.pub()
	b = append(b, id.X25519[:]...)
	b = append(b, id.Ed25519...)
	b = append(append(b, byte(len(name))), name...)
	return append(b, ed25519.Sign(owner.sign, signedInput(LabelRoomName, b))...)
}

func TestRoomNameRoundTrip(t *testing.T) {
	o := newTestDevice(t, 1)
	for _, name := range []string{"A", "Games", "بازی شب", strings.Repeat("x", MaxNameBytes)} {
		b := signedName(t, o, testRoom, 7, name)
		n, err := ParseSignedRoomName(b, o.pub())
		if err != nil || n.Name != name || n.Version != 7 || n.Room != testRoom {
			t.Fatalf("%q: %+v %v", name, n, err)
		}
		if v, ok := PeekRoomNameVersion(b); !ok || v != 7 {
			t.Fatal("peek")
		}
		msg, err := MarshalDocName(b)
		if err != nil || msg[0] != MsgDocName || len(msg) > MaxSignedRoomName+1 {
			t.Fatal(err)
		}
		if got, err := DecodeDocName(msg); err != nil || !bytes.Equal(got, b) {
			t.Fatal(err)
		}
	}
	if v, err := DecodeNameHave(MarshalNameHave(0x01020304)); err != nil || v != 0x01020304 {
		t.Fatal(v, err)
	}
}

func TestRoomNameRejects(t *testing.T) {
	o, other := newTestDevice(t, 1), newTestDevice(t, 2)
	bad := []string{"", strings.Repeat("x", MaxNameBytes+1), "a\x00b", "a\nb", "a\x1bb", " a", "a ", "a  b", "a\u202eb", "a\xffb"}
	for _, name := range bad {
		if _, err := (&RoomName{Room: testRoom, Version: 1, Owner: o.pub(), Name: name}).Sign(o.sign); err == nil {
			t.Errorf("signed %q", name)
		}
		if _, err := ParseSignedRoomName(forgedName(o, []byte(name)), o.pub()); !errors.Is(err, ErrMalformed) {
			t.Errorf("accepted %q: %v", name, err)
		}
	}
	good := signedName(t, o, testRoom, 3, "Games")
	if _, err := ParseSignedRoomName(forgedName(o, []byte("Games")), o.pub()); err != nil {
		t.Fatal("the forging helper is wrong:", err)
	}
	if _, err := (&RoomName{Room: testRoom, Version: 1, Owner: o.pub(), Name: "x"}).Sign(other.sign); err == nil {
		t.Error("signed with another key")
	}
	version2 := bytes.Clone(good)
	version2[0] = 2
	for what, b := range map[string][]byte{
		"empty": {}, "short": good[:len(good)-1], "trailing": append(bytes.Clone(good), 0), "unknown format": version2,
		"over long": bytes.Repeat([]byte{1}, MaxSignedRoomName+1),
	} {
		if _, err := ParseSignedRoomName(b, o.pub()); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", what, err)
		}
		if _, err := MarshalDocName(b); err == nil {
			t.Errorf("%s: wrapped", what)
		}
		if _, err := DecodeDocName(append([]byte{MsgDocName}, b...)); err == nil {
			t.Errorf("%s: decoded", what)
		}
	}
	for i := range good {
		b := bytes.Clone(good)
		b[i] ^= 1
		if _, err := NewRoomNameTracker(testRoom, o.pub()).Accept(b); err == nil {
			t.Fatalf("byte %d changed and accepted", i)
		}
	}
	if _, err := ParseSignedRoomName(good, other.pub()); !errors.Is(err, ErrWrongOwner) {
		t.Error(err)
	}
	// Signed by another key that claims to be the owner.
	claimed := &RoomName{Room: testRoom, Version: 3, Owner: other.pub(), Name: "Games"}
	b, _ := claimed.Sign(other.sign)
	if _, err := NewRoomNameTracker(testRoom, o.pub()).Accept(b); !errors.Is(err, ErrWrongOwner) {
		t.Error(err)
	}
	// The same bytes under another document's label.
	body := good[:len(good)-64]
	if _, err := ParseSignedRoomName(append(bytes.Clone(body), ed25519.Sign(o.sign, signedInput(LabelRules, body))...), o.pub()); !errors.Is(err, ErrBadSignature) {
		t.Error("another label:", err)
	}
}

func TestRoomNameTrackerNeverGoesBack(t *testing.T) {
	o := newTestDevice(t, 1)
	tr := NewRoomNameTracker(testRoom, o.pub())
	if _, err := tr.Accept(signedName(t, o, testRoom, 0, "zero")); !errors.Is(err, ErrVersionStale) {
		t.Fatal(err)
	}
	if _, err := tr.Accept(signedName(t, o, testRoom, 5, "five")); err != nil {
		t.Fatal(err)
	}
	for _, v := range []uint32{4, 5} {
		if _, err := tr.Accept(signedName(t, o, testRoom, v, "old")); !errors.Is(err, ErrVersionStale) {
			t.Fatal(v, err)
		}
	}
	if _, err := tr.Accept(signedName(t, o, RoomID{9}, 6, "other room")); !errors.Is(err, ErrWrongRoom) {
		t.Fatal(err)
	}
	if tr.Current().Name != "five" || tr.Version() != 5 {
		t.Fatal(tr.Current())
	}
}

// FuzzRoomName: a signed name that parses has the one canonical encoding, a
// name that may be shown, and no other form is taken.
func FuzzRoomName(f *testing.F) {
	o := newTestDevice(f, 1)
	signed := signedName(f, o, testRoom, 3, "Games")
	f.Add(signed)
	f.Add(signed[:len(signed)-1])
	f.Add(append(bytes.Clone(signed), 0))
	f.Add([]byte{})
	f.Add(signedName(f, o, testRoom, 1, strings.Repeat("y", MaxNameBytes)))
	f.Add(forgedName(o, []byte("a\x00b")))
	f.Add(bytes.Repeat([]byte{0xff}, MaxSignedRoomName+1))
	f.Add(MarshalNameHave(1))
	f.Fuzz(func(t *testing.T, b []byte) {
		if n, body, _, err := parseSignedRoomNameStructure(b); err == nil {
			re, err := n.marshalBody()
			if err != nil || !bytes.Equal(re, body) || len(n.Name) > MaxNameBytes || n.Name == "" || proto.SanitizeText(n.Name, MaxNameBytes) != n.Name {
				t.Fatal("accepted a non-canonical name")
			}
		}
		if _, err := ParseSignedRoomName(b, o.pub()); err == nil {
			if _, err := DecodeDocName(append([]byte{MsgDocName}, b...)); err != nil {
				t.Fatal("parsed but not decoded")
			}
		}
		NewRoomNameTracker(testRoom, o.pub()).Accept(b)
		DecodeDocName(b)
		DecodeNameHave(b)
		PeekRoomNameVersion(b)
	})
}
