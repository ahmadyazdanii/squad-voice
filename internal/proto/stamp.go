package proto

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"squadvoice/internal/atomicfile"
)

// An Init carries a timestamp, and a forwarder refuses any Init of a key whose
// timestamp is not greater than the greatest it has seen from that key (docs/02
// 2.7). A device whose clock went back (a dead CMOS battery, a manual change, a
// virtual machine restored from a snapshot) would be refused for as long as the
// difference, so a device never sends an Init stamp that is not greater than
// the last it used, and keeps the last stamp where a restart finds it.

// StampStore keeps one number for a device across restarts.
type StampStore interface {
	// Load returns the stored value (0 when there is none).
	Load() uint64
	// Save stores v. It returns only when v is safe against a crash.
	Save(v uint64) error
}

// stampAhead is how far past the stamp in use the stored value is, so the store
// is written about every 30 s of use and not at every Init. After a restart the
// first stamp is at most this much ahead of the clock, and later ones are
// greater by 1 ms each until the clock has caught up.
const stampAhead = 30_000

// Stamper hands out Init timestamps: the greater of the clock and one more than
// the last it gave. One Stamper serves all of a device's sessions, so the value
// is greater across them too. It is safe for concurrent use. A nil store keeps
// the value in memory only.
type Stamper struct {
	mu    sync.Mutex
	last  uint64
	saved uint64
	store StampStore
	now   func() time.Time
}

// NewStamper returns a Stamper on store (which may be nil) that reads the clock
// with now (nil: time.Now).
func NewStamper(store StampStore, now func() time.Time) *Stamper {
	if now == nil {
		now = time.Now
	}
	s := &Stamper{store: store, now: now}
	if store != nil {
		s.last = store.Load()
		s.saved = s.last
	}
	return s
}

// DefaultStamper is used by sessions that are not given one: it lives in this
// process only.
var DefaultStamper = NewStamper(nil, nil)

// Next returns the next Init timestamp in milliseconds. If the store cannot be
// written the stamp is still returned (the value is kept in memory): a device
// that cannot write its data directory has other problems, and a join that
// fails for it is no better than one that works until the next restart.
func (s *Stamper) Next() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	ts := uint64(s.now().UnixMilli())
	if ts <= s.last {
		ts = s.last + 1
	}
	s.last = ts
	if s.store != nil && ts > s.saved {
		v := ts + stampAhead
		if s.store.Save(v) == nil {
			s.saved = v
		}
	}
	return ts
}

// FileStamps is a StampStore in a small file (decimal text).
type FileStamps struct{ Path string }

// Load implements StampStore.
func (f FileStamps) Load() uint64 {
	b, err := os.ReadFile(f.Path)
	if err != nil {
		return 0
	}
	v, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return 0
	}
	return v
}

// Save implements StampStore.
func (f FileStamps) Save(v uint64) error {
	return atomicfile.Write(f.Path, []byte(strconv.FormatUint(v, 10)+"\n"), 0o600)
}
