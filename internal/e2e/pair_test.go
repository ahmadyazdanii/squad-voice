package e2e

import (
	"bytes"
	"errors"
	"testing"
)

// handshakePair runs a full handshake and returns (initiator, responder).
func handshakePair(t testing.TB, kind PairKind, room RoomID, ini, resp testDevice) (*PairChannel, *PairChannel) {
	t.Helper()
	i, err := NewPairInitiator(kind, room, ini.kp, resp.kp.Public)
	if err != nil {
		t.Fatal(err)
	}
	var rem *[32]byte
	if kind == PairKK {
		rem = &ini.kp.Public
	}
	r, err := NewPairResponder(kind, room, resp.kp, rem)
	if err != nil {
		t.Fatal(err)
	}
	m1, done, err := i.Handshake(nil)
	if err != nil || done {
		t.Fatal(err, done)
	}
	m2, done, err := r.Handshake(m1)
	if err != nil || !done {
		t.Fatal(err, done)
	}
	if _, done, err = i.Handshake(m2); err != nil || !done {
		t.Fatal(err, done)
	}
	return i, r
}

func TestPairHandshakeSizes(t *testing.T) {
	a, b := newTestDevice(t, 1), newTestDevice(t, 2)
	for kind, want := range map[PairKind]int{PairIK: ikMsg1Len, PairKK: kkMsg1Len} {
		i, _ := NewPairInitiator(kind, testRoom, a.kp, b.kp.Public)
		m1, _, err := i.Handshake(nil)
		if err != nil || len(m1) != want {
			t.Fatalf("kind %d: message 1 is %d bytes, want %d (%v)", kind, len(m1), want, err)
		}
	}
}

func TestPairRoundTrip(t *testing.T) {
	a, b := newTestDevice(t, 1), newTestDevice(t, 2)
	for _, kind := range []PairKind{PairIK, PairKK} {
		i, r := handshakePair(t, kind, testRoom, a, b)
		if !i.Done() || !r.Done() {
			t.Fatal("not done")
		}
		for n := 0; n < 3; n++ {
			msg := bytes.Repeat([]byte{byte(n)}, 100*n+1)
			c, err := i.Seal(msg)
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.Open(c)
			if err != nil || !bytes.Equal(got, msg) {
				t.Fatal("initiator -> responder", err)
			}
			c, _ = r.Seal(msg)
			got, err = i.Open(c)
			if err != nil || !bytes.Equal(got, msg) {
				t.Fatal("responder -> initiator", err)
			}
		}
		// empty and maximum messages
		for _, n := range []int{0, MaxPairPlain} {
			c, err := i.Seal(make([]byte, n))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := r.Open(c); err != nil || len(got) != n {
				t.Fatal(err)
			}
		}
		if _, err := i.Seal(make([]byte, MaxPairPlain+1)); !errors.Is(err, ErrTooLarge) {
			t.Fatal("oversize message sealed")
		}
		// a message sent one way does not open the other way
		c, _ := i.Seal([]byte("x"))
		if _, err := i.Open(c); err == nil {
			t.Fatal("own message opened by sender (reflection)")
		}
	}
}

func TestPairIKResponderLearnsInitiator(t *testing.T) {
	a, b := newTestDevice(t, 1), newTestDevice(t, 2)
	i, _ := NewPairInitiator(PairIK, testRoom, a.kp, b.kp.Public)
	r, _ := NewPairResponder(PairIK, testRoom, b.kp, nil)
	if _, ok := r.RemoteStatic(); ok {
		t.Fatal("remote known before handshake")
	}
	m1, _, _ := i.Handshake(nil)
	if _, _, err := r.Handshake(m1); err != nil {
		t.Fatal(err)
	}
	k, ok := r.RemoteStatic()
	if !ok || k != a.kp.Public {
		t.Fatal("responder did not learn the initiator key")
	}
	if k, ok := i.RemoteStatic(); !ok || k != b.kp.Public {
		t.Fatal("initiator lost the responder key")
	}
}

func TestPairWrongStaticKey(t *testing.T) {
	a, b, c := newTestDevice(t, 1), newTestDevice(t, 2), newTestDevice(t, 3)
	for _, kind := range []PairKind{PairIK, PairKK} {
		// The initiator believes it talks to b, but c answers.
		i, _ := NewPairInitiator(kind, testRoom, a.kp, b.kp.Public)
		var rem *[32]byte
		if kind == PairKK {
			rem = &a.kp.Public
		}
		r, _ := NewPairResponder(kind, testRoom, c.kp, rem)
		m1, _, _ := i.Handshake(nil)
		if _, _, err := r.Handshake(m1); err == nil {
			t.Fatalf("kind %d: responder with the wrong key accepted message 1", kind)
		}
		// A KK responder expecting someone else rejects the initiator.
		if kind == PairKK {
			i, _ := NewPairInitiator(kind, testRoom, a.kp, b.kp.Public)
			r, _ := NewPairResponder(kind, testRoom, b.kp, &c.kp.Public)
			m1, _, _ := i.Handshake(nil)
			if _, _, err := r.Handshake(m1); err == nil {
				t.Fatal("KK responder accepted an initiator it does not know")
			}
		}
	}
}

