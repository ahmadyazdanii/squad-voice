// Package members stores the devices a host has chosen to remember.
package members

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	"squadvoice/internal/atomicfile"
)

// MaxMembers bounds the store so a hostile flood of approvals cannot grow it.
const MaxMembers = 1024

// maxFileSize bounds what Open will parse.
const maxFileSize = 4 << 20

// ErrFull is returned by Add when the store holds MaxMembers entries.
var ErrFull = errors.New("members: store is full")

// Member is a remembered device.
type Member struct {
	Key   [32]byte // the device's X25519 key
	Name  string
	Added time.Time
	// Sign is the device's Ed25519 signing key, learned when it joins with
	// protocol v2. A member remembered by protocol v1 has none (Sign is nil)
	// until it joins again.
	Sign []byte
	// NeedsOwner: this member may not join a relay room while its owner is away
	// (the registry flag "can join without me" is off). The zero value, on, is
	// the default, so files written before the switch existed keep working.
	NeedsOwner bool
}

type fileEntry struct {
	Key   string    `json:"key"`
	Name  string    `json:"name"`
	Added time.Time `json:"added"`
	Sign  string    `json:"sign,omitempty"`
	// NeedsOwner is stored inverted to the registry flag so that an entry
	// without the field means "can join without the owner".
	NeedsOwner bool `json:"needsOwner,omitempty"`
}

type fileFormat struct {
	Version int         `json:"version"`
	Members []fileEntry `json:"members"`
}

// Store is safe for concurrent use.
type Store struct {
	wmu  sync.Mutex   // serializes mutations and disk writes
	mu   sync.RWMutex // guards m only; never held during disk I/O
	hook func() error // test hook, called before each disk write; an error fails the write
	path string       // empty: memory only
	m    map[[32]byte]Member
}

// Open loads members.json at path. A missing file gives an empty store; a
// corrupt file is an error (it is never overwritten implicitly). An empty
// path creates an in-memory store.
func Open(path string) (*Store, error) {
	s := &Store{path: path, m: map[[32]byte]Member{}}
	if path == "" {
		return s, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) > maxFileSize {
		return nil, errors.New("members: file too large")
	}
	var f fileFormat
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("members: corrupt file: %w", err)
	}
	for _, e := range f.Members {
		b, err := hex.DecodeString(e.Key)
		if err != nil || len(b) != 32 {
			return nil, errors.New("members: corrupt file: bad key")
		}
		var k [32]byte
		copy(k[:], b)
		m := Member{Key: k, Name: e.Name, Added: e.Added, NeedsOwner: e.NeedsOwner}
		if e.Sign != "" {
			sb, err := hex.DecodeString(e.Sign)
			if err != nil || len(sb) != 32 {
				return nil, errors.New("members: corrupt file: bad signing key")
			}
			m.Sign = sb
		}
		s.m[k] = m
		if len(s.m) > MaxMembers {
			return nil, errors.New("members: too many entries")
		}
	}
	return s, nil
}

// Create writes the file of a store with no members, for a new room.
func Create(path string) error {
	s := &Store{path: path}
	data, err := s.marshalLocked()
	if err != nil {
		return err
	}
	return s.write(data)
}

// OpenExisting is Open for a store that was made with Create: a missing file, or
// one that is not such a file, is an error and never an empty store.
func OpenExisting(path string) (*Store, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f fileFormat
	if len(data) > maxFileSize || json.Unmarshal(data, &f) != nil || f.Version != 1 || f.Members == nil {
		return nil, errors.New("members: corrupt file")
	}
	return Open(path)
}

// Has reports whether key is remembered.
func (s *Store) Has(key [32]byte) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.m[key]
	return ok
}

// Get returns the remembered member with this key.
func (s *Store) Get(key [32]byte) (Member, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.m[key]
	m.Sign = append([]byte(nil), m.Sign...)
	return m, ok
}

// Add remembers key (or updates its name) and persists the store. The signing
// key of an existing entry is kept. The disk write happens without holding the
// lock readers use, so Has never waits on I/O.
func (s *Store) Add(key [32]byte, name string, now time.Time) error {
	return s.AddIdentity(key, name, nil, now)
}

