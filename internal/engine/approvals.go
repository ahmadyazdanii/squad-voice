package engine

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/hostdocs"
	"squadvoice/internal/hostroom"
	"squadvoice/internal/members"
	"squadvoice/internal/proto"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaywire"
	"squadvoice/internal/server"
)

// Requests of all rooms, and deciding about them (docs/14, 14.13).

// Errors of approving, with the text the UI shows.
var (
	ErrRequestGone = errors.New("That person is not waiting any more.")
	// ErrUndoPending: an earlier approval that failed is not taken back on the
	// relay yet, so nobody else is approved in that room.
	ErrUndoPending = errors.New("An earlier approval in this room could not be taken back yet. Wait for the connection to the relay and try again.")
	ErrNoReceipt   = errors.New("That person did not answer in time, so they were not let in. Try again.")
	ErrNeedsOwner  = errors.New("That person may only join while you are in the room. Allow them once, or enter the room.")
	ErrOwnerThere  = errors.New("You are in that room on another device. Approve there.")
	ErrApproving   = errors.New("That person is being approved already.")
)

// approveTimeout bounds one approval.
const approveTimeout = 45 * time.Second

// RequestRef names one waiting person in one room.
type RequestRef struct {
	// Relay is the relay's ID (RelayView.ID); empty for the room on this PC.
	Relay string
	Room  e2e.RoomID
	ID    uint32
	// Key is the person's device key: a decision never falls on somebody else
	// who got the same number.
	Key [32]byte
}

// JoinRequest is a person who waits to be let into one of the owner's rooms.
type JoinRequest struct {
	Ref RequestRef
	// RoomName is what the owner calls the room (empty: the room on this PC).
	RoomName   string
	Name       string
	SafetyCode string
	Since      time.Time
	// DuplicateName: the name is that of another person waiting in this room, or
	// of one of its members.
	DuplicateName bool
	// Here: the owner is in that room now.
	Here bool
}

// approveCrash, when it returns true for a step, leaves an approval as a crash
// at that point would (tests).
func (e *Engine) approveCrash(step string) bool {
	h := e.opt.approveStep
	return h != nil && h(step)
}

func relayID(key [32]byte) string { return hex.EncodeToString(key[:]) }

// hereRequests are the requests of the hosted room, as the room's own screen
// lists them.
func (e *Engine) hereRequests() []JoinRequest {
	e.mu.Lock()
	sess, srv, rh, lh := e.sess, e.srv, e.rh, e.lh
	e.mu.Unlock()
	var pend []server.PendingInfo
	var ref RequestRef
	name := ""
	switch {
	case sess == nil:
		return nil
	case rh != nil:
		pend = rh.pending()
		ref = RequestRef{Relay: rh.rel.ID(), Room: rh.room.ID()}
		name = e.roomName(rh.rel.Key, rh.room.ID())
	case srv != nil && lh != nil:
		pend = e.pendingViews(sess, srv)
		ref = RequestRef{Room: lh.room.ID()}
	default:
		return nil
	}
	var out []JoinRequest
	for _, p := range pend {
		r := ref
		r.ID, r.Key = p.ID, p.Key
		out = append(out, JoinRequest{Ref: r, RoomName: name, Name: p.Name, SafetyCode: p.SafetyCode, Since: p.Since,
			DuplicateName: p.DuplicateName, Here: true})
	}
	return out
}

// Requests lists the people waiting in all of the owner's rooms, the one the
// owner is in included, longest waiting first. Changes says when to ask again.
func (e *Engine) Requests() []JoinRequest {
	out := e.hereRequests()
	e.out.mu.Lock()
	var rooms []*outsideRoom
	for _, o := range e.out.rooms {
		if o.appr != nil {
			rooms = append(rooms, o)
		}
	}
	e.out.mu.Unlock()
	for _, o := range rooms {
		if o.appr.OwnerInRoom() {
			continue
		}
		name := e.roomName(o.ref.relay, o.ref.room)
		for _, r := range o.appr.Requests() {
			dup := r.DuplicateName || nameKeys(o.room, r.Identity.X25519)[proto.NameKey(r.Name)]
			out = append(out, JoinRequest{
				Ref:      RequestRef{Relay: relayID(o.ref.relay), Room: o.ref.room, ID: r.WaitID, Key: r.Identity.X25519},
				RoomName: name, Name: r.Name, SafetyCode: r.SafetyCode, Since: r.Since, DuplicateName: dup})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.Since.Equal(b.Since) {
			return a.Since.Before(b.Since)
		}
		if a.Ref.Room != b.Ref.Room {
			return bytes.Compare(a.Ref.Room[:], b.Ref.Room[:]) < 0
		}
		return a.Ref.ID < b.Ref.ID
	})
	return out
}

