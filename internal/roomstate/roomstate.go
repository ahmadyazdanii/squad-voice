// Package roomstate stores what a host must keep across restarts so that the
// room it signs member lists for stays one room: the room ID it chose once, and
// the epoch counter of the member lists. The counter only ever goes up, even
// across a crash, so no member's tracker sees an epoch go back (see
// docs/11-e2e-and-relay.md, section 11.6). The file holds no secret.
package roomstate

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"squadvoice/internal/atomicfile"
	"squadvoice/internal/e2e"
)

const fileName = "room.json"

// epochStep is how far ahead of the epochs handed out the stored counter is. A
// crash between handing out an epoch and storing it can then never repeat an
// epoch; the counter just skips ahead.
const epochStep = 16

type file struct {
	Version int    `json:"version"`
	Room    string `json:"room"`
	// Reserved is a value no handed out epoch has reached yet; RegistryReserved
	// and RulesReserved are the same for the version numbers of the signed
	// member registry and room rules.
	Reserved         uint32 `json:"reserved"`
	RegistryReserved uint32 `json:"registryReserved,omitempty"`
	RulesReserved    uint32 `json:"rulesReserved,omitempty"`
	// PassReserved is the same for the issue numbers of guest passes.
	PassReserved uint32 `json:"passReserved,omitempty"`
	// NameReserved is the same for the version of the signed room name.
	NameReserved uint32 `json:"nameReserved,omitempty"`
}

// counter hands out strictly increasing numbers. The stored value is always
// ahead of the numbers handed out.
type counter struct {
	reserved uint32 // stored on disk: every number handed out is below it
	next     uint32 // last number handed out
}

// State is the persisted state of one host. It is safe for concurrent use.
type State struct {
	mu   sync.Mutex
	path string
	room e2e.RoomID
	// epoch counts the member list epochs, reg and rules the versions of the
	// signed registry and rules.
	epoch, reg, rules counter
	// pass counts the issue numbers of guest passes.
	pass counter
	// name counts the versions of the signed room name.
	name counter
}

// Open loads the state in dir, or makes a new room ID and counter. An empty dir
// gives a state that lives in memory only (tests).
func Open(dir string) (*State, error) {
	if dir != "" {
		s, err := Load(dir)
		if !errors.Is(err, os.ErrNotExist) {
			return s, err
		}
	}
	var room e2e.RoomID
	if _, err := rand.Read(room[:]); err != nil {
		return nil, err
	}
	return create(dir, room)
}

// Load is Open for a room that exists: a missing file is an error.
func Load(dir string) (*State, error) {
	s := &State{path: filepath.Join(dir, fileName)}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return nil, err
	}
	var f file
	if json.Unmarshal(data, &f) != nil {
		return nil, errors.New("roomstate: corrupt file")
	}
	b, err := hex.DecodeString(f.Room)
	if err != nil || len(b) != len(s.room) || f.Version != 1 {
		return nil, errors.New("roomstate: corrupt file")
	}
	copy(s.room[:], b)
	s.epoch = counter{f.Reserved, f.Reserved}
	s.reg = counter{f.RegistryReserved, f.RegistryReserved}
	s.rules = counter{f.RulesReserved, f.RulesReserved}
	s.pass = counter{f.PassReserved, f.PassReserved}
	s.name = counter{f.NameReserved, f.NameReserved}
	return s, nil
}

// Create writes the state of a new room with the given ID into dir.
func Create(dir string, room e2e.RoomID) error {
	_, err := create(dir, room)
	return err
}

func create(dir string, room e2e.RoomID) (*State, error) {
	s := &State{room: room}
	if dir != "" {
		s.path = filepath.Join(dir, fileName)
	}
	if err := s.save(); err != nil {
		return nil, err
	}
	return s, nil
}

// Room returns the room ID.
func (s *State) Room() e2e.RoomID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.room
}

// Last returns the last epoch handed out (0: none).
func (s *State) Last() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.epoch.next
}

