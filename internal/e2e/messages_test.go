package e2e

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestJoinRequest(t *testing.T) {
	a := newTestDevice(t, 1)
	j, err := NewJoinRequest(a.sign, a.kp.Public, "Alice")
	if err != nil {
		t.Fatal(err)
	}
	b, err := j.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeJoinRequest(b)
	if err != nil || got.Name != "Alice" || !got.Identity.Equal(a.pub()) {
		t.Fatal("round trip", err)
	}
	// every truncation, extension and bit flip is rejected (the binding and the
	// exact layout cover every byte except none: names are free text, so a
	// flip inside the name yields a different valid name; skip those)
	for n := 0; n < len(b); n++ {
		if _, err := DecodeJoinRequest(b[:n]); err == nil {
			t.Fatalf("truncation to %d accepted", n)
		}
	}
	if _, err := DecodeJoinRequest(append(bytes.Clone(b), 'x')); err == nil {
		t.Fatal("trailing byte accepted")
	}
	for k := 0; k < joinFixedLen-1; k++ {
		bad := bytes.Clone(b)
		bad[k] ^= 1
		if _, err := DecodeJoinRequest(bad); err == nil {
			t.Fatalf("flip at %d accepted", k)
		}
	}
	// a binding signed by another device's key
	other := newTestDevice(t, 2)
	forged := *j
	copy(forged.Binding[:], mustBind(t, other.sign, a.kp.Public))
	bb, _ := forged.Marshal()
	if _, err := DecodeJoinRequest(bb); err == nil {
		t.Fatal("binding of another device accepted")
	}
	// names
	for _, name := range []string{"", strings.Repeat("x", 33), "a‮b", "a\xff"} {
		j2 := *j
		j2.Name = name
		if _, err := j2.Marshal(); err == nil {
			t.Fatalf("name %q marshalled", name)
		}
	}
	if _, err := NewJoinRequest(nil, a.kp.Public, "x"); err == nil {
		t.Fatal("nil signing key")
	}
}

func TestRosterUpdateMessage(t *testing.T) {
	h, a := newTestDevice(t, 1), newTestDevice(t, 2)
	signed, _ := testRoster(t, h, 2, a).Sign(h.sign)
	m, err := MarshalRosterUpdate(signed)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeRosterUpdate(m)
	if err != nil || !bytes.Equal(got, signed) {
		t.Fatal(err)
	}
	if _, err := ParseSignedRoster(got, h.pub()); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{nil, {MsgRosterUpdate}, m[:len(m)-1], append(bytes.Clone(m), 0), append([]byte{9}, signed...)} {
		if _, err := DecodeRosterUpdate(bad); err == nil {
			t.Fatal("bad roster update accepted")
		}
	}
	if _, err := MarshalRosterUpdate(signed[:10]); err == nil {
		t.Fatal("marshalled junk")
	}
}

func TestSenderKeyMessage(t *testing.T) {
	k, _ := NewSenderKey(ClassRoom, 0x01020304, 9)
	b, err := MarshalSenderKey(6, k)
	if err != nil || len(b) != 40 {
		t.Fatal(err)
	}
	got, err := DecodeSenderKey(b, 6)
	if err != nil || got != k {
		t.Fatal("round trip", err)
	}
	if _, err := MarshalSenderKey(1, SenderKey{Class: ClassRoom}); err == nil {
		t.Fatal("zero key marshalled")
	}
	share, _ := NewSenderKey(ClassShare, 1, 1)
	if _, err := MarshalSenderKey(1, share); err == nil {
		t.Fatal("share key sent as a room key")
	}
	bad := bytes.Clone(b)
	bad[2] = byte(ClassShare)
	if _, err := DecodeSenderKey(bad, 6); err == nil {
		t.Fatal("share class accepted in SenderKey")
	}
	bad[2] = 0
	if _, err := DecodeSenderKey(bad, 6); err == nil {
		t.Fatal("class 0 accepted")
	}
	for _, n := range []int{0, 1, 39} {
		if _, err := DecodeSenderKey(b[:n], 6); err == nil {
			t.Fatal("short accepted")
		}
	}
	if _, err := DecodeSenderKey(append(bytes.Clone(b), 0), 6); err == nil {
		t.Fatal("long accepted")
	}
	zero := bytes.Clone(b)
	clear(zero[8:])
	if _, err := DecodeSenderKey(zero, 6); err == nil {
		t.Fatal("all-zero key accepted")
	}
}

func TestShareKeyMessage(t *testing.T) {
	k, _ := NewSenderKey(ClassShare, 5, 200)
	b, err := MarshalShareKey(17, k)
	if err != nil || len(b) != 39 {
		t.Fatal(err)
	}
	sharer, got, err := DecodeShareKey(b, 17)
	if err != nil || sharer != 17 || got != k {
		t.Fatal("round trip", err)
	}
	room, _ := NewSenderKey(ClassRoom, 1, 1)
	if _, err := MarshalShareKey(1, room); err == nil {
		t.Fatal("room key sent as a share key")
	}
	for _, n := range []int{0, 1, 38} {
		if _, _, err := DecodeShareKey(b[:n], 17); err == nil {
			t.Fatal("short accepted")
		}
	}
	bad := bytes.Clone(b)
	bad[0] = MsgSenderKey
	if _, _, err := DecodeShareKey(bad, 17); err == nil {
		t.Fatal("wrong type accepted")
	}
}