func (e *Engine) isHere(ref RequestRef) bool {
	return slices.ContainsFunc(e.hereRequests(), func(r JoinRequest) bool { return r.Ref == ref })
}

func (ref RequestRef) room() (roomRef, bool) {
	b, err := hex.DecodeString(ref.Relay)
	if err != nil || len(b) != 32 {
		return roomRef{}, false
	}
	return roomRef{[32]byte(b), ref.Room}, true
}

// Approve lets a waiting person into the room they wait for: with remember they
// stay a member of that room, otherwise they are admitted until they leave. On
// any failure they are not admitted, also when the taking back has to wait for
// the relay.
func (e *Engine) Approve(ref RequestRef, remember bool) error {
	if e.isHere(ref) {
		return e.Allow(ref.ID, remember)
	}
	rr, ok := ref.room()
	if !ok {
		return ErrRequestGone
	}
	o := e.outsideRoomOf(rr)
	if o == nil || o.appr == nil || !e.beginJob() {
		return ErrRequestGone
	}
	defer e.out.wg.Done()
	defer e.notify()

	k := seenRequest{rr, ref.ID, ref.Key}
	e.out.mu.Lock()
	busy := e.out.busy[k]
	e.out.busy[k] = true
	e.out.mu.Unlock()
	if busy {
		return ErrApproving
	}
	defer func() {
		e.out.mu.Lock()
		delete(e.out.busy, k)
		e.out.mu.Unlock()
	}()

	l := e.roomLock(rr.room)
	l.Lock()
	defer l.Unlock()
	if e.outsideRoomOf(rr) != o { // the owner entered the room, or it is gone
		return ErrRequestGone
	}
	ident, err := e.identity()
	if err != nil {
		return err
	}
	docs, release, err := e.useDocs(o.room, ident)
	if err != nil {
		return err
	}
	defer release()

	// What earlier approvals left goes first.
	if err := e.settle(o, docs); err != nil {
		return fmt.Errorf("%w (%w)", ErrUndoPending, err)
	}
	var req relayctl.Request
	for _, r := range o.appr.Requests() {
		if r.WaitID == ref.ID && r.Identity.X25519 == ref.Key {
			req = r
		}
	}
	if req.WaitID != ref.ID || req.Identity.X25519 != ref.Key {
		return ErrRequestGone
	}

	// The record is on disk before anything is signed for the person: whatever
	// happens from here, a record that is still there is taken back.
	u := hostroom.Undo{Relay: rr.relay, Device: ref.Key, Once: !remember, Was: o.room.Members().Has(ref.Key)}
	list, err := o.room.Undos()
	if err != nil {
		return err
	}
	if err := o.room.SetUndos(append(list, u)); err != nil {
		return err
	}
	if e.approveCrash("journaled") {
		return errCrash
	}

	decision := byte(relaywire.DecideRemember)
	if !remember {
		decision = relaywire.DecideOnce
	}
	crashed := false
	ctx, cancel := context.WithTimeout(context.Background(), approveTimeout)
	defer cancel()
	err = o.appr.Approve(ctx, req, decision, func(r relayctl.Request) (relayctl.Documents, error) {
		d, err := e.signFor(o.room, docs, r, remember)
		if err == nil && e.approveCrash("signed") {
			crashed, err = true, errCrash
		}
		return d, err
	})
	switch {
	case crashed:
		return errCrash
	case err == nil && e.approveCrash("allowed"):
		return errCrash
	case err == nil && remember:
		// Only now are they a member: until here neither members.json nor
		// anything made from it held them.
		err = o.room.Members().AddIdentity(ref.Key, req.Name, req.Identity.Ed25519, time.Now())
		if err == nil && e.approveCrash("remembered") {
			return errCrash
		}
	}
	if err == nil {
		if err := e.dropUndo(o.room, u); err != nil {
			// The record stays, so the approval is taken back: better than one that a
			// later start would take back without a word.
			e.takeBack(o, docs)
			return err
		}
		e.refreshDocs()
		return nil
	}
	if e.approveCrash("failed") {
		return errCrash
	}
	var ae *relayctl.ApproveError
	if errors.As(err, &ae) && !ae.Issued {
		// Nothing left this PC: only the room's own files are put back.
		if _, rerr := revert(o.room, docs, u); rerr == nil {
			_ = e.dropUndo(o.room, u)
		}
	} else {
		e.takeBack(o, docs)
	}
	return approveErr(err)
}

