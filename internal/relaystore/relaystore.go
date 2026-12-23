// Package relaystore keeps the private relays the owner has claimed (relays.json
// in the data directory): the relay address (SQR1), the room ID the owner
// registered with it, a label, and when it was claimed. No secret is stored:
// the owner's device identity (DPAPI) is the only credential, and the claim
// code is never kept. The file is written atomically.
package relaystore

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"sort"
	"sync"
	"time"

	"squadvoice/internal/atomicfile"
	"squadvoice/internal/e2e"
	"squadvoice/internal/relaywire"
)

// MaxRelays bounds the saved relays.
const MaxRelays = 16

// maxFile bounds what Open reads.
const maxFile = 1 << 20

// moveStep is how far ahead of the RelayMove versions handed out the stored
// counter is, so that a crash can never hand out a version twice.
const moveStep = 8

// Relay is one claimed relay.
type Relay struct {
	// Addr is the relay address as the owner pasted it (SQR1-...), normalised.
	Addr string
	// Key and Candidates come from Addr.
	Key        [32]byte
	Candidates []netip.AddrPort
	// Room is the room ID the owner registered on this relay.
	Room    e2e.RoomID
	Label   string
	Claimed time.Time
	// Move is the newest signed RelayMove for this relay (nil: none was made).
	// It is handed to the members of a local room of the same room ID, again and
	// again, until the owner stops doing so (Announcing false).
	Move       []byte
	Announcing bool
	// Rooms are the rooms of this relay besides the first one, which is Room with
	// the key Key (docs/14).
	Rooms []SubRoom
	// Name is what the owner calls the first room (empty: the label).
	Name string
	// Creating are further rooms the relay may have been asked for and whose
	// creation is not finished: the ID is stored before the relay is asked, so
	// that asking again makes no second room.
	Creating []PendingRoom
}

// PendingRoom is a further room that is being created.
type PendingRoom struct {
	Room e2e.RoomID
	Name string
}

// ErrDamaged: the file is there and is not a relay list this version can read.
var ErrDamaged = errors.New("relaystore: damaged file")

// SubRoom is one further room of a relay.
type SubRoom struct {
	Room e2e.RoomID
	// Key is the room's public key.
	Key [32]byte
	// Name is for the owner's app alone: the relay never gets it.
	Name string
}

// Bounds of the further rooms.
const (
	// MaxSubRooms is how many further rooms one relay can have (a relay holds at
	// most 32 rooms, the first included).
	MaxSubRooms = 31
	// MaxRoomName bounds a room's name in bytes.
	MaxRoomName = 64
)

// Further returns the further room with this room ID.
func (r Relay) Further(room e2e.RoomID) (SubRoom, bool) {
	for _, s := range r.Rooms {
		if s.Room == room {
			return s, true
		}
	}
	return SubRoom{}, false
}

// ID is the stable identifier of the relay (its key in hex).
func (r Relay) ID() string { return hex.EncodeToString(r.Key[:]) }

// Address returns the relay's address as the client wants it.
func (r Relay) Address() *relaywire.Address {
	return &relaywire.Address{Key: r.Key, Candidates: append([]netip.AddrPort(nil), r.Candidates...)}
}

type fileJSON struct {
	Version int         `json:"version"`
	Relays  []relayJSON `json:"relays"`
	// Reserved is a RelayMove version no one has been given yet, per relay.
	Reserved map[string]uint32 `json:"reservedMoves,omitempty"`
}

type relayJSON struct {
	Addr       string    `json:"addr"`
	Room       string    `json:"room"`
	Label      string    `json:"label"`
	Claimed    time.Time `json:"claimed"`
	Move       string    `json:"move,omitempty"`
	Announcing bool      `json:"announcing,omitempty"`
	Rooms      []subJSON `json:"rooms,omitempty"`
	Name       string    `json:"name,omitempty"`
	Creating   []subJSON `json:"creating,omitempty"`
}

type subJSON struct {
	Room string `json:"room"`
	Key  string `json:"key,omitempty"`
	Name string `json:"name,omitempty"`
}

