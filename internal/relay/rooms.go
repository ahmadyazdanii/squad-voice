package relay

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"squadvoice/internal/proto"
	"squadvoice/internal/server"
)

// roomLock is a mutex that is a channel: it is held across disk writes, and a
// goroutine that waits for a channel, unlike one that waits for a sync.Mutex, is
// seen as blocked by a test on virtual time.
type roomLock chan struct{}

func (l roomLock) Lock()   { l <- struct{}{} }
func (l roomLock) Unlock() { <-l }

// The rooms of a running relay. The first room is the relay key's: it is claimed,
// it is where the owner is, and it lasts as long as the relay does. The others
// are made and deleted with the methods here, by the owner of the first.

// Errors of the room methods.
var (
	ErrNoOwner       = errors.New("relay: the relay has no owner")
	ErrNoRoom        = errors.New("relay: no such room")
	ErrFirstRoom     = errors.New("relay: that is the first room, which stays")
	ErrTooManyRooms  = errors.New("relay: no more rooms")
	ErrRoomID        = errors.New("relay: that room ID cannot be used")
	ErrRoomCapacity  = errors.New("relay: a room holds 2 to 16 people")
	errRelayStopping = errors.New("relay: stopping")
	// errDeleted is a delete of a room that was deleted before: still "no such
	// room", but one the owner's repeated request is answered OK for.
	errDeleted = fmt.Errorf("%w: it was deleted", ErrNoRoom)
)

// RoomInfo is what a relay tells its owner about a room. It holds no name: the
// relay has none.
type RoomInfo struct {
	ID              [8]byte
	Key             [32]byte // the public key
	First           bool
	Members         int
	Waiting         int
	RegistryVersion uint32
	RulesVersion    uint32
}

type room struct {
	name string // directory
	id   [8]byte
	key  [32]byte
	srv  *server.Server
	seat *muxRoom
}

func (r *room) close(m *mux) {
	m.remove(r.seat) // silent from here on
	r.srv.RelayClose()
	r.srv.Abort()
}

type roomSet struct {
	mux      *mux
	st       *Store
	log      *slog.Logger
	first    *server.Server
	firstKey [32]byte
	// start starts the server of a room on the seat of a key.
	start      func(key proto.Keypair, store server.RelayStore, rel server.RelayConfig) (*server.Server, *muxRoom, error)
	maxRooms   int
	maxMembers int // the operator's cap on every room

	// mu guards what follows. No datagram ever waits for it.
	mu   roomLock
	list []*room // the rooms besides the first
	// generation counts the changes of list, so that the pages of a room list
	// that was asked for in parts can be told apart.
	generation uint32
	retired    [][8]byte
	// resetting stays set while a reset of the owner has not gone through: no new
	// room may appear under an owner who is being forgotten.
	resetting, stopped bool
}

func (rs *roomSet) capacity(requested int) int {
	if rs.maxMembers != 0 {
		return min(requested, rs.maxMembers)
	}
	return requested
}

// open starts the server of a saved or new room. It gets no datagram yet.
func (rs *roomSet) open(st *RoomState, owner server.OwnerRecord) (*room, error) {
	owner.Room = st.ID
	srv, seat, err := rs.start(st.Key, roomStore{rs.st.sub(rs.st.roomDir(st.name))}, server.RelayConfig{
		Owner: &owner, Registry: st.Registry, Rules: st.Rules, Invites: st.Invites, Passes: st.Passes,
		MaxMembers: rs.capacity(st.MaxMembers),
	})
	if err != nil {
		return nil, err
	}
	return &room{name: st.name, id: st.ID, key: st.Key.Public, srv: srv, seat: seat}, nil
}

// create makes a room with the given ID and returns its public key. Asking for a
// room that exists answers with its key and changes nothing. capacity 0 means the
// largest. by, unless nil, is the key of the owner who asks: it must still be the
// owner when the room is made.
func (rs *roomSet) create(by *[32]byte, id [8]byte, capacity int) (key [32]byte, err error) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.stopped {
		return key, errRelayStopping
	}
	owner, ok := rs.first.RelayOwner()
	if !ok || rs.resetting || (by != nil && *by != owner.X25519) {
		return key, ErrNoOwner
	}
	if id == ([8]byte{}) || id == owner.Room || slices.Contains(rs.retired, id) {
		return key, ErrRoomID
	}
	for _, r := range rs.list {
		if r.id == id {
			return r.key, nil
		}
	}
	if capacity == 0 {
		capacity = server.MaxUsers
	}
	if capacity < 2 || capacity > server.MaxUsers {
		return key, ErrRoomCapacity
	}
	// Every ID on the list is one that a delete will need a place for.
	if len(rs.list)+1 >= rs.maxRooms || len(rs.retired)+len(rs.list) >= maxRetired {
		return key, ErrTooManyRooms
	}
	kp, err := proto.GenerateKeypair()
	if err != nil {
		return key, err
	}
	name, err := rs.st.createRoom(&owner, kp, id, capacity)
	if err != nil {
		return key, err
	}
	r, err := rs.open(&RoomState{name: name, Key: kp, ID: id, MaxMembers: capacity}, owner)
	if err != nil {
		if gone, _ := rs.st.unlinkRoom(name); gone {
			_ = rs.st.eraseRoom(name)
		}
		return key, err
	}
	rs.list = append(rs.list, r)
	rs.generation++
	rs.mux.add(r.seat)
	rs.log.Info("room created", "rooms", len(rs.list)+1)
	return r.key, nil
}

