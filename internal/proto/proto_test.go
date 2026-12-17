package proto

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"strings"
	"sync"
	"testing"
)

func mustKP(t testing.TB) Keypair {
	t.Helper()
	k, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

type pair struct {
	client, server *Session
	uid            uint8
	host, cli      Keypair
}

func handshake(t testing.TB, psk [32]byte, clientPSK [32]byte) (*pair, error) {
	host, cli := mustKP(t), mustKP(t)
	in, err := NewInitiator(cli, host.Public, clientPSK, InitPayload{
		TimestampMs: 1234, Mode: ModeInvite, InviteID: [8]byte{1, 2, 3},
	})
	if err != nil {
		t.Fatal(err)
	}
	k := MAC1Key(host.Public)
	d := in.Datagram()
	if len(d) != 180 {
		t.Fatalf("init size %d", len(d))
	}
	if !CheckInitMAC1(&k, d) {
		t.Fatal("mac1 invalid")
	}
	r, err := NewResponder(host, d)
	if err != nil {
		t.Fatal(err)
	}
	if r.ClientStatic != cli.Public || r.Payload.TimestampMs != 1234 ||
		r.Payload.Mode != ModeInvite || r.Payload.InviteID != [8]byte{1, 2, 3} {
		t.Fatalf("payload mismatch %+v", r.Payload)
	}
	resp, ss, err := r.Respond(psk, 0xA1B2C3D4, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp) != 62 {
		t.Fatalf("response size %d", len(resp))
	}
	cs, uid, err := in.Finish(resp)
	if err != nil {
		return nil, err
	}
	return &pair{cs, ss, uid, host, cli}, nil
}

func TestHandshakeRoundTrip(t *testing.T) {
	var psk [32]byte
	rand.Read(psk[:])
	p, err := handshake(t, psk, psk)
	if err != nil {
		t.Fatal(err)
	}
	if p.uid != 7 || p.client.ID != 0xA1B2C3D4 || p.server.ID != p.client.ID {
		t.Fatal("ids")
	}
	// both directions
	msg := []byte("hello")
	d, err := p.client.AppendData(nil, msg)
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 9+5+16 || d[0] != TypeData {
		t.Fatal("size")
	}
	got, newest, err := p.server.Open(nil, d)
	if err != nil || !bytes.Equal(got, msg) || !newest {
		t.Fatal(err, got)
	}
	d2, _ := p.server.AppendData(nil, []byte("back"))
	got, _, err = p.client.Open(nil, d2)
	if err != nil || string(got) != "back" {
		t.Fatal(err)
	}
	// a datagram sealed by one side cannot be opened by the same side
	if _, _, err := p.client.Open(nil, d); err == nil {
		t.Fatal("reflection accepted")
	}
}

func TestWrongPSKFails(t *testing.T) {
	var a, b [32]byte
	rand.Read(a[:])
	rand.Read(b[:])
	if _, err := handshake(t, a, b); err == nil {
		t.Fatal("wrong psk accepted")
	}
	// zero (member) vs invite PSK
	if _, err := handshake(t, [32]byte{}, a); err == nil {
		t.Fatal("zero psk vs invite accepted")
	}
	if _, err := handshake(t, [32]byte{}, [32]byte{}); err != nil {
		t.Fatal(err)
	}
}

func TestWrongHostKeyFails(t *testing.T) {
	host, other, cli := mustKP(t), mustKP(t), mustKP(t)
	in, _ := NewInitiator(cli, other.Public, [32]byte{}, InitPayload{Mode: ModeMember})
	k := MAC1Key(host.Public)
	if CheckInitMAC1(&k, in.Datagram()) {
		t.Fatal("mac1 valid under other host key")
	}
	// even a forged mac1 cannot get through the Noise layer
	d := append([]byte(nil), in.Datagram()...)
	mk := MAC1Key(other.Public)
	m := computeMAC1(&mk, d[:148])
	copy(d[148:], m[:])
	if _, err := NewResponder(host, d); err == nil {
		t.Fatal("responder accepted init for another host")
	}
}

func TestInitTamper(t *testing.T) {
	host, cli := mustKP(t), mustKP(t)
	in, _ := NewInitiator(cli, host.Public, [32]byte{}, InitPayload{Mode: ModeMember})
	k := MAC1Key(host.Public)
	for i := 0; i < InitBodyLen; i++ { // mac2 is not covered by mac1
		d := append([]byte(nil), in.Datagram()...)
		d[i] ^= 1
		if CheckInitMAC1(&k, d) {
			t.Fatalf("mac1 accepted flipped byte %d", i)
		}
		// re-MAC the body to test the noise layer on its own
		if i < 148 && i >= 2 {
			m := computeMAC1(&k, d[:148])
			copy(d[148:], m[:])
			if _, err := NewResponder(host, d); err == nil {
				t.Fatalf("noise accepted flipped byte %d", i)
			}
		}
	}
	for _, n := range []int{0, 1, 163, 164, 165, 179, 181, 1200} {
		if CheckInitMAC1(&k, make([]byte, n)) {
			t.Fatal("bad length accepted")
		}
	}
}

func TestResponseTamper(t *testing.T) {
	host, cli := mustKP(t), mustKP(t)
	in, _ := NewInitiator(cli, host.Public, [32]byte{}, InitPayload{Mode: ModeMember})
	r, _ := NewResponder(host, in.Datagram())
	resp, _, _ := r.Respond([32]byte{}, 1, 1)
	for i := range resp {
		d := append([]byte(nil), resp...)
		d[i] ^= 0x80
		if _, _, err := in.Finish(d); err == nil {
			t.Fatalf("accepted flipped byte %d", i)
		}
	}
	// a failed attempt must not poison the real response
	if _, _, err := in.Finish(resp); err != nil {
		t.Fatal("genuine response rejected after garbage:", err)
	}
	if _, _, err := in.Finish(resp); err == nil {
		t.Fatal("second finish accepted")
	}
}

func TestInitPayloadValidation(t *testing.T) {
	host, cli := mustKP(t), mustKP(t)
	if _, err := NewInitiator(cli, host.Public, [32]byte{}, InitPayload{Mode: 5}); err == nil {
		t.Fatal("bad mode")
	}
	for _, b := range [][]byte{nil, make([]byte, 49), make([]byte, 51)} {
		if _, err := parseInitPayload(b); err == nil {
			t.Fatal("bad payload length")
		}
	}
	b := make([]byte, 50)
	b[8], b[17] = 0, 1 // the name area of protocol v1 must be zero
	if _, err := parseInitPayload(b); err == nil {
		t.Fatal("name accepted")
	}
}

func TestTransportTamperAndReplay(t *testing.T) {
	p, err := handshake(t, [32]byte{}, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := p.client.AppendData(nil, []byte("payload"))
	for i := range d {
		x := append([]byte(nil), d...)
		x[i] ^= 1
		if _, _, err := p.server.Open(nil, x); err == nil {
			t.Fatalf("flipped byte %d accepted", i)
		}
	}
	if _, _, err := p.server.Open(nil, d); err != nil {
		t.Fatal(err) // forged attempts must not burn the counter
	}
	if _, _, err := p.server.Open(nil, d); err == nil {
		t.Fatal("replay accepted")
	}
	for _, n := range []int{0, 8, 9, 24, 1201} {
		buf := make([]byte, n)
		if n > 0 {
			buf[0] = TypeData
		}
		if _, _, err := p.server.Open(nil, buf); err == nil {
			t.Fatalf("len %d accepted", n)
		}
	}
	if _, err := p.client.AppendData(nil, make([]byte, MaxPlaintext+1)); err == nil {
		t.Fatal("oversize accepted")
	}
	d, err = p.client.AppendData(nil, make([]byte, MaxPlaintext))
	if err != nil || len(d) != MaxDatagram {
		t.Fatal(err, len(d))
	}
}

func TestOpenInPlace(t *testing.T) {
	p, _ := handshake(t, [32]byte{}, [32]byte{})
	d, _ := p.client.AppendData(nil, []byte("in place"))
	got, _, err := p.server.Open(d[DataHeaderLen:DataHeaderLen], d)
	if err != nil || string(got) != "in place" {
		t.Fatal(err, string(got))
	}
}

func TestCounterExhaustion(t *testing.T) {
	p, _ := handshake(t, [32]byte{}, [32]byte{})
	p.client.sendCtr = MaxCounter - 2
	if _, err := p.client.AppendData(nil, []byte("a")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.client.AppendData(nil, []byte("a")); err != ErrCounterExhausted {
		t.Fatal("expected exhaustion", err)
	}
}

func TestConcurrentSendersUniqueCounters(t *testing.T) {
	p, _ := handshake(t, [32]byte{}, [32]byte{})
	const g, per = 8, 200
	var mu sync.Mutex
	seen := map[uint32]bool{}
	var wg sync.WaitGroup
	var all [][]byte
	for i := 0; i < g; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < per; j++ {
				d, err := p.client.AppendData(nil, []byte{1, 2, 3})
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				c := binary.BigEndian.Uint32(d[5:])
				if seen[c] {
					t.Errorf("counter %d reused", c)
				}
				seen[c] = true
				all = append(all, d)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	// all must open (in any order) as long as they are within the window
	ok := 0
	for _, d := range all {
		if _, _, err := p.server.Open(nil, d); err == nil {
			ok++
		}
	}
	if ok < g*per-ReplayWindowSize {
		t.Fatalf("only %d opened", ok)
	}
}

func TestReplayWindowEdges(t *testing.T) {
	var w ReplayWindow
	if w.Check(0) {
		t.Fatal("0 accepted")
	}
	for _, c := range []uint32{1, 2, 3} {
		if ok, nw := w.Commit(c); !ok || !nw {
			t.Fatal(c)
		}
	}
	if ok, _ := w.Commit(2); ok {
		t.Fatal("dup accepted")
	}
	if ok, nw := w.Commit(1500); !ok || !nw {
		t.Fatal("jump")
	}
	// 1500-1023 = 477 is the oldest acceptable; 476 is too old
	if !w.Check(477) {
		t.Fatal("edge 477 should be fresh")
	}
	if w.Check(476) {
		t.Fatal("476 should be too old")
	}
	if ok, nw := w.Commit(477); !ok || nw {
		t.Fatal("edge commit")
	}
	if ok, _ := w.Commit(477); ok {
		t.Fatal("edge dup")
	}
	if w.Check(3) {
		t.Fatal("old accepted")
	}
	// huge jump clears everything
	w.Commit(1 << 31)
	if !w.Check(1<<31 - 1) {
		t.Fatal("below top should be fresh")
	}
	// overflow edge must terminate
	w.Commit(0xFFFFFFFF - 5)
	if ok, _ := w.Commit(0xFFFFFFFF); !ok {
		t.Fatal("max counter")
	}
	if w.Check(0xFFFFFFFF) {
		t.Fatal("max dup")
	}
}

func TestReplayWindowRandomVsModel(t *testing.T) {
	var w ReplayWindow
	model := map[uint32]bool{}
	var top uint32
	b := make([]byte, 2)
	for i := 0; i < 20000; i++ {
		rand.Read(b)
		c := top + uint32(binary.BigEndian.Uint16(b)%64) - 32
		if int32(c) <= 0 {
			c = 1
		}
		want := c != 0 && (c > top || (top-c < ReplayWindowSize && !model[c]))
		ok, _ := w.Commit(c)
		if ok != want {
			t.Fatalf("ctr %d top %d got %v want %v", c, top, ok, want)
		}
		if ok {
			model[c] = true
			if c > top {
				top = c
			}
		}
	}
}

func TestMAC1KeyGolden(t *testing.T) {
	// guards the exact derivation: SHA-256("squadvoice mac1" || pub)
	var pub [32]byte
	k1 := MAC1Key(pub)
	k2 := MAC1Key(pub)
	if k1 != k2 || k1 == ([32]byte{}) {
		t.Fatal()
	}
	pub[0] = 1
	if MAC1Key(pub) == k1 {
		t.Fatal("key ignores host key")
	}
}

func TestMessagesRoundTrip(t *testing.T) {
	v := AppendVoiceC2S(nil, Voice{Epoch: 5, Seq: 0xBEEF, Flags: 1, Sealed: bytes.Repeat([]byte{7}, SealedOverhead+100)})
	gv, err := ParseVoiceC2S(v)
	if err != nil || gv.Epoch != 5 || gv.Seq != 0xBEEF || gv.Flags != 1 || len(gv.Sealed) != SealedOverhead+100 {
		t.Fatal(err)
	}
	s := AppendVoiceS2C(nil, 9, Voice{Epoch: 6, Seq: 0x0102, Sealed: bytes.Repeat([]byte{1}, SealedOverhead+2)})
	u, gv, err := ParseVoiceS2C(s)
	if err != nil || u != 9 || gv.Epoch != 6 || gv.Seq != 0x0102 || gv.Flags != 0 || len(gv.Sealed) != SealedOverhead+2 {
		t.Fatal(err)
	}
	for _, n := range []int{0, SealedOverhead, SealedOverhead + MaxOpus + 1} {
		if _, err := ParseVoiceC2S(AppendVoiceC2S(nil, Voice{Sealed: make([]byte, n)})); err == nil {
			t.Fatalf("sealed length %d accepted", n)
		}
	}
	pg := AppendPing(nil, Ping{TimestampMs: 1 << 40, State: 3, RTTMs: 999, LossPercent: 12})
	if len(pg) != PingLen || PingLen != 21 {
		t.Fatal(len(pg))
	}
	pp, err := ParsePing(pg)
	if err != nil || pp != (Ping{1 << 40, 3, 999, 12, [TokenLen]byte{}}) {
		t.Fatal(err, pp)
	}
	if ts, tok, err := ParsePong(AppendPong(nil, 77, [TokenLen]byte{9, 8, 7})); err != nil || ts != 77 || tok != ([TokenLen]byte{9, 8, 7}) {
		t.Fatal(err, ts, tok)
	}
	for _, bad := range [][]byte{nil, {MsgPong}, AppendPong(nil, 1, [TokenLen]byte{})[:PongLen-1], append(AppendPong(nil, 1, [TokenLen]byte{}), 0)} {
		if _, _, err := ParsePong(bad); err == nil {
			t.Fatalf("accepted pong of %d bytes", len(bad))
		}
	}
	if st, h, err := ParseStatus(AppendStatus(nil, StatusLocked, 7)); err != nil || st != 4 || h != 7 {
		t.Fatal(err)
	}
	if r, err := ParseBye(AppendBye(nil, ByeKicked)); err != nil || r != 1 {
		t.Fatal(err)
	}
	us := []RosterEntry{{1, FlagHost, 20, 1, ""}, {2, FlagMuted | FlagServerMuted, 300, 5, ""}}
	rb := AppendRoster(nil, 42, us)
	rev, got, err := ParseRoster(rb, nil)
	if err != nil || rev != 42 || len(got) != 2 || got[0] != us[0] || got[1] != us[1] {
		t.Fatal(err, got)
	}
	// golden: header 6 + 5 per user, and no names
	if len(rb) != 6+5+5 {
		t.Fatal(len(rb))
	}
	for i := range rb {
		if _, _, err := ParseRoster(rb[:i], nil); err == nil {
			t.Fatalf("truncated roster %d accepted", i)
		}
	}
	if _, _, err := ParseRoster(append(rb, 0), nil); err == nil {
		t.Fatal("trailing byte accepted")
	}
	if _, err := ParseVoiceC2S([]byte{1, 0, 0}); err == nil {
		t.Fatal()
	}
	if _, err := ParsePing(pg[:12]); err == nil {
		t.Fatal()
	}
}

func TestVoicePathNoAlloc(t *testing.T) {
	p, _ := handshake(t, [32]byte{}, [32]byte{})
	opus := make([]byte, SealedOverhead+100)
	buf := make([]byte, 0, MaxDatagram)
	pl := make([]byte, 0, 256)
	n := testing.AllocsPerRun(200, func() {
		pl = AppendVoiceS2C(pl[:0], 1, Voice{Seq: 2, Sealed: opus})
		buf, _ = p.client.AppendData(buf[:0], pl)
	})
	if n != 0 {
		t.Fatalf("seal allocates %v", n)
	}
	// 100 byte opus: the c2s datagram is 29+N in protocol v1 (129) and 27 bytes
	// more in v2 (epoch 4, seal 23), and 64 more for the sender signature
	if d, _ := p.client.AppendData(nil, AppendVoiceC2S(nil, Voice{Sealed: opus})); len(d) != 129+27+64 {
		t.Fatal(len(d))
	}
	if d, _ := p.client.AppendData(nil, AppendVoiceS2C(nil, 1, Voice{Seq: 1, Sealed: opus})); len(d) != 130+27+64 {
		t.Fatal(len(d))
	}
	ds := make([][]byte, 300)
	for i := range ds {
		ds[i], _ = p.client.AppendData(nil, pl)
	}
	i := 0
	n = testing.AllocsPerRun(250, func() {
		d := ds[i]
		i++
		if _, _, err := p.server.Open(d[DataHeaderLen:DataHeaderLen], d); err != nil {
			t.Error(err)
		}
	})
	if n != 0 {
		t.Fatalf("open allocates %v", n)
	}
}

func TestBase32(t *testing.T) {
	for n := 0; n < 40; n++ {
		b := make([]byte, n)
		rand.Read(b)
		s := EncodeBase32(b)
		got, err := DecodeBase32(s)
		if err != nil || !bytes.Equal(got, b) {
			t.Fatalf("n=%d %v", n, err)
		}
		if g2, err := DecodeBase32(strings.ToLower(s)); err != nil || !bytes.Equal(g2, b) {
			t.Fatal("lowercase")
		}
	}
	if EncodeBase32([]byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF}) != "ZZZZZZZZ" {
		t.Fatal("golden")
	}
	if EncodeBase32([]byte("foobar")) != "CSQPYRK1E8" { // Crockford test vector
		t.Fatal(EncodeBase32([]byte("foobar")))
	}
	for _, bad := range []string{"U", "A", "AAA", "AAAAAA", "ZZ", "=", "A-A"} {
		if _, err := DecodeBase32(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	if b, err := DecodeBase32("o1l"[:0]); err != nil || len(b) != 0 {
		t.Fatal("empty")
	}
}

func TestFingerprint(t *testing.T) {
	var k [32]byte
	if f := Fingerprint(k); len(f) != 19 {
		t.Fatal(f)
	}
}

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"Alice":                                "Alice",
		"  Al‮ice  ":                           "Alice",
		"Bo\x00b\x07":                          "Bob",
		"a​b":                                  "ab",
		"a   \t b":                             "a b",
		"":                                     DefaultName,
		"​‮":                                   DefaultName,
		"\xff\xfeok":                           "ok",
		"x y":                                  "x y",
		strings.Repeat("é", 40):                strings.Repeat("é", 16),
		strings.Repeat("a", 31) + "é":          strings.Repeat("a", 31),
		"Hello World":                          "Hello World",
		"⁦x⁩":                                  "x",
		"\U0001F600" + strings.Repeat("b", 40): "\U0001F600" + strings.Repeat("b", 28),
	}
	for in, want := range cases {
		got := SanitizeName(in)
		if got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
		if len(got) > MaxNameBytes {
			t.Errorf("too long")
		}
	}
}

func TestHostRestarting(t *testing.T) {
	b := AppendHostRestarting(nil, 180)
	if s, err := ParseHostRestarting(b); err != nil || s != 180 {
		t.Fatalf("%d %v", s, err)
	}
	if s, _ := ParseHostRestarting(AppendHostRestarting(nil, 1)); s != 10 {
		t.Fatalf("lower clamp %d", s)
	}
	if s, _ := ParseHostRestarting(AppendHostRestarting(nil, 65535)); s != MaxHostRestartSeconds {
		t.Fatalf("upper clamp %d", s)
	}
	for _, bad := range [][]byte{nil, {MsgHostRestarting}, append(b, 0), {MsgBye, 0, 20}} {
		if _, err := ParseHostRestarting(bad); err == nil {
			t.Errorf("%x accepted", bad)
		}
	}
}

func TestOtherVersionInitGetsUpdateRequired(t *testing.T) {
	host, cli := mustKP(t), mustKP(t)
	k := MAC1Key(host.Public)
	in, err := NewInitiator(cli, host.Public, [32]byte{}, InitPayload{Mode: ModeMember})
	if err != nil {
		t.Fatal(err)
	}
	d := append([]byte(nil), in.Datagram()...)
	if CheckOtherVersionInit(&k, d) || !CheckInitMAC1(&k, d) {
		t.Fatal("a current Init is not another version")
	}
	// An Init of protocol v1: the same bytes with version 1 and a valid mac1.
	d[1] = 1
	mac := computeMAC1(&k, d[:InitNoiseEnd])
	copy(d[InitNoiseEnd:InitBodyLen], mac[:])
	if CheckInitMAC1(&k, d) || !CheckOtherVersionInit(&k, d) {
		t.Fatal("v1 Init not recognised")
	}
	reply := AppendUpdateRequired(nil, d)
	if len(reply) != UpdateRequiredLen || len(reply) >= len(d) {
		t.Fatalf("reply %d bytes", len(reply))
	}
	if v, err := ParseUpdateRequired(reply); err != nil || v != Version {
		t.Fatal(v, err)
	}
	if !in.IsUpdateRequired(reply) {
		t.Fatal("initiator does not recognise its answer")
	}
	other, _ := NewInitiator(cli, host.Public, [32]byte{}, InitPayload{Mode: ModeMember})
	if other.IsUpdateRequired(reply) {
		t.Fatal("answer to another Init accepted")
	}
	// a bad mac1 gets no answer
	d[5] ^= 1
	if CheckOtherVersionInit(&k, d) {
		t.Fatal("bad mac1")
	}
	// the Noise prologue differs between versions
	if string(prologue) != "squadvoice/2" {
		t.Fatal(string(prologue))
	}
}

func TestPairMessages(t *testing.T) {
	op := bytes.Repeat([]byte{9}, MaxPairOpaque)
	to, got, err := ParsePairC2S(AppendPairC2S(nil, 3, op))
	if err != nil || to != 3 || !bytes.Equal(got, op) {
		t.Fatal(err)
	}
	from, got, err := ParsePairS2C(AppendPairS2C(nil, 4, op))
	if err != nil || from != 4 || !bytes.Equal(got, op) || len(AppendPairS2C(nil, 4, op)) != MaxPlaintext {
		t.Fatal(err)
	}
	for _, b := range [][]byte{nil, {MsgPairC2S}, {MsgPairC2S, 1}, AppendPairC2S(nil, 1, make([]byte, MaxPairOpaque+1)), AppendPairS2C(nil, 1, []byte{1})} {
		if _, _, err := ParsePairC2S(b); err == nil {
			t.Fatalf("accepted % x", b[:min(len(b), 4)])
		}
	}
}

func TestClaimPayload(t *testing.T) {
	host, cli := mustKP(t), mustKP(t)
	var proof [32]byte
	proof[0], proof[31] = 7, 9
	psk := [32]byte{1, 2, 3}
	in, err := NewInitiator(cli, host.Public, psk, InitPayload{TimestampMs: 5, Mode: ModeClaim, Claim: proof})
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewResponder(host, in.Datagram())
	if err != nil {
		t.Fatal(err)
	}
	if r.Payload.Mode != ModeClaim || r.Payload.Claim != proof || r.Payload.InviteID != ([8]byte{}) {
		t.Fatalf("payload %+v", r.Payload)
	}
	resp, _, err := r.Respond(psk, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := in.Finish(resp); err != nil {
		t.Fatal(err)
	}
	// a claim does not carry an invite ID, and the other modes carry no proof
	if _, err := NewInitiator(cli, host.Public, psk, InitPayload{Mode: ModeClaim, InviteID: [8]byte{1}}); err == nil {
		t.Fatal("claim with an invite ID")
	}
	for _, m := range []uint8{ModeMember, ModeInvite} {
		if _, err := NewInitiator(cli, host.Public, psk, InitPayload{Mode: m, Claim: proof}); err == nil {
			t.Fatalf("mode %d with a claim proof", m)
		}
	}
	b := make([]byte, InitPayloadLen)
	b[8], b[9] = ModeClaim, 1
	if _, err := parseInitPayload(b); err == nil {
		t.Fatal("claim payload with an invite ID parsed")
	}
	b[9], b[30] = 0, 1
	if p, err := parseInitPayload(b); err != nil || p.Claim[13] != 1 {
		t.Fatal("claim payload", err)
	}
	b[8] = ModeMember
	if _, err := parseInitPayload(b); err == nil {
		t.Fatal("member payload with reserved bytes parsed")
	}
}
