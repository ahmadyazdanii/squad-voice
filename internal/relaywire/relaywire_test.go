package relaywire

import (
	"bytes"
	"crypto/ed25519"
	"net/netip"
	"testing"

	"squadvoice/internal/invite"
)

func testAddr() *Address {
	var k [32]byte
	for i := range k {
		k[i] = byte(i + 1)
	}
	return &Address{Key: k, Candidates: []netip.AddrPort{
		netip.MustParseAddrPort("203.0.113.7:7788"), netip.MustParseAddrPort("[2001:db8::5]:7788")}}
}

func TestAddressRoundTrip(t *testing.T) {
	a := testAddr()
	s, err := a.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if len(s) < 60 || s[:5] != "SQR1-" {
		t.Fatalf("odd address %q", s)
	}
	for _, v := range []string{s, "  " + s + "\n", "sqr1-" + s[5:], s[:9] + "-" + s[9:20] + " " + s[20:]} {
		b, err := DecodeAddress(v)
		if err != nil {
			t.Fatalf("%q: %v", v, err)
		}
		if b.Key != a.Key || len(b.Candidates) != 2 || b.Candidates[0] != a.Candidates[0] || b.Candidates[1] != a.Candidates[1] {
			t.Fatalf("round trip: %+v", b)
		}
	}
	// the binary form is what a RelayMove carries and must fit it
	raw, _ := a.Marshal()
	if len(raw) > MaxRawAddress || len(raw) > 255 {
		t.Fatalf("raw address %d bytes", len(raw))
	}
	if b, err := Unmarshal(raw); err != nil || b.Key != a.Key {
		t.Fatal("unmarshal", err)
	}
}

