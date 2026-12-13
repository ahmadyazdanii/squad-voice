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
	// Reserved is a value no handed out epoch has reached yet.
	Reserved uint32 `json:"reserved"`
}

// State is the persisted state of one host. It is safe for concurrent use.
type State struct {
	mu       sync.Mutex
	path     string
	room     e2e.RoomID
	reserved uint32 // stored on disk: every epoch handed out is below it
	next     uint32 // last epoch handed out
}

// Open loads the state in dir, or makes a new room ID and counter. An empty dir
// gives a state that lives in memory only (tests).
func Open(dir string) (*State, error) {
	s := &State{}
	if dir != "" {
		s.path = filepath.Join(dir, fileName)
		data, err := os.ReadFile(s.path)
		switch {
		case err == nil:
			var f file
			if json.Unmarshal(data, &f) != nil {
				return nil, errors.New("roomstate: corrupt file")
			}
			b, err := hex.DecodeString(f.Room)
			if err != nil || len(b) != len(s.room) || f.Version != 1 {
				return nil, errors.New("roomstate: corrupt file")
			}
			copy(s.room[:], b)
			s.reserved, s.next = f.Reserved, f.Reserved
			return s, nil
		case !errors.Is(err, os.ErrNotExist):
			return nil, err
		}
	}
	if _, err := rand.Read(s.room[:]); err != nil {
		return nil, err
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

func (s *State) save() error {
	if s.path == "" {
		return nil
	}
	data, err := json.Marshal(file{Version: 1, Room: hex.EncodeToString(s.room[:]), Reserved: s.reserved})
	if err != nil {
		return err
	}
	return atomicfile.Write(s.path, data, 0o600)
}

// Next returns the next epoch, greater than every one this room has ever
// handed out. The stored counter is advanced ahead of the epoch it returns, so
// the epoch is safe even if the process dies right after.
func (s *State) Next() (uint32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.next == ^uint32(0) {
		return 0, errors.New("roomstate: epoch counter exhausted")
	}
	if s.next+1 >= s.reserved {
		prev := s.reserved
		s.reserved = s.next + epochStep
		if s.reserved < s.next {
			s.reserved = ^uint32(0)
		}
		if err := s.save(); err != nil {
			s.reserved = prev
			return 0, err
		}
	}
	s.next++
	return s.next, nil
}
