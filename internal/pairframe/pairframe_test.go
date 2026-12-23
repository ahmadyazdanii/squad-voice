package pairframe

import (
	"bytes"
	"testing"
	"time"
)

// A message comes back from its fragments in any order, with repeats, and a part
// that is too old is forgotten.
func TestSplitAndJoin(t *testing.T) {
	msg := bytes.Repeat([]byte("0123456789"), 250) // 3 fragments
	f, err := Split(msg, 7)
	if err != nil || len(f) != 3 {
		t.Fatalf("%d fragments: %v", len(f), err)
	}
	now := time.Unix(1000, 0)
	var j Joiner
	for _, i := range []int{2, 0, 2} {
		if _, ok := j.Feed(f[i][1:], now); ok {
			t.Fatal("complete too early")
		}
	}
	if got, ok := j.Feed(f[1][1:], now.Add(4*time.Second)); !ok || !bytes.Equal(got, msg) {
		t.Fatal("not put together")
	}
	// Sending the same frames again completes a message that lost a part.
	j.Feed(f[0][1:], now)
	j.Feed(f[1][1:], now)
	if _, ok := j.Feed(f[2][1:], now.Add(5*time.Second)); ok {
		t.Fatal("an old part was kept")
	}
	if _, err := Split(nil, 1); err == nil {
		t.Fatal("split nothing")
	}
	if _, err := Split(make([]byte, (MaxFrags+1)*FragChunk), 1); err == nil {
		t.Fatal("split too much")
	}
}

func FuzzJoin(f *testing.F) {
	frames, _ := Split(make([]byte, 1500), 1)
	for _, s := range frames {
		f.Add(s[1:], s[1:])
	}
	f.Add([]byte{0, 1, 0, 1, 9}, []byte{0, 1, 255, 0})
	f.Fuzz(func(t *testing.T, a, b []byte) {
		var j Joiner
		for _, p := range [][]byte{a, b, a} {
			if ct, ok := j.Feed(p, time.Unix(1, 0)); ok && (len(ct) == 0 || len(ct) > MaxFrags*FragChunk) {
				t.Fatalf("%d bytes", len(ct))
			}
		}
	})
}