func TestPairOtherRoom(t *testing.T) {
	a, b := newTestDevice(t, 1), newTestDevice(t, 2)
	for _, kind := range []PairKind{PairIK, PairKK} {
		i, _ := NewPairInitiator(kind, testRoom, a.kp, b.kp.Public)
		var rem *[32]byte
		if kind == PairKK {
			rem = &a.kp.Public
		}
		r, _ := NewPairResponder(kind, RoomID{0xAA}, b.kp, rem)
		m1, _, _ := i.Handshake(nil)
		if _, _, err := r.Handshake(m1); err == nil {
			t.Fatalf("kind %d: handshake completed across rooms", kind)
		}
	}
}

func TestPairReplayAndTamper(t *testing.T) {
	a, b := newTestDevice(t, 1), newTestDevice(t, 2)
	i, r := handshakePair(t, PairIK, testRoom, a, b)
	m, _ := i.Seal([]byte("hello"))
	if _, err := r.Open(m); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Open(m); !errors.Is(err, ErrOpen) {
		t.Fatal("replayed pairwise message accepted")
	}
	// out of order delivery within the window works, once each
	m2, _ := i.Seal([]byte("two"))
	m3, _ := i.Seal([]byte("three"))
	if _, err := r.Open(m3); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Open(m2); err != nil {
		t.Fatal("reordered message refused:", err)
	}
	if _, err := r.Open(m2); err == nil {
		t.Fatal("replay after reorder accepted")
	}
	// too old: far behind the newest counter
	old, _ := i.Seal([]byte("old"))
	for n := 0; n < replayWindowSize+5; n++ {
		c, _ := i.Seal([]byte("x"))
		if n == replayWindowSize+4 {
			if _, err := r.Open(c); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := r.Open(old); err == nil {
		t.Fatal("too-old counter accepted")
	}
	// any bit flip fails, including in the counter, and a failure does not burn the counter
	good, _ := i.Seal([]byte("payload"))
	for k := range good {
		bad := bytes.Clone(good)
		bad[k] ^= 0x80
		if _, err := r.Open(bad); err == nil {
			t.Fatalf("tampered byte %d accepted", k)
		}
	}
	if _, err := r.Open(good); err != nil {
		t.Fatal("genuine message refused after tampered copies:", err)
	}
	// truncated / oversized
	for _, n := range []int{0, 1, 23} {
		if _, err := r.Open(good[:n]); err == nil {
			t.Fatal("short message accepted")
		}
	}
	if _, err := r.Open(make([]byte, MaxPairPlain+100)); err == nil {
		t.Fatal("oversize message accepted")
	}
}

func TestPairBeforeHandshake(t *testing.T) {
	a, b := newTestDevice(t, 1), newTestDevice(t, 2)
	i, _ := NewPairInitiator(PairIK, testRoom, a.kp, b.kp.Public)
	if _, err := i.Seal([]byte("x")); err == nil {
		t.Fatal("sealed before handshake")
	}
	if _, err := i.Open(make([]byte, 40)); err == nil {
		t.Fatal("opened before handshake")
	}
}

func TestPairHandshakeFailureIsFatal(t *testing.T) {
	a, b := newTestDevice(t, 1), newTestDevice(t, 2)
	r, _ := NewPairResponder(PairIK, testRoom, b.kp, nil)
	if _, _, err := r.Handshake(make([]byte, ikMsg1Len)); !errors.Is(err, ErrHandshake) {
		t.Fatal(err)
	}
	// even a genuine message afterwards is refused
	i, _ := NewPairInitiator(PairIK, testRoom, a.kp, b.kp.Public)
	m1, _, _ := i.Handshake(nil)
	if _, _, err := r.Handshake(m1); err == nil {
		t.Fatal("dead channel recovered")
	}
	// wrong lengths
	for _, n := range []int{0, 1, ikMsg1Len - 1, ikMsg1Len + 1} {
		r2, _ := NewPairResponder(PairIK, testRoom, b.kp, nil)
		if _, _, err := r2.Handshake(make([]byte, n)); err == nil {
			t.Fatalf("length %d accepted", n)
		}
	}
	// initiator: message 2 of the wrong size, or garbage
	i2, _ := NewPairInitiator(PairIK, testRoom, a.kp, b.kp.Public)
	i2.Handshake(nil)
	if _, _, err := i2.Handshake(make([]byte, msg2Len)); err == nil {
		t.Fatal("garbage message 2 accepted")
	}
	// calling in the wrong order
	i3, _ := NewPairInitiator(PairIK, testRoom, a.kp, b.kp.Public)
	if _, _, err := i3.Handshake([]byte{1}); err == nil {
		t.Fatal("initiator accepted input before sending message 1")
	}
}

func TestPairConstructorRules(t *testing.T) {
	a, b := newTestDevice(t, 1), newTestDevice(t, 2)
	if _, err := NewPairResponder(PairKK, testRoom, b.kp, nil); err == nil {
		t.Fatal("KK responder without peer key")
	}
	if _, err := NewPairResponder(PairIK, testRoom, b.kp, &a.kp.Public); err == nil {
		t.Fatal("IK responder with a preset peer key")
	}
	if _, err := NewPairInitiator(PairKind(9), testRoom, a.kp, b.kp.Public); err == nil {
		t.Fatal("unknown kind")
	}
}

func TestPairCounterExhaustion(t *testing.T) {
	a, b := newTestDevice(t, 1), newTestDevice(t, 2)
	i, _ := handshakePair(t, PairIK, testRoom, a, b)
	i.sendCtr = maxCounter - 1
	if _, err := i.Seal(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := i.Seal(nil); !errors.Is(err, ErrRekey) {
		t.Fatal("sealed past the counter limit")
	}
}
