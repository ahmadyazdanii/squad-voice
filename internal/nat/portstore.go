package nat

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"squadvoice/internal/atomicfile"
)

// Entry is one mapping we asked a router for. It is written to portmap.json
// before the request, so a crash cannot leave a mapping nobody remembers, and
// removed once the router confirmed the delete.
type Entry struct {
	Method string `json:"method"`
	// Control is the UPnP control URL (with the service type) or, for PCP and
	// NAT-PMP, the gateway address. It is how the same router is recognised
	// later; it never leaves this file.
	Control      string `json:"control"`
	Proto        string `json:"proto"`
	ExternalPort uint16 `json:"externalPort"`
	InternalPort uint16 `json:"internalPort"`
	InternalAddr string `json:"internalAddr"`
	Permanent    bool   `json:"permanent,omitempty"`
	Nonce        string `json:"nonce,omitempty"` // PCP, hex
	At           int64  `json:"at"`              // unix seconds
}

func (e Entry) same(o Entry) bool {
	return e.Method == o.Method && e.Control == o.Control && e.Proto == o.Proto && e.ExternalPort == o.ExternalPort
}

// maxEntryAge is how long an entry whose router cannot be found is kept: the
// PC may simply be on another network for a while.
const maxEntryAge = 30 * 24 * time.Hour

// maxEntries bounds the file.
const maxEntries = 32

// store is the portmap.json file. A nil *store, or one with an empty path,
// keeps nothing.
type store struct {
	path string
}

// storeMu guards the file: the server and the engine open it independently.
var storeMu sync.Mutex

func newStore(path string) *store {
	if path == "" {
		return nil
	}
	return &store{path: path}
}

type storeFile struct {
	Entries []Entry `json:"entries"`
}

func (s *store) load() []Entry {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return nil
	}
	var f storeFile
	if json.Unmarshal(data, &f) != nil {
		return nil
	}
	return f.Entries
}

func (s *store) save(es []Entry) error {
	if len(es) == 0 {
		if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if len(es) > maxEntries {
		es = es[len(es)-maxEntries:]
	}
	data, err := json.MarshalIndent(storeFile{Entries: es}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(s.path, data, 0o600)
}

// Put records (or replaces) an entry.
func (s *store) Put(e Entry) error {
	if s == nil {
		return nil
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	if e.At == 0 {
		e.At = time.Now().Unix()
	}
	es := s.load()
	out := es[:0:0]
	for _, o := range es {
		if !o.same(e) {
			out = append(out, o)
		}
	}
	return s.save(append(out, e))
}

// Remove forgets an entry.
func (s *store) Remove(e Entry) {
	if s == nil {
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	es := s.load()
	out := es[:0:0]
	for _, o := range es {
		if !o.same(e) {
			out = append(out, o)
		}
	}
	if len(out) != len(es) {
		_ = s.save(out)
	}
}

// All lists the entries; ones older than maxEntryAge are dropped.
func (s *store) All() []Entry {
	if s == nil {
		return nil
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	es := s.load()
	cut := time.Now().Add(-maxEntryAge).Unix()
	out := es[:0:0]
	for _, e := range es {
		if e.At >= cut {
			out = append(out, e)
		}
	}
	if len(out) != len(es) {
		_ = s.save(out)
	}
	return out
}
