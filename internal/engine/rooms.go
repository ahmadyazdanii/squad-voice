package engine

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/hostroom"
	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaystore"
)

// The rooms of the owner's relays (docs/14, 14.6 and 14.13). Names are never
// sent to the relay and never logged; only the members of a room get its name,
// end to end (14.14).

// Errors of room management, with the text the UI shows.
var (
	ErrRoomCreationOff  = errors.New("This version cannot create further rooms.")
	ErrRoomName         = errors.New("A room needs a name.")
	ErrNoSuchRoom       = errors.New("That room is not saved.")
	ErrFirstRoomStays   = errors.New("The first room cannot be deleted. You can lock it or remove its members.")
	ErrLeaveRoomFirst   = errors.New("Leave the room first.")
	ErrTooManyRooms     = errors.New("This relay holds no more rooms.")
	ErrRelayNeedsUpdate = errors.New("The relay needs an update to manage rooms (or it no longer knows this PC as its owner).")
	ErrRelayNoAnswer    = errors.New("The relay does not answer. Wait for the connection and try again.")
	ErrRoomNotServed    = errors.New("Enter the room to do that.")
	ErrClosed           = errors.New("The app is closing.")
)

// RoomState is how the app reaches a room.
type RoomState int

// Room states.
const (
	RoomOff         RoomState = iota // the app does not watch rooms it is not in
	RoomHere                         // the owner is in it
	RoomConnecting                   // no answer yet
	RoomConnected                    // waiting people can be approved
	RoomUnreachable                  // the relay does not answer
	RoomNeedsUpdate                  // the relay is there and does not manage rooms for this PC
	RoomDamaged                      // the room's files on this PC cannot be used
)

// RoomSync is how what this PC holds compares with the relay's list of rooms.
// Nothing is ever deleted because of it.
type RoomSync int

// Comparison results.
const (
	RoomInSync      RoomSync = iota // or the relay's list is not known
	RoomNotHere                     // the relay has it, this PC knows nothing of it
	RoomGoneOnRelay                 // this PC has it, the relay does not
	RoomUnfinished                  // its creation did not finish: create it again with the same name
)

// RoomView is one room of a relay.
type RoomView struct {
	Relay string // RelayView.ID
	Room  e2e.RoomID
	// Name is the owner's name for it (empty for RoomNotHere).
	Name  string
	First bool
	// Here: the owner is in the room.
	Here    bool
	State   RoomState
	Sync    RoomSync
	Waiting int
	// Members is how many people a further room remembers: in this PC's store of
	// that room, or for RoomNotHere as the relay counts them. 0 for the first.
	Members int
	// UndoPending: a failed approval is not taken back on the relay yet.
	UndoPending bool
}

func (e *Engine) savedRelay(id string) (*relaystore.Store, relaystore.Relay, error) {
	rs, err := e.relayStore()
	if err != nil {
		return nil, relaystore.Relay{}, err
	}
	rel, ok := rs.ByID(id)
	if !ok {
		return nil, relaystore.Relay{}, ErrNoRelay
	}
	return rs, rel, nil
}

// roomName is the owner's name of a room.
func (e *Engine) roomName(relay [32]byte, room e2e.RoomID) string {
	rs, err := e.relayStore()
	if err != nil {
		return ""
	}
	rel, ok := rs.Get(relay)
	if !ok {
		return ""
	}
	if room == rel.Room {
		return firstName(rel)
	}
	sub, _ := rel.Further(room)
	return sub.Name
}

func firstName(rel relaystore.Relay) string {
	if rel.Name != "" {
		return rel.Name
	}
	return rel.Label
}

// hosted is the relay room the owner is in.
func (e *Engine) hosted() (roomRef, *relayHost) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.rh == nil {
		return roomRef{}, nil
	}
	return roomRef{e.rh.rel.Key, e.rh.room.ID()}, e.rh
}