func TestAddressRejectsDamage(t *testing.T) {
	a := testAddr()
	s, _ := a.Encode()
	// any single character change breaks the checksum or the base32
	body := []byte(s)
	for i := 5; i < len(body); i++ {
		c := body[i]
		body[i] = 'Z'
		if c == 'Z' {
			body[i] = 'Y'
		}
		if _, err := DecodeAddress(string(body)); err == nil {
			t.Fatalf("change at %d accepted", i)
		}
		body[i] = c
	}
	for _, bad := range []string{"", "SQR1-", "SQ2-" + s[5:], s[:len(s)-1], s + "0", "SQR1-" + "U" + s[6:], "SQR1-é" + s[5:]} {
		if _, err := DecodeAddress(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	// invalid contents with a valid checksum
	cases := []*Address{
		{},
		{Key: a.Key},
		{Key: a.Key, Candidates: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:7788")}},
		{Key: a.Key, Candidates: []netip.AddrPort{netip.MustParseAddrPort("1.2.3.4:0")}},
		{Key: a.Key, Candidates: make([]netip.AddrPort, MaxCandidates+1)},
	}
	for i, c := range cases {
		if _, err := c.Encode(); err == nil {
			t.Fatalf("case %d encoded", i)
		}
	}
	raw, _ := a.Marshal()
	for _, b := range [][]byte{nil, raw[:len(raw)-1], append(bytes.Clone(raw), 0), append([]byte{9}, raw[1:]...)} {
		if _, err := Unmarshal(b); err == nil {
			t.Fatal("bad raw accepted")
		}
	}
}

func TestClaimCode(t *testing.T) {
	code, err := NewClaimCode()
	if err != nil {
		t.Fatal(err)
	}
	if len(code) != 19 || code[4] != '-' {
		t.Fatalf("format %q", code)
	}
	canon, raw, err := ParseClaimCode(code)
	if err != nil || canon != code {
		t.Fatal(err, canon)
	}
	for _, v := range []string{code, "  " + code + " ", lower(code), compact(code)} {
		c2, raw2, err := ParseClaimCode(v)
		if err != nil || c2 != code || raw2 != raw {
			t.Fatalf("%q: %v", v, err)
		}
	}
	for _, bad := range []string{"", code[:18], code + "0", "UUUU-UUUU-UUUU-UUUU", "é" + code[1:], code[:5] + "!" + code[6:]} {
		if _, _, err := ParseClaimCode(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	psk, proof, err := ClaimSecrets(code)
	if err != nil {
		t.Fatal(err)
	}
	if psk == proof || psk == ([32]byte{}) || proof == ([32]byte{}) {
		t.Fatal("derived values equal or zero")
	}
	psk2, proof2, _ := ClaimSecrets(compact(code))
	if psk != psk2 || proof != proof2 {
		t.Fatal("derivation depends on the spelling")
	}
	h := ProofHash(proof)
	if !CheckProof(proof, h) || CheckProof(psk, h) || CheckProof([32]byte{}, h) {
		t.Fatal("proof check")
	}
	other, _ := NewClaimCode()
	_, p3, _ := ClaimSecrets(other)
	if CheckProof(p3, h) {
		t.Fatal("another code's proof accepted")
	}
}

func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func compact(s string) string {
	var b []byte
	for i := 0; i < len(s); i++ {
		if s[i] != '-' {
			b = append(b, s[i])
		}
	}
	return string(b)
}

func TestMessageRoundTrips(t *testing.T) {
	var secret [32]byte
	secret[0] = 9
	ri := RegisterInvite{Seq: 7, ID: invite.ID(secret), Secret: secret, TTLSeconds: 3600, Uses: 3}
	if got, err := ParseRegisterInvite(AppendRegisterInvite(nil, ri)); err != nil || got != ri {
		t.Fatal(err, got)
	}
	rv := RevokeInvite{Seq: 8, ID: ri.ID}
	if got, err := ParseRevokeInvite(AppendRevokeInvite(nil, rv)); err != nil || got != rv {
		t.Fatal(err)
	}
	for _, d := range []Decide{{Seq: 1, WaitID: 5, Decision: DecideDeny}, {Seq: 2, WaitID: 5, Decision: DecideRemember},
		{Seq: 3, WaitID: 5, Decision: DecideOnce, Pass: make([]byte, MinSignedGuestPassLen)}} {
		got, err := ParseDecide(AppendDecide(nil, d))
		if err != nil || got.Seq != d.Seq || got.Decision != d.Decision || !bytes.Equal(got.Pass, d.Pass) {
			t.Fatal(err, got)
		}
	}
	pd := PushDoc{Seq: 4, Kind: DocRegistry, Xfer: 2, Index: 1, Count: 3, Chunk: []byte("abc")}
	if got, err := ParsePushDoc(AppendPushDoc(nil, pd)); err != nil || got.Index != 1 || string(got.Chunk) != "abc" {
		t.Fatal(err)
	}
	for _, ty := range []byte{MsgKick, MsgStopShare, MsgStopMusic} {
		u := UserCmd{Seq: 3, UID: 4}
		if got, err := ParseUserCmd(ty, AppendUserCmd(nil, ty, u)); err != nil || got != u {
			t.Fatal(err)
		}
	}
	sm := ServerMute{Seq: 5, UID: 2, On: true}
	if got, err := ParseServerMute(AppendServerMute(nil, sm)); err != nil || got != sm {
		t.Fatal(err)
	}
	if got, err := ParseSync(AppendSync(nil, Sync{Seq: 6})); err != nil || got.Seq != 6 {
		t.Fatal(err)
	}
	if got, err := ParseAck(AppendAck(nil, Ack{Seq: 9, Code: AckFull})); err != nil || got.Code != AckFull {
		t.Fatal(err)
	}
	st := RelayStatus{Proto: 2, Flags: StatusOwnerHere, RegistryVersion: 3, RulesVersion: 4, Members: 5, MaxMembers: 16, Waiting: 1, Invites: 2,
		EgressKbps: 100, IngressKbps: 50, UptimeSeconds: 9, Version: "1.2.3"}
	if got, err := ParseRelayStatus(AppendRelayStatus(nil, st)); err != nil || got != st {
		t.Fatal(err, got)
	}
	wl := []WaitingEntry{{ID: 1, UID: 3, Key: [32]byte{1}, AgeSec: 4}, {ID: 2, UID: 4}}
	if got, err := ParseWaiting(AppendWaiting(nil, wl)); err != nil || len(got) != 2 || got[0] != wl[0] {
		t.Fatal(err)
	}
	il := []InviteEntry{{ID: [8]byte{1}, UsesLeft: 2, SecondsLeft: 10, Reserved: true}}
	if got, err := ParseInvites(AppendInvites(nil, il)); err != nil || got[0] != il[0] {
		t.Fatal(err)
	}
	ml := []MemberEntry{{UID: 1, Key: [32]byte{7}, Flags: MemberOwner | MemberSharing}}
	if got, err := ParseMembers(AppendMembers(nil, ml)); err != nil || got[0] != ml[0] {
		t.Fatal(err)
	}
	c := Claim{Seq: 1, Room: [8]byte{1}, Ed25519: [32]byte{2}}
	if got, err := ParseClaim(AppendClaim(nil, c)); err != nil || got != c {
		t.Fatal(err)
	}
}

func TestParsersAreStrict(t *testing.T) {
	var secret [32]byte
	secret[0] = 1
	ok := AppendRegisterInvite(nil, RegisterInvite{Seq: 1, ID: invite.ID(secret), Secret: secret, TTLSeconds: 60, Uses: 1})
	mut := func(f func(b []byte) []byte) []byte { return f(bytes.Clone(ok)) }
	for name, b := range map[string][]byte{
		"short":       ok[:len(ok)-1],
		"long":        append(bytes.Clone(ok), 0),
		"wrong id":    mut(func(b []byte) []byte { b[3] ^= 1; return b }),
		"zero secret": mut(func(b []byte) []byte { copy(b[11:43], make([]byte, 32)); return b }),
		"zero ttl":    mut(func(b []byte) []byte { copy(b[43:47], []byte{0, 0, 0, 0}); return b }),
		"huge ttl":    mut(func(b []byte) []byte { copy(b[43:47], []byte{0xFF, 0, 0, 0}); return b }),
		"zero uses":   mut(func(b []byte) []byte { b[47] = 0; return b }),
		"many uses":   mut(func(b []byte) []byte { b[47] = 200; return b }),
		"wrong type":  mut(func(b []byte) []byte { b[0] = MsgRevokeInvite; return b }),
	} {
		if _, err := ParseRegisterInvite(b); err == nil {
			t.Errorf("RegisterInvite %s accepted", name)
		}
	}
	for name, b := range map[string][]byte{
		"once without pass": AppendDecide(nil, Decide{Seq: 1, WaitID: 3, Decision: DecideOnce}),
		"deny with pass":    AppendDecide(nil, Decide{Seq: 1, WaitID: 3, Decision: DecideDeny, Pass: []byte{1}}),
		"unknown decision":  AppendDecide(nil, Decide{Seq: 1, WaitID: 3, Decision: 9}),
		"zero id":           AppendDecide(nil, Decide{Seq: 1, WaitID: 0, Decision: DecideDeny}),
		"long pass":         AppendDecide(nil, Decide{Seq: 1, WaitID: 3, Decision: DecideOnce, Pass: make([]byte, MaxSignedGuestPassLen+1)}),
		"short pass":        AppendDecide(nil, Decide{Seq: 1, WaitID: 3, Decision: DecideOnce, Pass: make([]byte, MinSignedGuestPassLen-1)}),
	} {
		if _, err := ParseDecide(b); err == nil {
			t.Errorf("Decide %s accepted", name)
		}
	}
	for name, b := range map[string][]byte{
		"empty chunk":  AppendPushDoc(nil, PushDoc{Kind: DocRules, Count: 1}),
		"big chunk":    AppendPushDoc(nil, PushDoc{Kind: DocRules, Count: 1, Chunk: make([]byte, MaxChunk+1)}),
		"bad kind":     AppendPushDoc(nil, PushDoc{Kind: 3, Count: 1, Chunk: []byte{1}}),
		"index>=count": AppendPushDoc(nil, PushDoc{Kind: DocRules, Count: 2, Index: 2, Chunk: []byte{1}}),
		"count 0":      AppendPushDoc(nil, PushDoc{Kind: DocRules, Count: 0, Chunk: []byte{1}}),
		"too many":     AppendPushDoc(nil, PushDoc{Kind: DocRules, Count: MaxChunks + 1, Chunk: []byte{1}}),
	} {
		if _, err := ParsePushDoc(b); err == nil {
			t.Errorf("PushDoc %s accepted", name)
		}
	}
	if _, err := ParseUserCmd(MsgKick, AppendUserCmd(nil, MsgKick, UserCmd{Seq: 1, UID: 0})); err == nil {
		t.Error("uid 0")
	}
	if _, err := ParseUserCmd(MsgServerMute, AppendUserCmd(nil, MsgServerMute, UserCmd{UID: 1})); err == nil {
		t.Error("wrong type for a user command")
	}
	if _, err := ParseServerMute([]byte{MsgServerMute, 0, 1, 1, 2}); err == nil {
		t.Error("mute flag 2")
	}
	if _, err := ParseAck([]byte{MsgAck, 0, 1, 99}); err == nil {
		t.Error("unknown ack code")
	}
	if _, err := ParseWaiting([]byte{MsgWaiting, 1}); err == nil {
		t.Error("count without entries")
	}
	if _, err := ParseMembers(AppendMembers(nil, []MemberEntry{{UID: 0}})); err == nil {
		t.Error("member uid 0")
	}
	if _, err := ParseInvites(append(AppendInvites(nil, nil), 0)); err == nil {
		t.Error("trailing byte")
	}
	st := AppendRelayStatus(nil, RelayStatus{Version: "a\x01"})
	if _, err := ParseRelayStatus(st); err == nil {
		t.Error("control character in the version")
	}
	if _, err := ParseClaim(AppendClaim(nil, Claim{Ed25519: [32]byte{1}})); err == nil {
		t.Error("zero room")
	}
}

func TestChunks(t *testing.T) {
	doc := make([]byte, 2500)
	cs, err := Chunks(doc)
	if err != nil || len(cs) != 3 || len(cs[2]) != 500 {
		t.Fatal(err, len(cs))
	}
	if _, err := Chunks(nil); err == nil {
		t.Fatal("empty")
	}
	if _, err := Chunks(make([]byte, MaxChunk*MaxChunks+1)); err == nil {
		t.Fatal("too big")
	}
	if MinSignedGuestPassLen != 1+8+8+4+32+32+1+1+ed25519.SignatureSize || MaxSignedGuestPassLen != 1+8+8+4+32+32+1+32+ed25519.SignatureSize {
		t.Fatal("pass length")
	}
}

func TestTypeRanges(t *testing.T) {
	for b := 0; b < 256; b++ {
		o, r := IsOwnerMsg(byte(b)), IsRelayMsg(byte(b))
		if o && r {
			t.Fatalf("%#x is both", b)
		}
	}
	if !IsOwnerMsg(MsgClaim) || !IsOwnerMsg(MsgSync) || IsOwnerMsg(MsgAck) || !IsRelayMsg(MsgMembers) || IsRelayMsg(0x2F) {
		t.Fatal("ranges")
	}
}