// Store is safe for concurrent use.
type Store struct {
	mu       sync.Mutex
	path     string
	relays   map[[32]byte]Relay
	reserved map[[32]byte]uint32 // stored: no version below it has been handed out... see NextMoveVersion
	next     map[[32]byte]uint32 // last version handed out
}

// Open loads the file (a missing file is an empty store, a damaged one is an
// error and is never overwritten). An empty path gives a store in memory.
func Open(path string) (*Store, error) {
	s := &Store{path: path, relays: map[[32]byte]Relay{}, reserved: map[[32]byte]uint32{}, next: map[[32]byte]uint32{}}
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
	if len(data) > maxFile {
		return nil, fmt.Errorf("%w: too large", ErrDamaged)
	}
	var f fileJSON
	if err := json.Unmarshal(data, &f); err != nil || f.Version != 1 || len(f.Relays) > MaxRelays {
		return nil, ErrDamaged
	}
	for _, j := range f.Relays {
		a, err := relaywire.DecodeAddress(j.Addr)
		if err != nil {
			return nil, ErrDamaged
		}
		r := Relay{Addr: j.Addr, Key: a.Key, Candidates: a.Candidates, Label: j.Label, Claimed: j.Claimed, Announcing: j.Announcing, Name: j.Name}
		rb, err := hex.DecodeString(j.Room)
		if err != nil || len(rb) != len(r.Room) {
			return nil, ErrDamaged
		}
		copy(r.Room[:], rb)
		if j.Move != "" {
			if r.Move, err = hex.DecodeString(j.Move); err != nil {
				return nil, ErrDamaged
			}
		}
		for _, sj := range j.Rooms {
			var sub SubRoom
			id, err := hex.DecodeString(sj.Room)
			if err != nil || len(id) != len(sub.Room) {
				return nil, ErrDamaged
			}
			key, err := hex.DecodeString(sj.Key)
			if err != nil || len(key) != len(sub.Key) {
				return nil, ErrDamaged
			}
			copy(sub.Room[:], id)
			copy(sub.Key[:], key)
			sub.Name = sj.Name
			r.Rooms = append(r.Rooms, sub)
		}
		for _, sj := range j.Creating {
			p := PendingRoom{Name: sj.Name}
			id, err := hex.DecodeString(sj.Room)
			if err != nil || len(id) != len(p.Room) {
				return nil, ErrDamaged
			}
			copy(p.Room[:], id)
			r.Creating = append(r.Creating, p)
		}
		if s.checkRoomsLocked(r) != nil {
			return nil, ErrDamaged
		}
		s.relays[r.Key] = r
	}
	for id, v := range f.Reserved {
		b, err := hex.DecodeString(id)
		if err != nil || len(b) != 32 {
			return nil, ErrDamaged
		}
		var k [32]byte
		copy(k[:], b)
		s.reserved[k], s.next[k] = v, v // everything below the stored number may have been used
	}
	return s, nil
}

// List returns the relays, newest claim first.
func (s *Store) List() []Relay {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Relay, 0, len(s.relays))
	for _, r := range s.relays {
		out = append(out, clone(r))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Claimed.After(out[j].Claimed) })
	return out
}

func clone(r Relay) Relay {
	r.Candidates = append([]netip.AddrPort(nil), r.Candidates...)
	r.Move = bytes.Clone(r.Move)
	r.Rooms = slices.Clone(r.Rooms)
	r.Creating = slices.Clone(r.Creating)
	return r
}

// checkRoomsLocked checks the further rooms of r. A room's ID names its folder
// and its key is what preferences are kept under, so neither may be that of
// another room of any relay.
func (s *Store) checkRoomsLocked(r Relay) error {
	bad := errors.New("relaystore: invalid room list")
	if len(r.Rooms)+len(r.Creating) > MaxSubRooms || len(r.Name) > MaxRoomName {
		return bad
	}
	ids := map[e2e.RoomID]bool{{}: true, r.Room: true}
	keys := map[[32]byte]bool{{}: true, r.Key: true}
	for k, o := range s.relays {
		if k == r.Key {
			continue
		}
		ids[o.Room], keys[o.Key] = true, true
		for _, sub := range o.Rooms {
			ids[sub.Room], keys[sub.Key] = true, true
		}
	}
	for _, sub := range r.Rooms {
		if ids[sub.Room] || keys[sub.Key] || len(sub.Name) > MaxRoomName {
			return bad
		}
		ids[sub.Room], keys[sub.Key] = true, true
	}
	for _, p := range r.Creating {
		if ids[p.Room] || len(p.Name) > MaxRoomName {
			return bad
		}
		ids[p.Room] = true
	}
	return nil
}