// RelayRooms lists the rooms of a saved relay, the first one first.
func (e *Engine) RelayRooms(id string) ([]RoomView, error) {
	_, rel, err := e.savedRelay(id)
	if err != nil {
		return nil, err
	}
	here, rh := e.hosted()
	e.out.mu.Lock()
	list := e.out.listing[rel.Key]
	e.out.mu.Unlock()
	onRelay := map[e2e.RoomID]relayctl.Room{}
	for _, r := range list {
		onRelay[r.ID] = r
	}
	view := func(room e2e.RoomID, name string) RoomView {
		ref := roomRef{rel.Key, room}
		v := RoomView{Relay: id, Room: room, Name: name, First: room == rel.Room, Here: rh != nil && ref == here}
		entry, listed := onRelay[room]
		if list != nil && !listed && !v.First {
			v.Sync = RoomGoneOnRelay
		}
		v.Waiting = entry.Waiting
		if !v.First {
			if r, err := e.homes.Further(room); err == nil {
				v.Members = len(r.Members().List())
			}
		}
		o := e.outsideRoomOf(ref)
		switch {
		case v.Here:
			v.State, v.Waiting = RoomHere, len(rh.pending())
		case o == nil:
		case o.appr == nil:
			v.State = RoomDamaged
		case o.appr.Connected():
			v.State, v.Waiting = RoomConnected, o.appr.Waiting()
		default:
			switch err := o.appr.Err(); {
			case err == nil:
				v.State = RoomConnecting
			case errors.Is(err, relayctl.ErrNoManage), errors.Is(err, relayctl.ErrUpdateRequired):
				v.State = RoomNeedsUpdate
			default:
				v.State = RoomUnreachable
			}
		}
		if o != nil && o.room != nil {
			if _, err := o.room.Undos(); err != nil {
				v.State = RoomDamaged
			}
			v.UndoPending = len(e.undosOf(o.room, rel.Key)) > 0
		}
		return v
	}
	out := []RoomView{view(rel.Room, firstName(rel))}
	known := map[e2e.RoomID]bool{rel.Room: true}
	for _, sub := range rel.Rooms {
		known[sub.Room] = true
		out = append(out, view(sub.Room, sub.Name))
	}
	for _, p := range rel.Creating {
		known[p.Room] = true
		out = append(out, RoomView{Relay: id, Room: p.Room, Name: p.Name, Sync: RoomUnfinished})
	}
	for _, r := range list {
		if !known[r.ID] && !r.First {
			out = append(out, RoomView{Relay: id, Room: r.ID, Sync: RoomNotHere, Waiting: r.Waiting, Members: r.Members})
		}
	}
	return out, nil
}

