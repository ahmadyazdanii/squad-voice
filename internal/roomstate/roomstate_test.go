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

func TestVersionCountersSurviveRestarts(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	var lastR, lastU uint32
	for i := 0; i < 20; i++ {
		r, err1 := s.NextRegistryVersion()
		u, err2 := s.NextRulesVersion()
		if err1 != nil || err2 != nil || r <= lastR || u <= lastU {
			t.Fatalf("versions %d %d after %d %d (%v %v)", r, u, lastR, lastU, err1, err2)
		}
		lastR, lastU = r, u
	}
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := s2.NextRegistryVersion(); r <= lastR {
		t.Fatalf("registry version went back: %d after %d", r, lastR)
	}
	if u, _ := s2.NextRulesVersion(); u <= lastU {
		t.Fatalf("rules version went back: %d after %d", u, lastU)
	}
	// The counters are independent of the epochs.
	if e, _ := s2.Next(); e != 1 {
		t.Fatalf("first epoch %d", e)
	}
}

func TestAdoptKeepsRoomAndRaisesEpoch(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	room := [8]byte{1, 2, 3, 4, 5, 6, 7, 8}
	if err := s.Adopt(room, 500); err != nil {
		t.Fatal(err)
	}
	if s.Room() != room {
		t.Fatal("room not adopted")
	}
	if e, _ := s.Next(); e <= 500 {
		t.Fatalf("epoch %d after floor 500", e)
	}
	// Adopting a lower floor never lowers the counter.
	last := s.Last()
	_ = s.Adopt(room, 3)
	if e, _ := s.Next(); e <= last {
		t.Fatalf("epoch went back: %d after %d", e, last)
	}
	// The same after a restart.
	s2, _ := Open(dir)
	if s2.Room() != room {
		t.Fatal("room lost")
	}
	if e, _ := s2.Next(); e <= last {
		t.Fatalf("epoch went back after restart: %d", e)
	}
	// A zero room keeps the one we have.
	_ = s2.Adopt([8]byte{}, 0)
	if s2.Room() != room {
		t.Fatal("zero room replaced the room")
	}
}

// The issue numbers of guest passes are stored ahead of use like the other
// counters: after a crash the numbers go on above every one handed out, and the
// "last" number is never below one that may have been handed out.
func TestPassIssueNumbersSurviveRestarts(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.LastPassIssue() != 0 {
		t.Fatal("a new room has handed out passes")
	}
	var last uint32
	for i := 0; i < 40; i++ {
		n, err := s.NextPassIssue()
		if err != nil || n <= last || n == 0 {
			t.Fatalf("issue %d after %d: %v", n, last, err)
		}
		last = n
		if s.LastPassIssue() != n {
			t.Fatalf("last %d, handed out %d", s.LastPassIssue(), n)
		}
	}
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s2.LastPassIssue() < last {
		t.Fatalf("after a restart the last number is %d, below %d", s2.LastPassIssue(), last)
	}
	if n, _ := s2.NextPassIssue(); n <= last {
		t.Fatalf("issue number went back: %d after %d", n, last)
	}
	// the other counters are not touched by it
	if e, _ := s2.Next(); e == 0 {
		t.Fatal("epoch")
	}
}