// errCrash ends an approval in a test the way a crash would.
var errCrash = errors.New("engine: stopped as by a crash")

func approveErr(err error) error {
	switch {
	case errors.Is(err, relayctl.ErrGone):
		return ErrRequestGone
	case errors.Is(err, relayctl.ErrNoReceipt):
		return ErrNoReceipt
	case errors.Is(err, relayctl.ErrFull):
		return server.ErrRoomFull
	case errors.Is(err, relayctl.ErrOwnerInRoom):
		return ErrOwnerThere
	case errors.Is(err, ErrNeedsOwner):
		return ErrNeedsOwner
	}
	var ae *relayctl.ApproveError
	if errors.As(err, &ae) {
		return outsideErr(ae.Err)
	}
	return err
}

// signFor signs what admits the person, from the state of this room alone.
func (e *Engine) signFor(room *hostroom.Room, docs *hostdocs.Docs, r relayctl.Request, remember bool) (d relayctl.Documents, err error) {
	key := r.Identity.X25519
	// A pass of an earlier "allow once" must not outlive this decision: it would
	// let the person in again after they were removed.
	if err := endPassesOf(docs, key); err != nil {
		return d, err
	}
	d.Rules, _ = docs.Rules()
	if remember {
		old, was := room.Members().Get(key)
		if was && old.NeedsOwner {
			return d, ErrNeedsOwner
		}
		d.Registry, _, err = docs.UpdateRegistryFrom(func() []members.Member {
			list := slices.DeleteFunc(room.Members().List(), func(m members.Member) bool { return m.Key == key })
			return append(list, members.Member{Key: key, Name: r.Name, Sign: bytes.Clone(r.Identity.Ed25519), Added: time.Now().UTC()})
		})
		return d, err
	}
	taken := nameKeys(room, key)
	for _, p := range docs.LivePasses() {
		taken[proto.NameKey(p.Name)] = true
	}
	if d.Pass, _, err = docs.IssuePass(r.Identity, uniqueNameIn(r.Name, taken)); err != nil {
		return d, err
	}
	d.Registry, _, err = docs.UpdateRegistryFrom(room.Members().List)
	return d, err
}