// manage runs f with the one manage session of the relay's first room: the
// Approver's, or a short one of its own when there is none (the owner is in the
// first room).
func (e *Engine) manage(rel relaystore.Relay, f func(ctx context.Context, m *relayctl.Manager) error) error {
	l := e.mgmtLock(rel.Key)
	l.Lock()
	// An Approver that could not start meanwhile is started by the worker: here
	// opMu cannot be taken, the caller may hold a room lock.
	defer func() {
		l.Unlock()
		e.wakeOutside()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var m *relayctl.Manager
	if o := e.outsideRoomOf(roomRef{rel.Key, rel.Room}); o != nil {
		var err error
		if m, err = waitConnected(o); err != nil {
			return err
		}
	} else {
		ident, err := e.identity()
		if err != nil {
			return err
		}
		if m, err = relayctl.DialManage(ctx, e.dialConfig(rel, rel.Key, ident)); err != nil {
			return outsideErr(err)
		}
		defer m.Close()
	}
	err := f(ctx, m)
	if errors.Is(err, relayctl.ErrTooMany) {
		return ErrTooManyRooms
	}
	return outsideErr(err)
}

// RefreshRooms asks the relay for its list of rooms, for RelayRooms to compare
// with what is saved. It changes nothing on disk: a creation that did not finish
// stays so until CreateRoom is called again, which then makes no second room.
func (e *Engine) RefreshRooms(id string) error {
	if !e.beginJob() {
		return ErrClosed
	}
	defer e.out.wg.Done()
	_, rel, err := e.savedRelay(id)
	if err != nil {
		return err
	}
	var list []relayctl.Room
	if err := e.manage(rel, func(ctx context.Context, m *relayctl.Manager) (err error) {
		list, err = m.List(ctx)
		return err
	}); err != nil {
		return err
	}
	e.out.mu.Lock()
	e.out.listing[rel.Key] = list
	e.out.mu.Unlock()
	e.notify()
	return nil
}

func roomName(name string) (string, error) {
	name = proto.SanitizeText(name, proto.MaxNameBytes)
	if name == "" {
		return "", ErrRoomName
	}
	return name, nil
}

// CreateRoom makes a further room on a relay. Its ID is saved before the relay
// is asked, so that after a lost answer or a restart, creating a room of the
// same name finishes that one and makes no second room.
func (e *Engine) CreateRoom(id, name string) (e2e.RoomID, error) {
	var room e2e.RoomID
	if !e.opt.RoomCreation {
		return room, ErrRoomCreationOff
	}
	name, err := roomName(name)
	if err != nil {
		return room, err
	}
	if !e.beginJob() {
		return room, ErrClosed
	}
	defer e.out.wg.Done()
	rs, rel, err := e.savedRelay(id)
	if err != nil {
		return room, err
	}
	if _, err := rand.Read(room[:]); err != nil {
		return room, err
	}
	if rel, err = rs.Update(rel.Key, func(r *relaystore.Relay) error {
		if i := slices.IndexFunc(r.Creating, func(p relaystore.PendingRoom) bool { return p.Name == name }); i >= 0 {
			room = r.Creating[i].Room
			return nil
		}
		if len(r.Rooms)+len(r.Creating) >= relaystore.MaxSubRooms {
			return ErrTooManyRooms
		}
		r.Creating = append(r.Creating, relaystore.PendingRoom{Room: room, Name: name})
		return nil
	}); err != nil {
		return e2e.RoomID{}, err
	}
	defer e.notify()
	var key [32]byte
	err = e.manage(rel, func(ctx context.Context, m *relayctl.Manager) (err error) {
		key, err = m.Create(ctx, room, 0)
		return err
	})
	if errors.Is(err, ErrTooManyRooms) || errors.Is(err, relayctl.ErrRoomID) || errors.Is(err, relayctl.ErrCapacity) {
		// Refused for good: there is nothing to finish.
		_, _ = rs.Update(rel.Key, func(r *relaystore.Relay) error {
			r.Creating = slices.DeleteFunc(r.Creating, func(p relaystore.PendingRoom) bool { return p.Room == room })
			return nil
		})
		return e2e.RoomID{}, err
	}
	if err != nil {
		return e2e.RoomID{}, err
	}
	if err := e.finishCreate(rs, rel.Key, room, key); err != nil {
		return e2e.RoomID{}, err
	}
	e.out.mu.Lock()
	if l := e.out.listing[rel.Key]; l != nil && !slices.ContainsFunc(l, func(r relayctl.Room) bool { return r.ID == room }) {
		e.out.listing[rel.Key] = append(l, relayctl.Room{ID: room, Key: key})
	}
	e.out.mu.Unlock()
	e.syncApprovers()
	return room, nil
}

// finishCreate makes the room's files and moves it from the unfinished rooms to
// the rooms. Every step may be repeated.
func (e *Engine) finishCreate(rs *relaystore.Store, relay [32]byte, room e2e.RoomID, key [32]byte) error {
	if err := e.homes.Create(room, hostroom.DefaultPolicies()); err != nil && !errors.Is(err, hostroom.ErrExists) {
		return err
	}
	_, err := rs.Update(relay, func(r *relaystore.Relay) error {
		i := slices.IndexFunc(r.Creating, func(p relaystore.PendingRoom) bool { return p.Room == room })
		if i < 0 {
			return nil // finished already
		}
		name := r.Creating[i].Name
		r.Creating = slices.Delete(r.Creating, i, i+1)
		r.Rooms = append(r.Rooms, relaystore.SubRoom{Room: room, Key: key, Name: name})
		return nil
	})
	return err
}

// DeleteRoom deletes a further room on the relay and then what this PC holds of
// it. Everyone in it loses access. The owner must not be in it.
func (e *Engine) DeleteRoom(id string, room e2e.RoomID) error {
	if !e.beginJob() {
		return ErrClosed
	}
	defer e.out.wg.Done()
	rs, rel, err := e.savedRelay(id)
	if err != nil {
		return err
	}
	if room == rel.Room {
		return ErrFirstRoomStays
	}
	ref := roomRef{rel.Key, room}
	e.opMu.Lock()
	here, rh := e.hosted()
	e.out.mu.Lock()
	known := slices.ContainsFunc(e.out.listing[rel.Key], func(r relayctl.Room) bool { return r.ID == room })
	_, saved := rel.Further(room)
	known = known || saved || slices.ContainsFunc(rel.Creating, func(p relaystore.PendingRoom) bool { return p.Room == room })
	busy := rh != nil && here == ref || e.out.deleting[ref]
	if known && !busy {
		e.out.deleting[ref] = true
	}
	e.out.mu.Unlock()
	if known && !busy {
		// Silently: if the relay does not delete the room, who waits still waits.
		e.stopApprover(ref, true)
	}
	e.opMu.Unlock()
	switch {
	case !known:
		return ErrNoSuchRoom
	case busy:
		return ErrLeaveRoomFirst
	}
	defer e.notify()
	defer func() {
		e.out.mu.Lock()
		delete(e.out.deleting, ref)
		e.out.mu.Unlock()
		e.syncApprovers()
	}()
	l := e.roomLock(room)
	l.Lock() // an approval that was under way has ended
	defer l.Unlock()
	if err := e.manage(rel, func(ctx context.Context, m *relayctl.Manager) error {
		if err := m.Delete(ctx, room); !errors.Is(err, relayctl.ErrNoRoom) {
			return err
		}
		return nil // the relay does not have it
	}); err != nil {
		return err
	}
	// The relay confirmed. The files go first: a saved room without files can be
	// deleted again.
	if err := e.homes.Delete(room); err != nil {
		return err
	}
	if _, err := rs.Update(rel.Key, func(r *relaystore.Relay) error {
		r.Rooms = slices.DeleteFunc(r.Rooms, func(s relaystore.SubRoom) bool { return s.Room == room })
		r.Creating = slices.DeleteFunc(r.Creating, func(p relaystore.PendingRoom) bool { return p.Room == room })
		return nil
	}); err != nil {
		return err
	}
	e.out.mu.Lock()
	e.out.listing[rel.Key] = slices.DeleteFunc(slices.Clone(e.out.listing[rel.Key]), func(r relayctl.Room) bool { return r.ID == room })
	e.out.mu.Unlock()
	return nil
}

// RenameRoom changes the owner's name of a room. In the room, the members get
// the new name at once; otherwise when the owner is next in it.
func (e *Engine) RenameRoom(id string, room e2e.RoomID, name string) error {
	name, err := roomName(name)
	if err != nil {
		return err
	}
	rs, rel, err := e.savedRelay(id)
	if err != nil {
		return err
	}
	defer e.notify()
	defer func() {
		if here, rh := e.hosted(); rh != nil && here == (roomRef{rel.Key, room}) {
			rh.wake()
		}
	}()
	_, err = rs.Update(rel.Key, func(r *relaystore.Relay) error {
		if room == r.Room {
			r.Name = name
			return nil
		}
		for i := range r.Rooms {
			if r.Rooms[i].Room == room {
				r.Rooms = slices.Clone(r.Rooms)
				r.Rooms[i].Name = name
				return nil
			}
		}
		return ErrNoSuchRoom
	})
	return err
}

// servedRoom is the Approver of a saved room, connected.
func (e *Engine) servedRoom(rel relaystore.Relay, room e2e.RoomID) (*outsideRoom, error) {
	if _, _, ok := roomKey(rel, room); !ok {
		return nil, ErrNoSuchRoom
	}
	o := e.outsideRoomOf(roomRef{rel.Key, room})
	if o == nil {
		return nil, ErrRoomNotServed
	}
	if _, err := waitConnected(o); err != nil {
		return nil, err
	}
	return o, nil
}

// CreateInviteFor makes an invite for one room and returns its code and ID. The
// UI must never display the code.
func (e *Engine) CreateInviteFor(id string, room e2e.RoomID, expiry time.Duration, uses int) (code string, inviteID [8]byte, err error) {
	_, rel, err := e.savedRelay(id)
	if err != nil {
		return "", inviteID, err
	}
	defer e.notify()
	if here, rh := e.hosted(); rh != nil && here == (roomRef{rel.Key, room}) {
		if code, err = rh.createInvite(expiry, uses); err != nil {
			return "", inviteID, err
		}
		inv, err := invite.Decode(code)
		if err != nil {
			return "", inviteID, err
		}
		return code, inv.ID(), nil
	}
	o, err := e.servedRoom(rel, room)
	if err != nil {
		return "", inviteID, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	inv, err := o.appr.CreateInvite(ctx, invite.Options{Expiry: expiry, Uses: uses})
	if err != nil {
		return "", inviteID, outsideErr(err)
	}
	return inv.Code, inv.ID, nil
}

// RevokeInviteFor takes back an invite of one room.
func (e *Engine) RevokeInviteFor(id string, room e2e.RoomID, inviteID [8]byte) error {
	_, rel, err := e.savedRelay(id)
	if err != nil {
		return err
	}
	defer e.notify()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if here, rh := e.hosted(); rh != nil && here == (roomRef{rel.Key, room}) {
		return relayErr(rh.ctl.RevokeInvite(ctx, inviteID))
	}
	o, err := e.servedRoom(rel, room)
	if err != nil {
		return err
	}
	return outsideErr(o.appr.RevokeInvite(ctx, inviteID))
}

// HostRoomOnRelay enters one room of a saved relay (HostOnRelay: the first).
func (e *Engine) HostRoomOnRelay(id string, room e2e.RoomID) error {
	return e.hostRelay(id, room, nil)
}
