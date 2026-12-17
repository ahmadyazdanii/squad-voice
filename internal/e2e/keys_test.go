package e2e

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"testing"
)

func roomKey(t testing.TB, epoch uint32, id uint8) SenderKey {
	t.Helper()
	k, err := NewSenderKey(ClassRoom, epoch, id)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestSealOpenRoundTrip(t *testing.T) {
	clk := newClock()
	k := roomKey(t, 4, 1)
	s := NewSealer(k, testSign)
	r := NewKeyring(clk.now)
	if err := r.Add(3, k, testPub); err != nil {
		t.Fatal(err)
	}
	hdr := []byte("routing header")
	for _, st := range []StreamType{StreamVoice, StreamMusic, StreamTrackData, StreamState} {
		for n := uint64(1); n <= 3; n++ {
			ctr, ct, ctSig, err := s.Seal(st, hdr, []byte("payload"))
			if err != nil || ctr != n {
				t.Fatal("counter", ctr, n, err)
			}
			pt, err := r.Open(3, st, 4, 1, ctr, hdr, ct, ctSig)
			if err != nil || string(pt) != "payload" {
				t.Fatal(err)
			}
		}
	}
	// packet helpers
	p, err := s.SealPacket(StreamVoice, hdr, []byte("hi"))
	if err != nil || len(p) != 2+SignedOverhead {
		t.Fatal(err, len(p))
	}
	if pt, err := r.OpenPacket(3, StreamVoice, 4, hdr, p); err != nil || string(pt) != "hi" {
		t.Fatal(err)
	}
	// empty plaintext
	p, _ = s.SealPacket(StreamState, nil, nil)
	if pt, err := r.OpenPacket(3, StreamState, 4, nil, p); err != nil || len(pt) != 0 {
		t.Fatal(err)
	}
}

func TestSealAttacks(t *testing.T) {
	clk := newClock()
	k := roomKey(t, 4, 1)
	s := NewSealer(k, testSign)
	r := NewKeyring(clk.now)
	r.Add(3, k, testPub)
	hdr := []byte("hdr")
	ctr, ct, ctSig, _ := s.Seal(StreamVoice, hdr, []byte("secret voice"))

	open := func(sender uint8, st StreamType, epoch uint32, id uint8, ctr uint64, h, c []byte) error {
		_, err := r.Open(sender, st, epoch, id, ctr, h, c, ctSig)
		return err
	}
	// each of these must fail, and none may burn the genuine counter
	if err := open(3, StreamVoice, 4, 1, ctr, []byte("hdR"), ct); !errors.Is(err, ErrOpen) {
		t.Fatal("tampered header (AAD) accepted:", err)
	}
	if err := open(3, StreamVoice, 4, 1, ctr, nil, ct); !errors.Is(err, ErrOpen) {
		t.Fatal("dropped header accepted")
	}
	for i := range ct {
		bad := bytes.Clone(ct)
		bad[i] ^= 1
		if err := open(3, StreamVoice, 4, 1, ctr, hdr, bad); !errors.Is(err, ErrOpen) {
			t.Fatal("tampered ciphertext accepted at", i)
		}
	}
	if err := open(3, StreamVoice, 4, 1, ctr+1, hdr, ct); !errors.Is(err, ErrOpen) {
		t.Fatal("wrong counter accepted")
	}
	if err := open(3, StreamMusic, 4, 1, ctr, hdr, ct); !errors.Is(err, ErrOpen) {
		t.Fatal("wrong stream type accepted:", err)
	}
	if err := open(9, StreamVoice, 4, 1, ctr, hdr, ct); !errors.Is(err, ErrNoKey) {
		t.Fatal("wrong sender accepted:", err)
	}
	if err := open(3, StreamVoice, 5, 1, ctr, hdr, ct); !errors.Is(err, ErrNoKey) {
		t.Fatal("wrong epoch accepted:", err)
	}
	if err := open(3, StreamVoice, 4, 2, ctr, hdr, ct); !errors.Is(err, ErrNoKey) {
		t.Fatal("wrong key ID accepted:", err)
	}
	if err := open(3, StreamShareVideo, 4, 1, ctr, hdr, ct); !errors.Is(err, ErrNoKey) {
		t.Fatal("share stream opened with a room key:", err)
	}
	if err := open(3, StreamType(0x7f), 4, 1, ctr, hdr, ct); !errors.Is(err, ErrStream) {
		t.Fatal("unknown stream accepted")
	}
	if err := open(3, StreamVoice, 4, 1, ctr, hdr, ct[:10]); err == nil {
		t.Fatal("short ciphertext accepted")
	}
	// a different key with the same identity (wrong key)
	other := k
	other.Secret[0] ^= 1
	r2 := NewKeyring(clk.now)
	r2.Add(3, other, testPub)
	if _, err := r2.Open(3, StreamVoice, 4, 1, ctr, hdr, ct, ctSig); !errors.Is(err, ErrOpen) {
		t.Fatal("opened with the wrong key")
	}
	// genuine packet still opens, exactly once
	if err := open(3, StreamVoice, 4, 1, ctr, hdr, ct); err != nil {
		t.Fatal("genuine packet refused after attacks:", err)
	}
	if err := open(3, StreamVoice, 4, 1, ctr, hdr, ct); !errors.Is(err, ErrOpen) {
		t.Fatal("replay accepted")
	}
}

func TestSealReplayWindow(t *testing.T) {
	k := roomKey(t, 1, 0)
	s := NewSealer(k, testSign)
	r := NewKeyring(newClock().now)
	r.Add(1, k, testPub)
	type pkt struct {
		ctr    uint64
		ct, sg []byte
	}
	var pk []pkt
	for i := 0; i < replayWindowSize+10; i++ {
		c, ct, ctSig, _ := s.Seal(StreamVoice, nil, []byte{byte(i)})
		pk = append(pk, pkt{c, ct, ctSig})
	}
	// newest first, then the rest in reverse (reordering within the window)
	last := pk[len(pk)-1]
	if _, err := r.Open(1, StreamVoice, 1, 0, last.ctr, nil, last.ct, last.sg); err != nil {
		t.Fatal(err)
	}
	for i := len(pk) - 2; i >= 0; i-- {
		_, err := r.Open(1, StreamVoice, 1, 0, pk[i].ctr, nil, pk[i].ct, pk[i].sg)
		tooOld := last.ctr-pk[i].ctr >= replayWindowSize
		if tooOld && err == nil {
			t.Fatalf("counter %d (too old) accepted", pk[i].ctr)
		}
		if !tooOld && err != nil {
			t.Fatalf("counter %d within window refused: %v", pk[i].ctr, err)
		}
	}
	// streams have independent windows and counters
	c, ct, ctSig, _ := s.Seal(StreamMusic, nil, []byte("m"))
	if c != 1 {
		t.Fatal("music counter is not independent")
	}
	if _, err := r.Open(1, StreamMusic, 1, 0, c, nil, ct, ctSig); err != nil {
		t.Fatal(err)
	}
}

func TestCounterExhaustion(t *testing.T) {
	k := roomKey(t, 1, 0)
	s := NewSealer(k, testSign)
	if _, _, _, err := s.Seal(StreamVoice, nil, nil); err != nil {
		t.Fatal(err)
	}
	s.subs[StreamVoice].ctr = maxCounter - 1
	if c, _, _, err := s.Seal(StreamVoice, nil, nil); err != nil || c != maxCounter {
		t.Fatal(err, c)
	}
	if _, _, _, err := s.Seal(StreamVoice, nil, nil); !errors.Is(err, ErrRekey) {
		t.Fatal("sealed past 2^48-1:", err)
	}
	// other streams are unaffected
	if _, _, _, err := s.Seal(StreamMusic, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestSealerRules(t *testing.T) {
	room := roomKey(t, 1, 0)
	share, _ := NewSenderKey(ClassShare, 1, 0)
	if _, _, _, err := NewSealer(room, testSign).Seal(StreamShareVideo, nil, nil); !errors.Is(err, ErrStream) {
		t.Fatal("room key sealed a share stream")
	}
	if _, _, _, err := NewSealer(share, testSign).Seal(StreamVoice, nil, nil); !errors.Is(err, ErrStream) {
		t.Fatal("share key sealed a room stream")
	}
	if _, _, _, err := NewSealer(room, testSign).Seal(StreamVoice, make([]byte, MaxHeader+1), nil); !errors.Is(err, ErrTooLarge) {
		t.Fatal("oversize header")
	}
	if _, _, _, err := NewSealer(room, testSign).Seal(StreamVoice, nil, make([]byte, MaxPlaintext+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatal("oversize plaintext")
	}
	s := NewSealer(room, testSign)
	s.Seal(StreamVoice, nil, nil)
	s.Wipe()
	if _, _, _, err := s.Seal(StreamVoice, nil, nil); err == nil {
		t.Fatal("wiped sealer still seals")
	}
	if _, err := NewSenderKey(Class(7), 1, 1); err == nil {
		t.Fatal("bad class")
	}
}

func TestShareKeysAreSeparate(t *testing.T) {
	clk := newClock()
	share, _ := NewSenderKey(ClassShare, 2, 0)
	s := NewSealer(share, testSign)
	r := NewKeyring(clk.now)
	if err := r.Add(5, share, testPub); err != nil {
		t.Fatal(err)
	}
	c, ct, ctSig, err := s.Seal(StreamShareVideo, []byte("h"), []byte("frame"))
	if err != nil {
		t.Fatal(err)
	}
	if pt, err := r.Open(5, StreamShareVideo, 2, 0, c, []byte("h"), ct, ctSig); err != nil || string(pt) != "frame" {
		t.Fatal(err)
	}
	// a room key and a share key of the same sender coexist
	room := roomKey(t, 2, 0)
	if err := r.Add(5, room, testPub); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Open(5, StreamShareAudio, 2, 0, 1, nil, make([]byte, 20), make([]byte, 64)); !errors.Is(err, ErrOpen) {
		t.Fatal(err)
	}
	// a non-watcher (no share key) cannot open
	empty := NewKeyring(clk.now)
	if _, err := empty.Open(5, StreamShareVideo, 2, 0, c, []byte("h"), ct, ctSig); !errors.Is(err, ErrNoKey) {
		t.Fatal("opened without a share key")
	}
	// stop watching: the share keys go, the room key stays
	r.RemoveShare(5)
	if _, err := r.Open(5, StreamShareVideo, 2, 0, c+1, []byte("h"), ct, ctSig); !errors.Is(err, ErrNoKey) {
		t.Fatal("share key survived RemoveShare")
	}
	if r.Len() != 1 {
		t.Fatal("RemoveShare removed the room key")
	}
}

func TestRemovedMemberAndGrace(t *testing.T) {
	clk := newClock()
	r := NewKeyring(clk.now)
	k1 := roomKey(t, 1, 0)
	s1 := NewSealer(k1, testSign)
	r.Add(2, k1, testPub)
	c1, ct1, ct1Sig, _ := s1.Seal(StreamVoice, nil, []byte("one"))

	// removal wipes at once, no grace
	r.RemoveSender(2)
	if _, err := r.Open(2, StreamVoice, 1, 0, c1, nil, ct1, ct1Sig); !errors.Is(err, ErrNoKey) {
		t.Fatal("removed member's key still opens:", err)
	}
	if r.Len() != 0 {
		t.Fatal("keys left")
	}

	// rekey: the old key survives exactly the grace period
	r.Add(2, k1, testPub)
	k2, _ := k1.Next(2)
	s2 := NewSealer(k2, testSign)
	if err := r.Add(2, k2, testPub); err != nil {
		t.Fatal(err)
	}
	c2, ct2, ct2Sig, _ := s2.Seal(StreamVoice, nil, []byte("two"))
	clk.advance(KeyGrace - 1)
	if _, err := r.Open(2, StreamVoice, 1, 0, c1, nil, ct1, ct1Sig); err != nil {
		t.Fatal("old key refused inside the grace period:", err)
	}
	if _, err := r.Open(2, StreamVoice, 2, 1, c2, nil, ct2, ct2Sig); err != nil {
		t.Fatal(err)
	}
	clk.advance(1)
	c1b, ct1b, ct1bSig, _ := s1.Seal(StreamVoice, nil, []byte("late"))
	if _, err := r.Open(2, StreamVoice, 1, 0, c1b, nil, ct1b, ct1bSig); !errors.Is(err, ErrNoKey) {
		t.Fatal("old-epoch key still opens after the grace period:", err)
	}
	if r.Len() != 1 {
		t.Fatal("expired key not dropped, len", r.Len())
	}
	// the current key never expires
	clk.advance(24 * 3600 * 1e9)
	c2b, ct2b, ct2bSig, _ := s2.Seal(StreamVoice, nil, []byte("later"))
	if _, err := r.Open(2, StreamVoice, 2, 1, c2b, nil, ct2b, ct2bSig); err != nil {
		t.Fatal(err)
	}
}

func TestKeyringAddRules(t *testing.T) {
	clk := newClock()
	r := NewKeyring(clk.now)
	k5 := roomKey(t, 5, 3)
	if err := r.Add(1, k5, testPub); err != nil {
		t.Fatal(err)
	}
	if err := r.Add(1, k5, testPub); err != nil {
		t.Fatal("exact repeat refused:", err)
	}
	conflict := k5
	conflict.Secret[5] ^= 1
	if err := r.Add(1, conflict, testPub); !errors.Is(err, ErrKeyConflict) {
		t.Fatal("conflicting key accepted:", err)
	}
	if err := r.Add(1, roomKey(t, 4, 9), testPub); !errors.Is(err, ErrStaleKey) {
		t.Fatal("older epoch accepted:", err)
	}
	if err := r.Add(1, roomKey(t, 5, 2), testPub); !errors.Is(err, ErrStaleKey) {
		t.Fatal("older key ID accepted:", err)
	}
	if err := r.Add(1, SenderKey{Class: ClassRoom, Epoch: 9}, testPub); err == nil {
		t.Fatal("zero key accepted")
	}
	if err := r.Add(1, SenderKey{Class: 0, Epoch: 9, Secret: [32]byte{1}}, testPub); err == nil {
		t.Fatal("bad class accepted")
	}
	// key IDs wrap: 255 -> 0 in the same epoch is newer
	r2 := NewKeyring(clk.now)
	if err := r2.Add(1, roomKey(t, 1, 255), testPub); err != nil {
		t.Fatal(err)
	}
	if err := r2.Add(1, roomKey(t, 1, 0), testPub); err != nil {
		t.Fatal("wrapped key ID refused:", err)
	}
	if err := r2.Add(1, roomKey(t, 1, 255), testPub); !errors.Is(err, ErrStaleKey) && !errors.Is(err, ErrKeyConflict) {
		t.Fatal("pre-wrap key accepted after the wrap:", err)
	}
	// senders are independent
	if err := r.Add(2, roomKey(t, 1, 0), testPub); err != nil {
		t.Fatal(err)
	}
}

func TestKeyringBounds(t *testing.T) {
	clk := newClock()
	r := NewKeyring(clk.now)
	// many rekeys in one instant: at most maxKeysPerStream entries per stream
	k := roomKey(t, 1, 0)
	r.Add(1, k, testPub)
	for i := 0; i < 20; i++ {
		k, _ = k.Next(uint32(2 + i))
		if err := r.Add(1, k, testPub); err != nil {
			t.Fatal(err)
		}
	}
	if r.Len() > maxKeysPerStream {
		t.Fatal("per-stream bound exceeded:", r.Len())
	}
	// the current key is always kept
	s := NewSealer(k, testSign)
	c, ct, ctSig, _ := s.Seal(StreamVoice, nil, []byte("x"))
	if _, err := r.Open(1, StreamVoice, k.Epoch, k.KeyID, c, nil, ct, ctSig); err != nil {
		t.Fatal(err)
	}
	// global bound: 256 senders x 3 epochs would be 768 keys
	g := NewKeyring(clk.now)
	full := false
	for epoch := uint32(1); epoch <= 3; epoch++ {
		for sender := 0; sender < 256; sender++ {
			if err := g.Add(uint8(sender), roomKey(t, epoch, 0), testPub); errors.Is(err, ErrKeyringFull) {
				full = true
			} else if err != nil {
				t.Fatal(err)
			}
		}
	}
	if !full || g.Len() > MaxKeyringEntries {
		t.Fatal("global bound not enforced:", g.Len())
	}
	g.Wipe()
	if g.Len() != 0 {
		t.Fatal("Wipe left keys")
	}
}

func TestPackSealed(t *testing.T) {
	ct := make([]byte, 40)
	p, err := PackSealed(7, 0x0102030405, ct)
	if err != nil {
		t.Fatal(err)
	}
	id, ctr, got, err := ParseSealed(p)
	if err != nil || id != 7 || ctr != 0x0102030405 || len(got) != 40 {
		t.Fatal(err)
	}
	if _, err := PackSealed(1, 0, ct); err == nil {
		t.Fatal("counter 0 packed")
	}
	if _, err := PackSealed(1, maxCounter+1, ct); err == nil {
		t.Fatal("counter > 2^48-1 packed")
	}
	if _, err := PackSealed(1, 1, ct[:15]); err == nil {
		t.Fatal("ciphertext shorter than a tag packed")
	}
	for _, n := range []int{0, 1, SealedOverhead - 1} {
		if _, _, _, err := ParseSealed(make([]byte, n)); err == nil {
			t.Fatal("short packet parsed")
		}
	}
	if _, _, _, err := ParseSealed(make([]byte, SealedOverhead+4)); err == nil {
		t.Fatal("counter 0 parsed")
	}
	if _, _, _, err := ParseSealed(make([]byte, 1+sealedCounterLen+MaxPlaintext+gcmTagLen+1)); err == nil {
		t.Fatal("oversize packet parsed")
	}
}

// Independent check of the subkey derivation: RFC 5869 HKDF-SHA256 written out
// with HMAC, against the crypto/hkdf based implementation.
func TestSubkeyMatchesRFC5869(t *testing.T) {
	k := SenderKey{Class: ClassRoom, Epoch: 0xA1B2C3D4, KeyID: 0x7E}
	for i := range k.Secret {
		k.Secret[i] = byte(i * 3)
	}
	got, err := subkey(&k, StreamMusic)
	if err != nil {
		t.Fatal(err)
	}
	info := append([]byte("squadvoice e2e v2 content"), byte(StreamMusic), 0xA1, 0xB2, 0xC3, 0xD4, 0x7E)
	ext := hmac.New(sha256.New, make([]byte, 32)) // salt = HashLen zero bytes when absent
	ext.Write(k.Secret[:])
	prk := ext.Sum(nil)
	exp := hmac.New(sha256.New, prk)
	exp.Write(info)
	exp.Write([]byte{1})
	if want := exp.Sum(nil); !bytes.Equal(got, want) {
		t.Fatalf("HKDF mismatch\n got %x\nwant %x", got, want)
	}
	// every input of the derivation matters
	seen := map[string]bool{string(got): true}
	vary := []func(k *SenderKey, s *StreamType){
		func(k *SenderKey, s *StreamType) { *s = StreamVoice },
		func(k *SenderKey, s *StreamType) { k.Epoch++ },
		func(k *SenderKey, s *StreamType) { k.KeyID++ },
		func(k *SenderKey, s *StreamType) { k.Secret[0]++ },
	}
	for _, f := range vary {
		kk, ss := k, StreamMusic
		f(&kk, &ss)
		d, _ := subkey(&kk, ss)
		if seen[string(d)] {
			t.Fatal("subkey did not change with an input")
		}
		seen[string(d)] = true
	}
}

// A member who holds Ann's sender key can seal packets, but not sign them as
// Ann: the packet is refused, and it does not move the replay window, so Ann's
// real packet with the same counter still opens.
func TestForgedSignatureRefused(t *testing.T) {
	ann := newTestDevice(t, 1)
	mallory := newTestDevice(t, 2)
	k := roomKey(t, 4, 1)
	annS := NewSealer(k, ann.sign)
	forger := NewSealer(k, mallory.sign) // holds Ann's sender key, signs as itself
	r := NewKeyring(newClock().now)
	if err := r.Add(3, k, ann.pub().Ed25519); err != nil {
		t.Fatal(err)
	}
	hdr := []byte("hdr")
	for _, st := range []StreamType{StreamVoice, StreamMusic, StreamTrackData, StreamState} {
		forged, err := forger.SealPacket(st, hdr, []byte("fake"))
		if err != nil {
			t.Fatal(err)
		}
		genuine, err := annS.SealPacket(st, hdr, []byte("real")) // same counter (1) as the forgery
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.OpenPacket(3, st, 4, hdr, forged); !errors.Is(err, ErrOpen) {
			t.Fatalf("stream %d: packet signed by another device opened: %v", st, err)
		}
		if pt, err := r.OpenPacket(3, st, 4, hdr, genuine); err != nil || string(pt) != "real" {
			t.Fatalf("stream %d: genuine packet refused after the forgery: %v", st, err)
		}
		if _, err := r.OpenPacket(3, st, 4, hdr, genuine); !errors.Is(err, ErrOpen) {
			t.Fatalf("stream %d: replay accepted", st)
		}
	}
	// A forgery with a far higher counter must not move the window either: the
	// genuine low counters still open afterwards.
	for i := 0; i < 5; i++ {
		forger.Seal(StreamVoice, hdr, nil)
	}
	far, _ := forger.SealPacket(StreamVoice, hdr, []byte("far"))
	if _, err := r.OpenPacket(3, StreamVoice, 4, hdr, far); !errors.Is(err, ErrOpen) {
		t.Fatal("forged packet with a high counter opened")
	}
	if _, err := annS.SealPacket(StreamVoice, hdr, nil); err != nil {
		t.Fatal(err)
	}
	next, _ := annS.SealPacket(StreamVoice, hdr, []byte("n"))
	if _, err := r.OpenPacket(3, StreamVoice, 4, hdr, next); err != nil {
		t.Fatal("window moved by a forged packet:", err)
	}
	// the signing key must be a real key
	if err := r.Add(4, roomKey(t, 1, 0), nil); !errors.Is(err, ErrBadSigner) {
		t.Fatal("empty signer key accepted:", err)
	}
	if _, err := NewSealer(k, nil).SealPacket(StreamVoice, hdr, nil); !errors.Is(err, ErrBadSigner) {
		t.Fatal("sealer without a signing key sealed:", err)
	}
	// the same sender key from another device is a conflict, not a second signer
	if err := r.Add(3, k, mallory.pub().Ed25519); !errors.Is(err, ErrKeyConflict) {
		t.Fatal("same key under another signer accepted:", err)
	}
}

// Every byte of the header, the sealed part and the signature is covered.
func TestSignedPacketTamper(t *testing.T) {
	k := roomKey(t, 4, 1)
	s := NewSealer(k, testSign)
	hdr := []byte("routing header")
	pkt, err := s.SealPacket(StreamVoice, hdr, []byte("voice bytes"))
	if err != nil {
		t.Fatal(err)
	}
	fresh := func() *Keyring {
		r := NewKeyring(newClock().now)
		r.Add(3, k, testPub)
		return r
	}
	for i := range pkt {
		bad := bytes.Clone(pkt)
		bad[i] ^= 0x80
		_, err := fresh().OpenPacket(3, StreamVoice, 4, hdr, bad)
		// a changed key ID byte is an unknown key; everything else fails to open
		if err == nil || (!errors.Is(err, ErrOpen) && !(i == 0 && errors.Is(err, ErrNoKey))) {
			t.Fatalf("byte %d of the packet: %v", i, err)
		}
	}
	for i := range hdr {
		bad := bytes.Clone(hdr)
		bad[i] ^= 1
		if _, err := fresh().OpenPacket(3, StreamVoice, 4, bad, pkt); !errors.Is(err, ErrOpen) {
			t.Fatalf("byte %d of the header: %v", i, err)
		}
	}
	// cut-off and unsigned packets
	for _, n := range []int{0, SealedOverhead, SignedOverhead - 1, len(pkt) - 1} {
		if _, err := fresh().OpenPacket(3, StreamVoice, 4, hdr, pkt[:n]); !errors.Is(err, ErrOpen) {
			t.Fatalf("packet cut to %d bytes: %v", n, err)
		}
	}
	// the unsigned form (what v2 builds before this change sent) is refused
	if _, err := fresh().OpenPacket(3, StreamVoice, 4, hdr, pkt[:len(pkt)-SignatureLen]); !errors.Is(err, ErrOpen) {
		t.Fatal("unsigned packet opened")
	}
	// the signature is bound to the stream type: the same bytes as another stream
	if _, err := fresh().OpenPacket(3, StreamMusic, 4, hdr, pkt); !errors.Is(err, ErrOpen) {
		t.Fatal("packet opened as another stream type")
	}
	// the correct packet opens
	if pt, err := fresh().OpenPacket(3, StreamVoice, 4, hdr, pkt); err != nil || string(pt) != "voice bytes" {
		t.Fatal(err)
	}
}

func TestSplitSigned(t *testing.T) {
	b := make([]byte, SignedOverhead+5)
	sealed, sig, err := SplitSigned(b)
	if err != nil || len(sealed) != SealedOverhead+5 || len(sig) != SignatureLen {
		t.Fatal(err, len(sealed), len(sig))
	}
	if _, _, err := SplitSigned(b[:SignedOverhead-1]); err == nil {
		t.Fatal("short packet split")
	}
	if _, _, err := SplitSigned(make([]byte, 1+sealedCounterLen+MaxPlaintext+gcmTagLen+SignatureLen+1)); err == nil {
		t.Fatal("oversize packet split")
	}
}