// Adopt makes room the room ID and raises the epoch counter to at least
// floor: a host that resumes after an update restart carries both in its resume
// state, so the room continues with a higher epoch even if this file was lost.
// It never lowers anything.
func (s *State) Adopt(room e2e.RoomID, floor uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	oldRoom, oldEpoch := s.room, s.epoch
	if room != (e2e.RoomID{}) {
		s.room = room
	}
	if floor > s.epoch.next {
		s.epoch.next = floor
	}
	if s.epoch.reserved <= s.epoch.next {
		s.epoch.reserved = s.epoch.next + epochStep
	}
	if s.room == oldRoom && s.epoch == oldEpoch {
		return nil
	}
	if err := s.save(); err != nil {
		s.room, s.epoch = oldRoom, oldEpoch
		return err
	}
	return nil
}

// AdoptVersions raises the registry and rules version counters to at least the
// given numbers (the versions of documents carried in a resume state).
func (s *State) AdoptVersions(registry, rules uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	oldReg, oldRules := s.reg, s.rules
	for _, p := range []struct {
		c *counter
		v uint32
	}{{&s.reg, registry}, {&s.rules, rules}} {
		if p.v > p.c.next {
			p.c.next = p.v
		}
		if p.c.reserved <= p.c.next {
			p.c.reserved = p.c.next + epochStep
		}
	}
	if s.reg == oldReg && s.rules == oldRules {
		return nil
	}
	if err := s.save(); err != nil {
		s.reg, s.rules = oldReg, oldRules
		return err
	}
	return nil
}

// AdoptNameVersion is AdoptVersions for the signed room name. A version that
// ran before 2.2 rewrites this file without the counter.
func (s *State) AdoptNameVersion(v uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.name
	if v > s.name.next {
		s.name.next = v
	}
	if s.name.reserved <= s.name.next {
		s.name.reserved = s.name.next + epochStep
	}
	if s.name == old {
		return nil
	}
	if err := s.save(); err != nil {
		s.name = old
		return err
	}
	return nil
}

func (s *State) save() error {
	if s.path == "" {
		return nil
	}
	data, err := json.Marshal(file{Version: 1, Room: hex.EncodeToString(s.room[:]), Reserved: s.epoch.reserved,
		RegistryReserved: s.reg.reserved, RulesReserved: s.rules.reserved, PassReserved: s.pass.reserved, NameReserved: s.name.reserved})
	if err != nil {
		return err
	}
	return atomicfile.Write(s.path, data, 0o600)
}

// take hands out the next number of c, advancing the stored counter ahead of it
// first, so the number is safe even if the process dies right after.
func (s *State) take(c *counter) (uint32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.next == ^uint32(0) {
		return 0, errors.New("roomstate: counter exhausted")
	}
	if c.next+1 >= c.reserved {
		prev := c.reserved
		c.reserved = c.next + epochStep
		if c.reserved < c.next {
			c.reserved = ^uint32(0)
		}
		if err := s.save(); err != nil {
			c.reserved = prev
			return 0, err
		}
	}
	c.next++
	return c.next, nil
}

// Next returns the next member list epoch, greater than every one this room has
// ever handed out.
func (s *State) Next() (uint32, error) { return s.take(&s.epoch) }

// NextRegistryVersion returns the next version of the signed registry.
func (s *State) NextRegistryVersion() (uint32, error) { return s.take(&s.reg) }

// NextRulesVersion returns the next version of the signed rules.
func (s *State) NextRulesVersion() (uint32, error) { return s.take(&s.rules) }

// NextNameVersion returns the next version of the signed room name.
func (s *State) NextNameVersion() (uint32, error) { return s.take(&s.name) }

// NextPassIssue returns the next issue number of a guest pass (1 or more, above
// every number this room has ever handed out). The counter is stored ahead of
// use, so a crash can never repeat a number.
func (s *State) NextPassIssue() (uint32, error) { return s.take(&s.pass) }

// LastPassIssue returns the highest issue number that may have been handed out
// (after a restart: the stored value, which is above every number handed out
// before it). The next pass gets a higher number.
func (s *State) LastPassIssue() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pass.next
}
