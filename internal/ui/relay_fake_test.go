package ui

import (
	"errors"
	"net/netip"
	"slices"
	"sync"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/engine"
)

// relayFake is the relay part of the fake backend: a list of saved relays that
// the actions change, and a log of what was asked. The addresses, codes and
// names in the tests are made up.
type relayFake struct {
	rmu       sync.Mutex
	relays    []engine.RelayView
	claimErr  error
	claimGate chan struct{} // when set, ClaimRelay waits until it is closed
	claimed   []claimCall
	hostErr   error

	relayViews  map[string][]engine.RoomView
	reqs        []engine.JoinRequest
	approved    []decision
	approveGate map[engine.RequestRef]chan struct{} // Approve waits for it
	approveErr  error
	roomErr     error
	damaged     bool
	refreshed   []string // the relays asked for their rooms
}

type claimCall struct{ addr, code, label string }

func (f *relayFake) Relays() []engine.RelayView {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	return append([]engine.RelayView(nil), f.relays...)
}

func (f *relayFake) ClaimRelay(addr, code, label string) (engine.RelayView, error) {
	f.rmu.Lock()
	gate, err := f.claimGate, f.claimErr
	f.claimed = append(f.claimed, claimCall{addr, code, label})
	f.rmu.Unlock()
	if gate != nil {
		<-gate
	}
	if err != nil {
		return engine.RelayView{}, err
	}
	if label == "" {
		label = "Relay AB12CD"
	}
	v := engine.RelayView{ID: "r-" + label, Label: label, Address: addr}
	f.rmu.Lock()
	f.relays = append(f.relays, v)
	f.rmu.Unlock()
	return v, nil
}

func (f *relayFake) claims() []claimCall {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	return append([]claimCall(nil), f.claimed...)
}

func (f *relayFake) edit(id string, fn func(*engine.RelayView)) error {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	for i := range f.relays {
		if f.relays[i].ID == id {
			fn(&f.relays[i])
			return nil
		}
	}
	return engine.ErrNoRelay
}

func (f *relayFake) ForgetRelay(id string) error {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	for i := range f.relays {
		if f.relays[i].ID == id {
			if f.relays[i].Hosting {
				return engine.ErrBusy
			}
			f.relays = append(f.relays[:i], f.relays[i+1:]...)
			return nil
		}
	}
	return engine.ErrNoRelay
}

func (f *relayFake) SetRelayLabel(id, label string) error {
	return f.edit(id, func(r *engine.RelayView) { r.Label = label })
}

func (f *relayFake) AnnounceRelayMove(id string) error {
	f.rmu.Lock()
	for i := range f.relays {
		f.relays[i].Announcing = false
	}
	f.rmu.Unlock()
	return f.edit(id, func(r *engine.RelayView) { r.Announcing = true })
}

func (f *relayFake) StopRelayMove(id string) error {
	return f.edit(id, func(r *engine.RelayView) { r.Announcing = false })
}

var errFake = errors.New("fake failure")

func mustAP(s string) netip.AddrPort { return netip.MustParseAddrPort(s) }

// The rooms part of the fake. rooms holds the rooms of a relay; a relay without
// an entry has its first room only.

func fakeRoomID(relay string) e2e.RoomID {
	var id e2e.RoomID
	copy(id[:], "first "+relay)
	return id
}

func (f *fakeBackend) RelayRooms(id string) ([]engine.RoomView, error) {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	if v, ok := f.relayViews[id]; ok {
		return append([]engine.RoomView(nil), v...), nil
	}
	for _, r := range f.relays {
		if r.ID == id {
			return []engine.RoomView{{Relay: id, Room: fakeRoomID(id), Name: r.Label, First: true, State: engine.RoomConnected}}, nil
		}
	}
	return nil, engine.ErrNoRelay
}