// Get returns the relay with this key.
func (s *Store) Get(key [32]byte) (Relay, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.relays[key]
	return clone(r), ok
}

// ByID returns the relay with this ID (see Relay.ID).
func (s *Store) ByID(id string) (Relay, bool) {
	b, err := hex.DecodeString(id)
	if err != nil || len(b) != 32 {
		return Relay{}, false
	}
	return s.Get([32]byte(b))
}

// Upsert adds or replaces a relay.
func (s *Store) Upsert(r Relay) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, had := s.relays[r.Key]
	if !had && len(s.relays) >= MaxRelays {
		return fmt.Errorf("relaystore: at most %d relays", MaxRelays)
	}
	if err := s.checkRoomsLocked(r); err != nil {
		return err
	}
	s.relays[r.Key] = clone(r)
	if err := s.saveLocked(); err != nil {
		if had {
			s.relays[r.Key] = old
		} else {
			delete(s.relays, r.Key)
		}
		return err
	}
	return nil
}

// Update changes a saved relay in one step, so that two changes made at the same
// time cannot undo each other. An error of f, or of saving, changes nothing.
func (s *Store) Update(key [32]byte, f func(*Relay) error) (Relay, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.relays[key]
	if !ok {
		return Relay{}, errors.New("relaystore: unknown relay")
	}
	n := clone(old)
	if err := f(&n); err != nil {
		return Relay{}, err
	}
	n.Key = key
	if err := s.checkRoomsLocked(n); err != nil {
		return Relay{}, err
	}
	s.relays[key] = clone(n)
	if err := s.saveLocked(); err != nil {
		s.relays[key] = old
		return Relay{}, err
	}
	return n, nil
}

// Remove forgets a relay (the relay itself is not told).
func (s *Store) Remove(key [32]byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.relays[key]
	if !ok {
		return nil
	}
	delete(s.relays, key)
	if err := s.saveLocked(); err != nil {
		s.relays[key] = old
		return err
	}
	return nil
}

// NextMoveVersion returns the next RelayMove version for the relay, greater
// than every one handed out before, also across crashes (the stored number is
// always ahead of what was handed out).
func (s *Store) NextMoveVersion(key [32]byte) (uint32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.relays[key]; !ok {
		return 0, errors.New("relaystore: unknown relay")
	}
	if s.next[key] >= 1<<31 {
		return 0, errors.New("relaystore: counter exhausted")
	}
	if s.next[key]+1 >= s.reserved[key] {
		prev := s.reserved[key]
		s.reserved[key] = s.next[key] + moveStep
		if err := s.saveLocked(); err != nil {
			s.reserved[key] = prev
			return 0, err
		}
	}
	s.next[key]++
	return s.next[key], nil
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	f := fileJSON{Version: 1, Reserved: map[string]uint32{}}
	for _, r := range s.relays {
		j := relayJSON{Addr: r.Addr, Room: hex.EncodeToString(r.Room[:]), Label: r.Label, Claimed: r.Claimed.UTC(), Announcing: r.Announcing}
		if len(r.Move) > 0 {
			j.Move = hex.EncodeToString(r.Move)
		}
		for _, sub := range r.Rooms {
			j.Rooms = append(j.Rooms, subJSON{Room: hex.EncodeToString(sub.Room[:]), Key: hex.EncodeToString(sub.Key[:]), Name: sub.Name})
		}
		j.Name = r.Name
		for _, p := range r.Creating {
			j.Creating = append(j.Creating, subJSON{Room: hex.EncodeToString(p.Room[:]), Name: p.Name})
		}
		f.Relays = append(f.Relays, j)
	}
	for k, v := range s.reserved {
		f.Reserved[hex.EncodeToString(k[:])] = v
	}
	sort.Slice(f.Relays, func(i, j int) bool { return f.Relays[i].Addr < f.Relays[j].Addr })
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(s.path, data, 0o600)
}
