package server

import (
	"testing"
	"time"
)

func TestEgressCap(t *testing.T) {
	t.Parallel()
	c := newEgressCap(100_000) // 100 kB/s, burst 50 kB
	// a burst is allowed up to the bucket, voice then runs dry
	sent := 0
	for c.allow(1000, egressVoice) {
		sent += 1000
		if sent > 200_000 {
			t.Fatal("no limit")
		}
	}
	if sent < 40_000 || sent > 60_000 {
		t.Fatalf("burst of %d bytes", sent)
	}
	// control traffic always passes (and is counted)
	for i := 0; i < 10; i++ {
		if !c.allow(100, egressControl) {
			t.Fatal("control refused")
		}
	}
	// video and music need the reserve: refused while voice is just about served
	time.Sleep(100 * time.Millisecond) // +10 kB, below the 12.5 kB reserve
	if c.allow(1000, egressBulk) {
		t.Fatal("bulk sent from below the reserve")
	}
	if !c.allow(1000, egressVoice) {
		t.Fatal("voice refused although tokens came back")
	}
	time.Sleep(600 * time.Millisecond)
	if !c.allow(1000, egressBulk) {
		t.Fatal("bulk refused with a full bucket")
	}
	// the rate is about right over a second
	c = newEgressCap(100_000)
	for c.allow(1000, egressVoice) {
	}
	start := time.Now()
	got := 0
	for time.Since(start) < time.Second {
		if c.allow(1000, egressVoice) {
			got += 1000
		} else {
			time.Sleep(2 * time.Millisecond)
		}
	}
	if got < 70_000 || got > 130_000 {
		t.Fatalf("%d bytes in a second at a cap of 100000", got)
	}
}
