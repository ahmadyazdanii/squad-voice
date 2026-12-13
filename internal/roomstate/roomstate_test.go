package roomstate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRoomIDAndEpochSurviveRestarts(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	room := s.Room()
	if room == ([8]byte{}) {
		t.Fatal("no room ID")
	}
	var last uint32
	for i := 0; i < 40; i++ {
		e, err := s.Next()
		if err != nil || e <= last || e == 0 {
			t.Fatalf("epoch %d after %d: %v", e, last, err)
		}
		last = e
	}
	// "Crash" and start again: the room is the same, epochs go on above
	// every epoch that was handed out.
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Room() != room {
		t.Fatal("room ID changed")
	}
	if e, _ := s2.Next(); e <= last {
		t.Fatalf("epoch went back: %d after %d", e, last)
	}
}

func TestCorruptFileIsNotReplaced(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, fileName)
	os.WriteFile(p, []byte("garbage"), 0o600)
	if _, err := Open(dir); err == nil {
		t.Fatal("corrupt file accepted")
	}
	if b, _ := os.ReadFile(p); string(b) != "garbage" {
		t.Fatal("the file was replaced")
	}
}

func TestMemoryOnly(t *testing.T) {
	s, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := s.Next(); a != 1 {
		t.Fatal(a)
	}
}