// Requests are reqs, and those of the hosted room as the snapshot has them.
func (f *fakeBackend) Requests() []engine.JoinRequest {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	var out []engine.JoinRequest
	if f.snap.Host != nil {
		for _, p := range f.snap.Host.Pending {
			out = append(out, engine.JoinRequest{Ref: engine.RequestRef{ID: p.ID, Key: p.Key}, Name: p.Name,
				SafetyCode: p.SafetyCode, DuplicateName: p.DuplicateName, Here: true})
		}
	}
	return append(out, f.reqs...)
}

func (f *fakeBackend) Approve(ref engine.RequestRef, remember bool) error {
	f.rmu.Lock()
	gate, err := f.approveGate[ref], f.approveErr
	f.approved = append(f.approved, decision{ref: ref, remember: remember})
	f.rmu.Unlock()
	if ref.Relay == "" {
		f.rec("allow %d remember=%v", ref.ID, remember)
	}
	if gate != nil {
		<-gate
	}
	if err == nil {
		f.answered(ref)
	}
	return err
}

func (f *fakeBackend) DenyRequest(ref engine.RequestRef) error {
	f.rmu.Lock()
	f.approved = append(f.approved, decision{ref: ref, deny: true})
	f.rmu.Unlock()
	if ref.Relay == "" {
		f.rec("deny %d", ref.ID)
	}
	f.answered(ref)
	return nil
}

func (f *fakeBackend) answered(ref engine.RequestRef) {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	f.reqs = slices.DeleteFunc(f.reqs, func(r engine.JoinRequest) bool { return r.Ref == ref })
}

func (f *fakeBackend) decisions() []decision {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	return append([]decision(nil), f.approved...)
}

func (f *fakeBackend) CreateRoom(id, name string) (e2e.RoomID, error) {
	f.rec("createroom %s %s", id, name)
	var room e2e.RoomID
	copy(room[:], "new "+name)
	f.rmu.Lock()
	err := f.roomErr
	f.rmu.Unlock()
	if err != nil {
		return e2e.RoomID{}, err
	}
	first, _ := f.RelayRooms(id)
	f.rmu.Lock()
	defer f.rmu.Unlock()
	if f.relayViews == nil {
		f.relayViews = map[string][]engine.RoomView{}
	}
	f.relayViews[id] = append(first, engine.RoomView{Relay: id, Room: room, Name: name, State: engine.RoomConnected})
	return room, nil
}

func (f *fakeBackend) DeleteRoom(id string, room e2e.RoomID) error {
	f.rec("deleteroom %s %x", id, room[:])
	f.rmu.Lock()
	defer f.rmu.Unlock()
	if f.roomErr != nil {
		return f.roomErr
	}
	f.relayViews[id] = slices.DeleteFunc(f.relayViews[id], func(v engine.RoomView) bool { return v.Room == room })
	return nil
}

func (f *fakeBackend) RenameRoom(id string, room e2e.RoomID, name string) error {
	f.rec("renameroom %s %x %s", id, room[:], name)
	return nil
}
func (f *fakeBackend) RefreshRooms(id string) error {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	f.refreshed = append(f.refreshed, id)
	return nil
}

func (f *fakeBackend) refreshes() []string {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	return slices.Sorted(slices.Values(f.refreshed))
}

func (f *fakeBackend) CreateInviteFor(id string, room e2e.RoomID, d time.Duration, n int) (string, [8]byte, error) {
	f.rec("invitefor %s %x %v %d", id, room[:], d, n)
	f.rmu.Lock()
	defer f.rmu.Unlock()
	if f.roomErr != nil {
		return "", [8]byte{}, f.roomErr
	}
	return fakeInviteCode, [8]byte{1}, nil
}

// fakeInviteCode must reach the clipboard and nothing else.
const fakeInviteCode = "SQ1-SECRETCODEOFTHEROOM"

func (f *fakeBackend) HostRoomOnRelay(id string, room e2e.RoomID) error {
	f.rec("hostroom %s %x", id, room[:])
	return f.hostErr
}

func (f *fakeBackend) RelaysDamaged() bool { return f.damaged }

type decision struct {
	ref            engine.RequestRef
	remember, deny bool
}
