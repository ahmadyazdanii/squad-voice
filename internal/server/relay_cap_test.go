package server

import (
	"testing"
	"time"
)

// The egress cap of a relay is a token bucket; with explicit times it is exact.
func TestEgressCap(t *testing.T) {
	t0 := time.Unix(1_000_000, 0)
	c := newEgressCap(100_000) // 100 kB/s, burst 50 kB
	// a burst is allowed up to the bucket, voice then runs dry
	sent := 0
	for c.allowAt(t0, 1000, egressVoice) {
		sent += 1000
		if sent > 200_000 {
			t.Fatal("no limit")
		}
	}
	if sent != 50_000 {
		t.Fatalf("burst of %d bytes, want 50000", sent)
	}
	// control traffic always passes (and is counted)
	for i := 0; i < 10; i++ {
		if !c.allowAt(t0, 100, egressControl) {
			t.Fatal("control refused")
		}
	}
	// video and music need the reserve: refused while voice is just about served
	t1 := t0.Add(100 * time.Millisecond) // +10 kB, below the 12.5 kB reserve
	if c.allowAt(t1, 1000, egressBulk) {
		t.Fatal("bulk sent from below the reserve")
	}
	if !c.allowAt(t1, 1000, egressVoice) {
		t.Fatal("voice refused although tokens came back")
	}
	t2 := t1.Add(600 * time.Millisecond)
	if !c.allowAt(t2, 1000, egressBulk) {
		t.Fatal("bulk refused with a full bucket")
	}
	// the rate is exactly the cap over a second: 50 kB of burst plus 100 kB
	c = newEgressCap(100_000)
	for c.allowAt(t0, 1000, egressVoice) {
	}
	got := 0
	for ms := 2; ms <= 1000; ms += 2 {
		for c.allowAt(t0.Add(time.Duration(ms)*time.Millisecond), 1000, egressVoice) {
			got += 1000
		}
	}
	if got < 99_000 || got > 100_000 {
		t.Fatalf("%d bytes in a second at a cap of 100000", got)
	}
}
