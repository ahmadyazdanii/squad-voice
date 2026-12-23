package proto

import (
	"testing"
)

// ModeManage carries a timestamp and nothing else.
func TestManageInitPayload(t *testing.T) {
	b, err := (&InitPayload{TimestampMs: 5, Mode: ModeManage}).marshal()
	if err != nil {
		t.Fatal(err)
	}
	if p, err := parseInitPayload(b); err != nil || p.Mode != ModeManage || p.TimestampMs != 5 {
		t.Fatalf("parse: %+v, %v", p, err)
	}
	for name, p := range map[string]InitPayload{
		"an invite ID": {Mode: ModeManage, InviteID: [8]byte{1}},
		"a claim":      {Mode: ModeManage, Claim: [32]byte{1}},
		"mode 4":       {Mode: 4},
	} {
		if _, err := p.marshal(); err == nil {
			t.Fatalf("marshalled %s", name)
		}
	}
	for _, at := range []int{9, 17, 49} {
		bad := append([]byte(nil), b...)
		bad[at] = 1
		if _, err := parseInitPayload(bad); err == nil {
			t.Fatalf("parsed with byte %d set", at)
		}
	}
	b[8] = 4
	if _, err := parseInitPayload(b); err == nil {
		t.Fatal("parsed mode 4")
	}
}

// The version probe is what a host answers "update required" to.
func TestVersionProbe(t *testing.T) {
	host, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	dev, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	in, err := NewInitiator(dev, host.Public, [32]byte{}, InitPayload{Mode: ModeManage, TimestampMs: 1})
	if err != nil {
		t.Fatal(err)
	}
	key := MAC1Key(host.Public)
	d := in.VersionProbe()
	if CheckInitMAC1(&key, d) || !CheckOtherVersionInit(&key, d) {
		t.Fatal("not an Init of another version")
	}
	if !CheckInitMAC1(&key, in.Datagram()) {
		t.Fatal("the probe changed the Init")
	}
	if !in.IsUpdateRequired(AppendUpdateRequired(nil, d)) {
		t.Fatal("the answer is not recognised")
	}
}
