package client

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"sort"
	"sync"
	"time"

	"squadvoice/internal/atomicfile"
)

// MaxRooms bounds the saved rooms.
const MaxRooms = 64

// Room is a saved host for one-click rejoin as a member.
type Room struct {
	HostKey    [32]byte
	Label      string
	Candidates []netip.AddrPort
	LastJoined time.Time
}

// ID is a stable identifier for the room (the host key in hex).
func (r Room) ID() string { return hex.EncodeToString(r.HostKey[:]) }

type roomFile struct {
	Version int        `json:"version"`
	Rooms   []roomJSON `json:"rooms"`
}

type roomJSON struct {
	HostKey    string    `json:"hostKey"`
	Label      string    `json:"label"`
	Candidates []string  `json:"candidates"`
	LastJoined time.Time `json:"lastJoined"`
}

// RoomStore persists rooms.json. Safe for concurrent use.
type RoomStore struct {
	mu    sync.Mutex
	path  string
	rooms map[[32]byte]Room
}

// OpenRoomStore loads rooms.json (a missing file is an empty store, a corrupt
// one is an error). An empty path gives an in-memory store.
func OpenRoomStore(path string) (*RoomStore, error) {
	rs := &RoomStore{path: path, rooms: map[[32]byte]Room{}}
	if path == "" {
		return rs, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return rs, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) > 4<<20 {
		return nil, errors.New("rooms: file too large")
	}
	var f roomFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("rooms: corrupt file: %w", err)
	}
	for _, j := range f.Rooms {
		b, err := hex.DecodeString(j.HostKey)
		if err != nil || len(b) != 32 || len(rs.rooms) >= MaxRooms {
			return nil, errors.New("rooms: corrupt file")
		}
		r := Room{Label: j.Label, LastJoined: j.LastJoined}
		copy(r.HostKey[:], b)
		for _, c := range j.Candidates {
			ap, err := netip.ParseAddrPort(c)
			if err != nil {
				return nil, errors.New("rooms: corrupt file")
			}
			r.Candidates = append(r.Candidates, ap)
		}
		rs.rooms[r.HostKey] = r
	}
	return rs, nil
}

// List returns rooms, most recently joined first.
func (rs *RoomStore) List() []Room {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	out := make([]Room, 0, len(rs.rooms))
	for _, r := range rs.rooms {
		r.Candidates = append([]netip.AddrPort(nil), r.Candidates...)
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastJoined.After(out[j].LastJoined) })
	return out
}

// Get returns the room for a host key.
func (rs *RoomStore) Get(host [32]byte) (Room, bool) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	r, ok := rs.rooms[host]
	r.Candidates = append([]netip.AddrPort(nil), r.Candidates...)
	return r, ok
}

// Upsert adds or updates a room. An empty label keeps the existing one.
func (rs *RoomStore) Upsert(r Room) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	old, had := rs.rooms[r.HostKey]
	if !had && len(rs.rooms) >= MaxRooms {
		return errors.New("rooms: too many saved rooms")
	}
	if r.Label == "" {
		r.Label = old.Label
	}
	if r.Label == "" {
		r.Label = "Room " + r.ID()[:6]
	}
	rs.rooms[r.HostKey] = r
	if err := rs.saveLocked(); err != nil {
		if had {
			rs.rooms[r.HostKey] = old
		} else {
			delete(rs.rooms, r.HostKey)
		}
		return err
	}
	return nil
}

// Remove deletes a room.
func (rs *RoomStore) Remove(host [32]byte) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	old, ok := rs.rooms[host]
	if !ok {
		return nil
	}
	delete(rs.rooms, host)
	if err := rs.saveLocked(); err != nil {
		rs.rooms[host] = old
		return err
	}
	return nil
}

func (rs *RoomStore) saveLocked() error {
	if rs.path == "" {
		return nil
	}
	f := roomFile{Version: 1}
	for _, r := range rs.rooms {
		j := roomJSON{HostKey: r.ID(), Label: r.Label, LastJoined: r.LastJoined}
		for _, c := range r.Candidates {
			j.Candidates = append(j.Candidates, c.String())
		}
		f.Rooms = append(f.Rooms, j)
	}
	sort.Slice(f.Rooms, func(i, j int) bool { return f.Rooms[i].HostKey < f.Rooms[j].HostKey })
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(rs.path, data, 0o600)
}
