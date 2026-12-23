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
	"squadvoice/internal/e2e"
)

// MaxRooms bounds the saved rooms.
const MaxRooms = 64

// Room is a saved host for one-click rejoin as a member.
type Room struct {
	HostKey    [32]byte // the forwarder's X25519 key
	Label      string
	Candidates []netip.AddrPort
	LastJoined time.Time
	// What the member pins about the room authority, learned from the invite
	// that first brought it here: the host's signing key and device key, and the
	// room ID. A room saved by protocol v1 has none of them (see Pinned).
	HostSign   [32]byte
	HostDevice [32]byte
	RoomID     e2e.RoomID
	// Relay: the room lives on a private relay (HostKey is the relay's key and
	// Candidates are its addresses). Registry and Rules are the newest owner-signed
	// documents this member holds, Pass its own guest pass, MoveVersion the
	// version of the newest RelayMove it accepted (docs/02 2.15).
	Relay           bool
	Registry, Rules []byte
	Pass            []byte
	MoveVersion     uint32
	// NameDoc is the newest owner-signed name of the room (docs/14, 14.14). Label
	// is something else: what this member's app calls the room.
	NameDoc []byte
}

// Pinned reports whether the room carries the keys protocol v2 needs.
func (r Room) Pinned() bool {
	return r.HostSign != ([32]byte{}) && r.HostDevice != ([32]byte{})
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
	HostSign   string    `json:"hostSign,omitempty"`
	HostDevice string    `json:"hostDevice,omitempty"`
	RoomID     string    `json:"roomID,omitempty"`
	Relay      bool      `json:"relay,omitempty"`
	Registry   string    `json:"registry,omitempty"`
	Rules      string    `json:"rules,omitempty"`
	Pass       string    `json:"pass,omitempty"`
	MoveVer    uint32    `json:"moveVersion,omitempty"`
	NameDoc    string    `json:"nameDoc,omitempty"`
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
		r := Room{Label: j.Label, LastJoined: j.LastJoined, Relay: j.Relay, MoveVersion: j.MoveVer}
		copy(r.HostKey[:], b)
		for _, f := range []struct {
			dst *[]byte
			src string
		}{{&r.Registry, j.Registry}, {&r.Rules, j.Rules}, {&r.Pass, j.Pass}, {&r.NameDoc, j.NameDoc}} {
			if f.src == "" {
				continue
			}
			d, err := hex.DecodeString(f.src)
			if err != nil || len(d) > 16<<10 {
				return nil, errors.New("rooms: corrupt file")
			}
			*f.dst = d
		}
		if !decodeHex(r.HostSign[:], j.HostSign) || !decodeHex(r.HostDevice[:], j.HostDevice) || !decodeHex(r.RoomID[:], j.RoomID) {
			return nil, errors.New("rooms: corrupt file")
		}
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

// Upsert adds or updates a room. An empty label keeps the existing one. For the
// same owner and room (same signing key, device key and room ID) the documents
// never go back: a Registry or Rules that is older than the saved one, or empty,
// does not replace it, and MoveVersion never gets lower; this is decided under
// the store's lock, so a writer that read the room a moment ago cannot lose a
// newer document that was saved in between. A room of another owner or with
// another room ID replaces everything. A Pass is taken as given: it is cleared
// on purpose when it ends.
func (rs *RoomStore) Upsert(r Room) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return rs.upsertLocked(r)
}

// Update changes the saved room for host with f, as one step under the store's
// lock (see Upsert for what a change may not undo). A room that is not saved is
// left alone.
func (rs *RoomStore) Update(host [32]byte, f func(r *Room)) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	r, ok := rs.rooms[host]
	if !ok {
		return nil
	}
	r.Candidates = append([]netip.AddrPort(nil), r.Candidates...)
	f(&r)
	r.HostKey = host
	return rs.upsertLocked(r)
}

func (rs *RoomStore) upsertLocked(r Room) error {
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
	if had && old.Pinned() && old.HostSign == r.HostSign && old.HostDevice == r.HostDevice && old.RoomID == r.RoomID {
		r.Registry = newerDocument(old.Registry, r.Registry, e2e.PeekRegistryVersion)
		r.Rules = newerDocument(old.Rules, r.Rules, e2e.PeekRulesVersion)
		r.MoveVersion = max(old.MoveVersion, r.MoveVersion)
		r.NameDoc = newerDocument(old.NameDoc, r.NameDoc, e2e.PeekRoomNameVersion)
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

// newerDocument returns the signed document that has the higher version: held is
// kept when offered is empty, unreadable or older.
func newerDocument(held, offered []byte, version func([]byte) (uint32, bool)) []byte {
	if len(offered) == 0 {
		return held
	}
	nv, ok := version(offered)
	if !ok {
		return held
	}
	if hv, ok := version(held); ok && nv < hv {
		return held
	}
	return offered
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
		j := roomJSON{HostKey: r.ID(), Label: r.Label, LastJoined: r.LastJoined, Relay: r.Relay, MoveVer: r.MoveVersion,
			Registry: hex.EncodeToString(r.Registry), Rules: hex.EncodeToString(r.Rules), Pass: hex.EncodeToString(r.Pass),
			NameDoc: hex.EncodeToString(r.NameDoc)}
		if r.Pinned() {
			j.HostSign, j.HostDevice, j.RoomID = hex.EncodeToString(r.HostSign[:]), hex.EncodeToString(r.HostDevice[:]), hex.EncodeToString(r.RoomID[:])
		}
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

// decodeHex fills dst from the hex string s; an empty s leaves dst zero (a room
// saved by protocol v1).
func decodeHex(dst []byte, s string) bool {
	if s == "" {
		return true
	}
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != len(dst) {
		return false
	}
	copy(dst, b)
	return true
}
