package relaywire

import (
	"bytes"
	"testing"
)

// Every parser must accept only what it would write itself, and never panic.
func FuzzOwnerMessages(f *testing.F) {
	var secret [32]byte
	secret[0] = 3
	for _, s := range [][]byte{
		AppendClaim(nil, Claim{Room: [8]byte{1}, Ed25519: [32]byte{1}}),
		AppendRegisterInvite(nil, RegisterInvite{Seq: 1, Secret: secret, TTLSeconds: 5, Uses: 1}),
		AppendRevokeInvite(nil, RevokeInvite{}),
		AppendDecide(nil, Decide{WaitID: 1, Decision: DecideDeny}),
		AppendDecide(nil, Decide{WaitID: 1, Decision: DecideOnce, Pass: make([]byte, MinSignedGuestPassLen)}),
		AppendPushDoc(nil, PushDoc{Kind: DocRules, Count: 1, Chunk: []byte{1}}),
		AppendUserCmd(nil, MsgKick, UserCmd{UID: 1}),
		AppendServerMute(nil, ServerMute{UID: 1, On: true}),
		AppendSync(nil, Sync{}),
		nil, {0x20}, {0x29, 1, 2},
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		if m, err := ParseClaim(b); err == nil && !bytes.Equal(AppendClaim(nil, m), b) {
			t.Fatal("claim not canonical")
		}
		if m, err := ParseRegisterInvite(b); err == nil && !bytes.Equal(AppendRegisterInvite(nil, m), b) {
			t.Fatal("register not canonical")
		}
		if m, err := ParseRevokeInvite(b); err == nil && !bytes.Equal(AppendRevokeInvite(nil, m), b) {
			t.Fatal("revoke not canonical")
		}
		if m, err := ParseDecide(b); err == nil && !bytes.Equal(AppendDecide(nil, m), b) {
			t.Fatal("decide not canonical")
		}
		if m, err := ParsePushDoc(b); err == nil && !bytes.Equal(AppendPushDoc(nil, m), b) {
			t.Fatal("pushdoc not canonical")
		}
		for _, ty := range []byte{MsgKick, MsgStopShare, MsgStopMusic} {
			if m, err := ParseUserCmd(ty, b); err == nil && !bytes.Equal(AppendUserCmd(nil, ty, m), b) {
				t.Fatal("usercmd not canonical")
			}
		}
		if m, err := ParseServerMute(b); err == nil && !bytes.Equal(AppendServerMute(nil, m), b) {
			t.Fatal("mute not canonical")
		}
		if m, err := ParseSync(b); err == nil && !bytes.Equal(AppendSync(nil, m), b) {
			t.Fatal("sync not canonical")
		}
		OwnerSeq(b)
	})
}

func FuzzRelayMessages(f *testing.F) {
	for _, s := range [][]byte{
		AppendAck(nil, Ack{Seq: 1}),
		AppendRelayStatus(nil, RelayStatus{Version: "1.0"}),
		AppendWaiting(nil, []WaitingEntry{{ID: 1, UID: 2}}),
		AppendInvites(nil, []InviteEntry{{UsesLeft: 1}}),
		AppendMembers(nil, []MemberEntry{{UID: 1}}),
		nil, {0x2A}, {0x2E, 200},
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		if m, err := ParseAck(b); err == nil && !bytes.Equal(AppendAck(nil, m), b) {
			t.Fatal("ack not canonical")
		}
		if m, err := ParseRelayStatus(b); err == nil && !bytes.Equal(AppendRelayStatus(nil, m), b) {
			t.Fatal("status not canonical")
		}
		if m, err := ParseWaiting(b); err == nil && !bytes.Equal(AppendWaiting(nil, m), b) {
			t.Fatal("waiting not canonical")
		}
		if m, err := ParseInvites(b); err == nil && !bytes.Equal(AppendInvites(nil, m), b) {
			t.Fatal("invites not canonical")
		}
		if m, err := ParseMembers(b); err == nil && !bytes.Equal(AppendMembers(nil, m), b) {
			t.Fatal("members not canonical")
		}
	})
}

func FuzzAddress(f *testing.F) {
	a := testAddr()
	s, _ := a.Encode()
	f.Add(s)
	f.Add("SQR1-")
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		a, err := DecodeAddress(s)
		if err != nil {
			return
		}
		// what decodes must encode to an address that decodes to the same thing
		e, err := a.Encode()
		if err != nil {
			t.Fatal("decoded but cannot encode:", err)
		}
		b, err := DecodeAddress(e)
		if err != nil || b.Key != a.Key || len(b.Candidates) != len(a.Candidates) {
			t.Fatal("round trip")
		}
	})
}

func FuzzUnmarshalAddress(f *testing.F) {
	raw, _ := testAddr().Marshal()
	f.Add(raw)
	f.Add([]byte{1})
	f.Fuzz(func(t *testing.T, b []byte) {
		a, err := Unmarshal(b)
		if err != nil {
			return
		}
		again, err := a.Marshal()
		if err != nil || !bytes.Equal(again, b) {
			t.Fatal("address not canonical")
		}
	})
}

func FuzzClaimCode(f *testing.F) {
	f.Add("0123-4567-89AB-CDEF")
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		canon, raw, err := ParseClaimCode(s)
		if err != nil {
			return
		}
		c2, raw2, err := ParseClaimCode(canon)
		if err != nil || c2 != canon || raw2 != raw {
			t.Fatal("not stable")
		}
	})
}