// AddIdentity is Add that also stores the device's Ed25519 signing key (sign
// may be nil: the entry then keeps the key it has, if any).
func (s *Store) AddIdentity(key [32]byte, name string, sign []byte, now time.Time) error {
	if len(sign) != 0 && len(sign) != 32 {
		return errors.New("members: bad signing key")
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.mu.Lock()
	old, had := s.m[key]
	if !had && len(s.m) >= MaxMembers {
		s.mu.Unlock()
		return ErrFull
	}
	nm := Member{Key: key, Name: name, Added: now.UTC(), Sign: append([]byte(nil), sign...), NeedsOwner: old.NeedsOwner}
	if len(sign) == 0 {
		nm.Sign = old.Sign
	}
	s.m[key] = nm
	data, err := s.marshalLocked()
	s.mu.Unlock()
	if err == nil {
		err = s.write(data)
	}
	if err != nil {
		s.mu.Lock()
		if had {
			s.m[key] = old
		} else {
			delete(s.m, key)
		}
		s.mu.Unlock()
		return err
	}
	return nil
}

// Remove forgets key. It reports whether the key was present.
func (s *Store) Remove(key [32]byte) (bool, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.mu.Lock()
	old, ok := s.m[key]
	if !ok {
		s.mu.Unlock()
		return false, nil
	}
	delete(s.m, key)
	data, err := s.marshalLocked()
	s.mu.Unlock()
	if err == nil {
		err = s.write(data)
	}
	if err != nil {
		s.mu.Lock()
		s.m[key] = old
		s.mu.Unlock()
		return false, err
	}
	return true, nil
}

// SetNeedsOwner sets whether a remembered member may not join without the owner
// being there. It reports whether the member exists.
func (s *Store) SetNeedsOwner(key [32]byte, needs bool) (bool, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.mu.Lock()
	old, ok := s.m[key]
	if !ok {
		s.mu.Unlock()
		return false, nil
	}
	nm := old
	nm.NeedsOwner = needs
	s.m[key] = nm
	data, err := s.marshalLocked()
	s.mu.Unlock()
	if err == nil {
		err = s.write(data)
	}
	if err != nil {
		s.mu.Lock()
		s.m[key] = old
		s.mu.Unlock()
		return false, err
	}
	return true, nil
}

// SetWriteHook installs f to run before every disk write (for tests). A
// non-nil error from f makes the write fail.
func (s *Store) SetWriteHook(f func() error) {
	s.wmu.Lock()
	s.hook = f
	s.wmu.Unlock()
}

// List returns the members ordered by date added.
func (s *Store) List() []Member {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Member, 0, len(s.m))
	for _, m := range s.m {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Added.Equal(out[j].Added) {
			return out[i].Added.Before(out[j].Added)
		}
		return string(out[i].Key[:]) < string(out[j].Key[:])
	})
	return out
}

func (s *Store) marshalLocked() ([]byte, error) {
	list := make([]Member, 0, len(s.m))
	for _, m := range s.m {
		list = append(list, m)
	}
	sort.Slice(list, func(i, j int) bool { return string(list[i].Key[:]) < string(list[j].Key[:]) })
	f := fileFormat{Version: 1, Members: make([]fileEntry, 0, len(list))}
	for _, m := range list {
		fe := fileEntry{Key: hex.EncodeToString(m.Key[:]), Name: m.Name, Added: m.Added, NeedsOwner: m.NeedsOwner}
		if len(m.Sign) == 32 {
			fe.Sign = hex.EncodeToString(m.Sign)
		}
		f.Members = append(f.Members, fe)
	}
	return json.MarshalIndent(f, "", "  ")
}

func (s *Store) write(data []byte) error {
	if s.path == "" {
		return nil
	}
	if s.hook != nil {
		if err := s.hook(); err != nil {
			return err
		}
	}
	return atomicfile.Write(s.path, data, 0o600)
}