func TestWatchMessages(t *testing.T) {
	if s, err := DecodeWatchRequest(MarshalWatchRequest(7)); err != nil || s != 7 {
		t.Fatal(err)
	}
	if s, err := DecodeWatchStop(MarshalWatchStop(9)); err != nil || s != 9 {
		t.Fatal(err)
	}
	if _, err := DecodeWatchStop(MarshalWatchRequest(7)); err == nil {
		t.Fatal("type confusion")
	}
	for _, b := range [][]byte{nil, {MsgWatchRequest}, {MsgWatchRequest, 1, 2}} {
		if _, err := DecodeWatchRequest(b); err == nil {
			t.Fatal("bad length accepted")
		}
	}
	if typ, ok := PairMessageType(MarshalWatchStop(1)); !ok || typ != MsgWatchStop {
		t.Fatal("type")
	}
	if _, ok := PairMessageType(nil); ok {
		t.Fatal("type of empty")
	}
}

func mustBind(t *testing.T, sign []byte, x [32]byte) []byte {
	t.Helper()
	sig, err := Bind(sign, x)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

// A relay that swaps user IDs must only cause failures: a key message that
// names another sender than the channel's peer is refused.
func TestSenderKeyBoundToChannelPeer(t *testing.T) {
	k, _ := NewSenderKey(ClassRoom, 3, 1)
	msg, _ := MarshalSenderKey(4, k) // member 4 sends its key
	if got, err := DecodeSenderKey(msg, 4); err != nil || got != k {
		t.Fatal(err)
	}
	// the forwarder delivers it on the channel it labels as member 5
	if _, err := DecodeSenderKey(msg, 5); !errors.Is(err, ErrSenderMismatch) {
		t.Fatal("key accepted on another member's channel:", err)
	}
	// and rewriting the sender byte inside the message needs the channel key:
	// the pairwise AEAD rejects any modification.
	a, b := newTestDevice(t, 1), newTestDevice(t, 2)
	i, r := handshakePair(t, PairKK, testRoom, a, b)
	sealed, _ := i.Seal(msg)
	for pos := 0; pos < len(sealed); pos++ {
		bad := bytes.Clone(sealed)
		bad[pos] ^= 1
		if _, err := r.Open(bad); err == nil {
			t.Fatal("modified sealed key message opened")
		}
	}
	// end to end: with the peer at the wrong index the key never reaches the keyring
	ring := NewKeyring(newClock().now)
	plain, _ := r.Open(sealed)
	if sk, err := DecodeSenderKey(plain, 9); err == nil {
		ring.Add(9, sk, testPub)
	}
	if ring.Len() != 0 {
		t.Fatal("key stored under the wrong sender")
	}
	// share keys: same rule
	sh, _ := NewSenderKey(ClassShare, 1, 1)
	sm, _ := MarshalShareKey(4, sh)
	if _, _, err := DecodeShareKey(sm, 5); !errors.Is(err, ErrSenderMismatch) {
		t.Fatal("share key accepted from another member's channel:", err)
	}
}

func TestHostHelloBindsTheSigningKeyToTheDeviceKey(t *testing.T) {
	h, other := newTestDevice(t, 1), newTestDevice(t, 2)
	room := RoomID{1, 2, 3, 4, 5, 6, 7, 8}
	b, err := NewHostHello(h.sign, h.kp.Public, room)
	if err != nil {
		t.Fatal(err)
	}
	id, got, err := DecodeHostHello(b, h.kp.Public)
	if err != nil || got != room || !id.Equal(h.pub()) {
		t.Fatalf("%v %v %v", id, got, err)
	}
	// Against another device key the binding does not verify: someone who
	// signs a binding for the host's public device key with a key of their own
	// is accepted only if the channel they speak on is the host's.
	if _, _, err := DecodeHostHello(b, other.kp.Public); err == nil {
		t.Fatal("accepted for another device key")
	}
	// A binding by another signing key, naming the host's device key, verifies:
	// it is the Noise channel to the device key that makes it trustworthy.
	forged, _ := NewHostHello(other.sign, h.kp.Public, room)
	if id, _, err := DecodeHostHello(forged, h.kp.Public); err != nil || id.Equal(h.pub()) {
		t.Fatalf("test setup: %v", err)
	}
	// Strict sizes and an empty room.
	for _, n := range []int{0, 1, len(b) - 1, len(b) + 1} {
		if n > len(b) {
			if _, _, err := DecodeHostHello(append(bytes.Clone(b), 0), h.kp.Public); err == nil {
				t.Fatal("long hello accepted")
			}
			continue
		}
		if _, _, err := DecodeHostHello(b[:n], h.kp.Public); err == nil {
			t.Fatalf("short hello of %d accepted", n)
		}
	}
	if _, err := NewHostHello(h.sign, h.kp.Public, RoomID{}); err == nil {
		t.Fatal("empty room accepted")
	}
	bad := bytes.Clone(b)
	bad[70] ^= 1
	if _, _, err := DecodeHostHello(bad, h.kp.Public); err == nil {
		t.Fatal("bad binding accepted")
	}
	if DecodeHelloRequest(MarshalHelloRequest()) != nil || DecodeHelloRequest([]byte{9, 0}) == nil || DecodeHelloRequest(nil) == nil {
		t.Fatal("hello request")
	}
}