// endPassesOf ends every guest pass of this room that the device holds.
func endPassesOf(docs *hostdocs.Docs, device [32]byte) error {
	for _, p := range docs.LivePasses() {
		if p.Guest.X25519 == device {
			if _, _, err := docs.EndPass(p.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// revert puts the room's own files back as they were without the approval, and
// returns the registry version that carries that.
func revert(room *hostroom.Room, docs *hostdocs.Docs, u hostroom.Undo) (uint32, error) {
	if u.Once {
		if err := endPassesOf(docs, u.Device); err != nil {
			return 0, err
		}
	} else if !u.Was {
		if _, err := room.Members().Remove(u.Device); err != nil {
			return 0, err
		}
	}
	_, reg, err := docs.UpdateRegistryFrom(room.Members().List)
	if err != nil {
		return 0, err
	}
	return reg.Version, nil
}

// revertAll reverts every record of the room that is not reverted yet. The room
// lock must be held.
func revertAll(room *hostroom.Room, docs *hostdocs.Docs) error {
	list, err := room.Undos()
	if err != nil {
		return err
	}
	for i, u := range list {
		if u.Version != 0 {
			continue
		}
		v, err := revert(room, docs, u)
		if err != nil {
			return err
		}
		list[i].Version = v
		if err := room.SetUndos(list); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) dropUndo(room *hostroom.Room, u hostroom.Undo) error {
	list, err := room.Undos()
	if err != nil {
		return err
	}
	return room.SetUndos(slices.DeleteFunc(list, func(x hostroom.Undo) bool {
		return x.Relay == u.Relay && x.Device == u.Device && x.Once == u.Once
	}))
}

// delivered forgets the records that the relay's registry of this version
// covers. The room lock must be held.
func delivered(room *hostroom.Room, relay [32]byte, version uint32) error {
	list, err := room.Undos()
	if err != nil {
		return err
	}
	n := len(list)
	list = slices.DeleteFunc(list, func(u hostroom.Undo) bool { return u.Relay == relay && u.Version != 0 && u.Version <= version })
	if len(list) == n {
		return nil
	}
	return room.SetUndos(list)
}

// undosOf are the records of one relay.
func (e *Engine) undosOf(room *hostroom.Room, relay [32]byte) []hostroom.Undo {
	list, err := room.Undos()
	if err != nil {
		return nil
	}
	return slices.DeleteFunc(list, func(u hostroom.Undo) bool { return u.Relay != relay })
}

// settle takes back what is left of earlier approvals, on disk and then on the
// relay. An error: the relay does not have it yet. The room lock must be held.
func (e *Engine) settle(o *outsideRoom, docs *hostdocs.Docs) error {
	if err := revertAll(o.room, docs); err != nil {
		return err
	}
	if len(e.undosOf(o.room, o.ref.relay)) == 0 {
		return nil
	}
	signed, reg := docs.Registry()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := o.appr.PushRegistry(ctx, signed); err != nil {
		return outsideErr(err)
	}
	return delivered(o.room, o.ref.relay, reg.Version)
}

// takeBack is settle for an approval that just failed: what cannot be done now
// stays recorded for the worker.
func (e *Engine) takeBack(o *outsideRoom, docs *hostdocs.Docs) {
	if err := e.settle(o, docs); err != nil {
		e.log.Warn("taking back an approval has to wait", "err", err)
		e.wakeOutside()
	}
}

// flushRoom is settle from the worker.
func (e *Engine) flushRoom(o *outsideRoom) {
	l := e.roomLock(o.ref.room)
	l.Lock()
	defer l.Unlock()
	if e.outsideRoomOf(o.ref) != o || e.approveCrash("flush") {
		return
	}
	ident, err := e.identity()
	if err != nil {
		return
	}
	docs, release, err := e.useDocs(o.room, ident)
	if err != nil {
		return
	}
	defer release()
	if err := e.settle(o, docs); err == nil {
		e.notify()
	}
}

// DenyRequest refuses a waiting person.
func (e *Engine) DenyRequest(ref RequestRef) error {
	if e.isHere(ref) {
		return e.Deny(ref.ID)
	}
	rr, ok := ref.room()
	if !ok {
		return ErrRequestGone
	}
	o := e.outsideRoomOf(rr)
	if o == nil || o.appr == nil {
		return ErrRequestGone
	}
	for _, r := range o.appr.Requests() {
		if r.WaitID == ref.ID && r.Identity.X25519 == ref.Key {
			defer e.notify()
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			err := o.appr.Deny(ctx, r)
			if errors.Is(err, relayctl.ErrGone) {
				return ErrRequestGone
			}
			return outsideErr(err)
		}
	}
	return ErrRequestGone
}

// ---- the room the owner is in ----------------------------------------------

// revertBeforeHosting puts back the room's files before the room is hosted: what
// an unfinished approval left must not count there. opMu must be held, e.mu
// not.
func (e *Engine) revertBeforeHosting(room *hostroom.Room) error {
	list, err := room.Undos()
	if err != nil {
		// Unreadable: hosting goes on (members.json holds no unconfirmed person),
		// approving from outside does not.
		e.log.Warn("the list of unfinished approvals cannot be read", "err", err)
		return nil
	}
	if !slices.ContainsFunc(list, func(u hostroom.Undo) bool { return u.Version == 0 }) {
		return nil
	}
	ident, err := e.identity()
	if err != nil {
		return err
	}
	docs, release, err := e.useDocs(room, ident)
	if err != nil {
		return err
	}
	defer release()
	return revertAll(room, docs)
}

// settleHosted is settle over the owner's session in the room: before anybody is
// approved there, the relay holds what earlier failures took back.
func (e *Engine) settleHosted(rh *relayHost) error {
	l := e.roomLock(rh.room.ID())
	l.Lock()
	defer l.Unlock()
	if len(e.undosOf(rh.room, rh.rel.Key)) == 0 {
		return nil
	}
	if err := revertAll(rh.room, rh.docs); err != nil {
		return err
	}
	_, reg := rh.docs.Registry()
	if err := rh.pushNow(); err != nil {
		return fmt.Errorf("%w (%w)", ErrUndoPending, relayErr(err))
	}
	return delivered(rh.room, rh.rel.Key, reg.Version)
}

// confirmHosted forgets the records the relay reports to hold, while the owner
// is in the room and its documents are pushed as usual.
func (e *Engine) confirmHosted(rh *relayHost) {
	snap := rh.ctl.Snapshot()
	if !snap.HaveStatus || snap.Status.RegistryVersion == 0 || len(e.undosOf(rh.room, rh.rel.Key)) == 0 {
		return
	}
	l := e.roomLock(rh.room.ID())
	select {
	case l <- struct{}{}:
	default:
		return // next time
	}
	defer l.Unlock()
	if err := delivered(rh.room, rh.rel.Key, snap.Status.RegistryVersion); err != nil {
		rh.e.log.Warn("saving the list of unfinished approvals failed", "err", err)
	}
}
