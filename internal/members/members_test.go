package members

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestPersistAndReload(t *testing.T) {
	p := filepath.Join(t.TempDir(), "d", "members.json")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	k1, k2 := [32]byte{1}, [32]byte{2}
	now := time.Unix(1700000000, 0)
	if err := s.Add(k1, "Alice", now); err != nil {
		t.Fatal(err)
	}
	s.Add(k2, "Bob", now.Add(time.Second))
	s2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if !s2.Has(k1) || !s2.Has(k2) || s2.Has([32]byte{3}) {
		t.Fatal("membership")
	}
	l := s2.List()
	if len(l) != 2 || l[0].Name != "Alice" || !l[0].Added.Equal(now) {
		t.Fatal(l)
	}
	if ok, err := s2.Remove(k1); !ok || err != nil {
		t.Fatal(err)
	}
	if ok, _ := s2.Remove(k1); ok {
		t.Fatal("double remove")
	}
	s3, _ := Open(p)
	if s3.Has(k1) || !s3.Has(k2) {
		t.Fatal("remove not persisted")
	}
}

func TestCorruptFileIsAnError(t *testing.T) {
	p := filepath.Join(t.TempDir(), "members.json")
	os.WriteFile(p, []byte("{not json"), 0o600)
	if _, err := Open(p); err == nil {
		t.Fatal("expected error")
	}
	os.WriteFile(p, []byte(`{"version":1,"members":[{"key":"zz"}]}`), 0o600)
	if _, err := Open(p); err == nil {
		t.Fatal("expected error for bad key")
	}
	if b, _ := os.ReadFile(p); len(b) == 0 {
		t.Fatal("file was clobbered")
	}
}

func TestConcurrentAndBounded(t *testing.T) {
	s, _ := Open("")
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				k := [32]byte{byte(g), byte(i)}
				s.Add(k, "x", time.Now())
				s.Has(k)
				s.List()
				if i%3 == 0 {
					s.Remove(k)
				}
			}
		}()
	}
	wg.Wait()
	for i := 0; i < MaxMembers+10; i++ {
		s.Add([32]byte{200, byte(i), byte(i >> 8)}, "y", time.Now())
	}
	if len(s.List()) > MaxMembers {
		t.Fatal("unbounded")
	}
}

func TestHasDoesNotWaitForDiskWrite(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "m.json"))
	k := [32]byte{1}
	s.Add(k, "a", time.Now())
	inWrite, release := make(chan struct{}), make(chan struct{})
	s.SetWriteHook(func() error { close(inWrite); <-release; return nil })
	added := make(chan struct{})
	go func() { s.Add([32]byte{2}, "b", time.Now()); close(added) }()
	<-inWrite
	done := make(chan bool)
	go func() { done <- s.Has(k); s.List() }()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("lost member")
		}
	case <-time.After(slow(time.Second)):
		t.Fatal("Has blocked during a disk write")
	}
	close(release)
	<-added
}
