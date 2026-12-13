package resume

import (
	"os"
	"testing"
	"time"
)

func TestRoundTripDeletesFile(t *testing.T) {
	dir := t.TempDir()
	if err := Save(dir, KindGuest, "tok", GuestTTL, GuestState{RoomID: "abc"}); err != nil {
		t.Skip("DPAPI unavailable:", err)
	}
	raw, _ := os.ReadFile(Path(dir))
	if len(raw) == 0 || string(raw) == "abc" {
		t.Fatal("not encrypted")
	}
	var g GuestState
	if err := Load(dir, KindGuest, "tok", &g); err != nil || g.RoomID != "abc" {
		t.Fatalf("%v %+v", err, g)
	}
	if _, err := os.Stat(Path(dir)); err == nil {
		t.Fatal("file not deleted")
	}
	if err := Load(dir, KindGuest, "tok", &g); err != ErrNone {
		t.Fatalf("second load: %v", err)
	}
}

func TestRejects(t *testing.T) {
	dir := t.TempDir()
	save1 := func(now time.Time, ttl time.Duration) {
		if err := save(dir, KindHost, "tok", ttl, GuestState{RoomID: "x"}, now); err != nil {
			t.Skip("DPAPI unavailable:", err)
		}
	}
	var g GuestState
	cases := []struct {
		name, kind, tok string
		created         time.Time
		ttl             time.Duration
	}{
		{"expired", KindHost, "tok", time.Now().Add(-5 * time.Minute), HostTTL},
		{"wrong token", KindHost, "other", time.Now(), HostTTL},
		{"empty token", KindHost, "", time.Now(), HostTTL},
		{"wrong kind", KindGuest, "tok", time.Now(), HostTTL},
		{"future", KindHost, "tok", time.Now().Add(time.Hour), HostTTL},
		{"huge ttl", KindHost, "tok", time.Now(), time.Hour},
	}
	for _, c := range cases {
		save1(c.created, c.ttl)
		if err := Load(dir, c.kind, c.tok, &g); err != ErrInvalid {
			t.Errorf("%s: %v", c.name, err)
		}
		if _, err := os.Stat(Path(dir)); err == nil {
			t.Errorf("%s: file kept", c.name)
		}
	}
}

func TestCorruptIgnoredAndDeleted(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(Path(dir), []byte("garbage"), 0o600)
	var g GuestState
	if err := Load(dir, KindGuest, "t", &g); err != ErrInvalid {
		t.Fatal(err)
	}
	if _, err := os.Stat(Path(dir)); err == nil {
		t.Fatal("kept")
	}
}

func TestOtherPurposeCannotRead(t *testing.T) {
	// A resume blob must not decrypt as an identity blob and vice versa; the
	// purpose string is part of the DPAPI entropy.
	dir := t.TempDir()
	if err := Save(dir, KindGuest, "t", GuestTTL, GuestState{}); err != nil {
		t.Skip(err)
	}
	blob, _ := os.ReadFile(Path(dir))
	if _, err := unprotectOther(blob); err == nil {
		t.Fatal("decrypted under another purpose")
	}
}
