package proto

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type memStore struct {
	mu    sync.Mutex
	v     uint64
	saves int
}

func (m *memStore) Load() uint64 { m.mu.Lock(); defer m.mu.Unlock(); return m.v }
func (m *memStore) Save(v uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.v = v
	m.saves++
	return nil
}

func TestStamperNeverGoesDown(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	st := NewStamper(nil, func() time.Time { return now })
	a := st.Next()
	if b := st.Next(); b != a+1 { // same millisecond: one more
		t.Fatalf("%d then %d", a, b)
	}
	now = now.Add(time.Second)
	c := st.Next()
	if c != uint64(now.UnixMilli()) {
		t.Fatalf("follows the clock when it moves on: %d", c)
	}
	now = now.Add(-24 * time.Hour) // the clock jumps back a day
	d := st.Next()
	if d != c+1 {
		t.Fatalf("after a jump back: %d, want %d", d, c+1)
	}
}

func TestStamperSurvivesARestart(t *testing.T) {
	store := FileStamps{Path: filepath.Join(t.TempDir(), "sub", "init-stamp")}
	now := time.Unix(1_700_000_000, 0)
	st := NewStamper(store, func() time.Time { return now })
	last := st.Next()
	for i := 0; i < 5; i++ {
		last = st.Next()
	}
	// a new process (a new Stamper on the same file), and the clock a day back
	back := now.Add(-24 * time.Hour)
	st2 := NewStamper(store, func() time.Time { return back })
	if got := st2.Next(); got <= last {
		t.Fatalf("after a restart %d is not greater than %d", got, last)
	}
	// a damaged file starts from the clock
	if err := os.WriteFile(store.Path, []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := NewStamper(store, func() time.Time { return back }).Next(); got != uint64(back.UnixMilli()) {
		t.Fatalf("damaged file: %d", got)
	}
}

func TestStamperWritesAboutEveryHalfMinute(t *testing.T) {
	m := &memStore{}
	now := time.Unix(1_700_000_000, 0)
	st := NewStamper(m, func() time.Time { return now })
	for i := 0; i < 1000; i++ {
		now = now.Add(10 * time.Millisecond) // 10 s of Inits
		if v := st.Next(); v > m.Load() {
			t.Fatalf("stamp %d is past what is stored (%d): a crash now could repeat it", v, m.Load())
		}
	}
	if m.saves > 2 {
		t.Fatalf("%d writes for 1000 stamps", m.saves)
	}
}

func TestStamperConcurrent(t *testing.T) {
	st := NewStamper(&memStore{}, nil)
	var mu sync.Mutex
	seen := map[uint64]bool{}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				v := st.Next()
				mu.Lock()
				if seen[v] {
					t.Error("a stamp was given twice")
				}
				seen[v] = true
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
}