// delete removes a room for good: its members are sent away, it answers nothing
// more, its key is erased, and its ID is never used again. by is as for create.
func (rs *roomSet) delete(by *[32]byte, id [8]byte) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.stopped {
		return errRelayStopping
	}
	o, ok := rs.first.RelayOwner()
	if by != nil && (!ok || rs.resetting || *by != o.X25519) {
		return ErrNoOwner
	}
	if ok && o.Room == id {
		return ErrFirstRoom
	}
	i := slices.IndexFunc(rs.list, func(r *room) bool { return r.id == id })
	if i < 0 {
		if slices.Contains(rs.retired, id) {
			return errDeleted
		}
		return ErrNoRoom
	}
	r := rs.list[i]
	// The ID is retired before the room goes: a crash in between must not leave
	// an ID that is free again.
	if !slices.Contains(rs.retired, id) {
		retired := append(slices.Clone(rs.retired), id)
		if err := rs.st.saveRetired(retired); err != nil {
			return err
		}
		rs.retired = retired
	}
	gone, err := rs.st.unlinkRoom(r.name)
	if !gone {
		return err
	}
	r.close(rs.mux)
	rs.list = slices.Delete(rs.list, i, i+1)
	rs.generation++
	rs.log.Info("room deleted", "rooms", len(rs.list)+1)
	return errors.Join(err, rs.st.eraseRoom(r.name))
}

// info lists the rooms and the generation of that list; none without an owner, or
// when by (as for create) is not the owner.
func (rs *roomSet) info(by *[32]byte) ([]RoomInfo, uint32) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	owner, ok := rs.first.RelayOwner()
	if !ok || (by != nil && *by != owner.X25519) {
		return nil, 0
	}
	of := func(id [8]byte, key [32]byte, srv *server.Server) RoomInfo {
		in := srv.RelayInfo()
		return RoomInfo{ID: id, Key: key, Members: in.Members, Waiting: in.Waiting,
			RegistryVersion: in.RegistryVersion, RulesVersion: in.RulesVersion}
	}
	out := []RoomInfo{of(owner.Room, rs.firstKey, rs.first)}
	out[0].First = true
	for _, r := range rs.list {
		out = append(out, of(r.id, r.key, r.srv))
	}
	return out, rs.generation
}

// totals is the counts of all rooms together.
func (rs *roomSet) totals() (in server.RelayInfo, rooms int) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	in = rs.first.RelayInfo()
	for _, r := range rs.list {
		o := r.srv.RelayInfo()
		in.OwnerHere = in.OwnerHere || o.OwnerHere
		in.Members += o.Members
		in.Waiting += o.Waiting
		in.Invites += o.Invites
		in.Passes += o.Passes
	}
	return in, len(rs.list) + 1
}

func (rs *roomSet) closeAllLocked() {
	for _, r := range rs.list {
		r.close(rs.mux)
	}
	rs.list = nil
	rs.generation++
}

// reset closes every room besides the first and then runs apply, which forgets
// the owner in the first. No room can be made in between.
func (rs *roomSet) reset(apply func() error) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.resetting = true
	rs.closeAllLocked()
	if err := apply(); err != nil {
		return err
	}
	rs.resetting = false
	return nil
}

// stop stops every room (abort: without a goodbye) and then the sockets.
func (rs *roomSet) stop(abort bool) {
	rs.mu.Lock()
	rs.stopped = true
	list := rs.list
	rs.mu.Unlock()
	stop := (*server.Server).Stop
	if abort {
		stop = (*server.Server).Abort
	}
	stop(rs.first)
	for _, r := range list {
		stop(r.srv)
	}
	rs.mux.close()
}

// CreateRoom makes a room of this relay's owner and returns its public key; see
// docs/14. capacity 0 means the largest.
func (r *Running) CreateRoom(id [8]byte, capacity int) ([32]byte, error) {
	return r.rooms.create(nil, id, capacity)
}

// DeleteRoom removes a room for good. An error after the room is gone means that
// its files are not erased yet; the next start erases them.
func (r *Running) DeleteRoom(id [8]byte) error { return r.rooms.delete(nil, id) }

// ListRooms returns the rooms, the first one first; none while the relay has no
// owner.
func (r *Running) ListRooms() []RoomInfo {
	list, _ := r.rooms.info(nil)
	return list
}

// RoomServer is the forwarder of the room with this public key (nil: no such
// room), for the program that runs the relay and for tests.
func (r *Running) RoomServer(key [32]byte) *server.Server {
	rs := r.rooms
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if key == rs.firstKey {
		return rs.first
	}
	for _, ro := range rs.list {
		if ro.key == key {
			return ro.srv
		}
	}
	return nil
}
