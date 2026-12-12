package vstream

import (
	"bytes"
	"math/rand"
	"testing"
	"time"
)

var t0 = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

// payload returns n deterministic bytes derived from id.
func payload(id, n int) []byte {
	r := rand.New(rand.NewSource(int64(id)))
	b := make([]byte, n)
	r.Read(b)
	return b
}

// sendFrame packetizes one frame and returns copies of the packets.
func sendFrame(t testing.TB, p *Packetizer, size int, key bool, ts uint32) []Packet {
	t.Helper()
	pk, err := p.Packetize(nil, payload(int(p.frame), size), key, ts)
	if err != nil {
		t.Fatal(err)
	}
	return pk
}

func mustPush(t *testing.T, a *Assembler, p Packet, now time.Time, want int) []Frame {
	t.Helper()
	got := a.Push(p, now)
	if len(got) != want {
		t.Fatalf("Push returned %d frames, want %d", len(got), want)
	}
	return got
}

func sameBytes(t *testing.T, got, want []byte) {
	t.Helper()
	if !bytes.Equal(got, want) {
		t.Fatalf("frame data differs (len %d vs %d)", len(got), len(want))
	}
}
