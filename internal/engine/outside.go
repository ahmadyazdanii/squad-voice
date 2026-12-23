package engine

import (
	"errors"
	"sync"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/e2e"
	"squadvoice/internal/hostdocs"
	"squadvoice/internal/hostroom"
	"squadvoice/internal/identity"
	"squadvoice/internal/proto"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaystore"
)

// The rooms the owner is not in (docs/14, 14.13). Each room of the saved relays,
// except the one hosted with an ordinary session, has a relayctl.Approver: a
// manage session over which waiting people are seen, approved and refused.
//
// Locks, in the order they are taken: opMu, a room lock, e.mu, then
// outside.mu and outside.docsMu, under which no other lock is taken.

const (
	// approverRetryMax is the longest pause between two tries to reach a room that
	// does not answer (a relay older than room management never does).
	approverRetryMax = time.Minute
	// outsideTick is how often what failed is tried again.
	outsideTick = 5 * time.Second
	// leaveWait is how long leaving a room with people waiting waits for the
	// Approver that keeps them waiting.
	leaveWait = 2 * time.Second
)

// roomRef names one room of one relay.
type roomRef struct {
	relay [32]byte // the relay's key, which is the first room's
	room  e2e.RoomID
}

// outsideRoom is a room with an Approver, or one that should have one and cannot.
type outsideRoom struct {
	ref   roomRef
	first bool
	addr  string // the relay's address the Approver dials
	room  *hostroom.Room
	appr  *relayctl.Approver // nil: broken
	// broken is why there is no Approver.
	broken error

	// Guarded by outside.mu.
	listed   bool // the relay's rooms were listed over this connection
	listing  bool
	flushing bool
}

// docsRef is the one Docs of a room while somebody uses it: two objects for the
// same files would undo each other's changes.
type docsRef struct {
	d *hostdocs.Docs
	n int
}

type seenRequest struct {
	ref roomRef
	id  uint32
	key [32]byte // a restarted relay counts from the start again
}

// outside is the engine's state about rooms and approvals.
type outside struct {
	// on: Approvers run (Options.OutsideApproval or Options.RoomCreation).
	on bool

	mu       sync.Mutex
	rooms    map[roomRef]*outsideRoom
	locks    map[e2e.RoomID]opLock // one approval or undo at a time per room
	mgmt     map[[32]byte]opLock   // one room management at a time per relay
	skipped  bool                  // an Approver waits for room management to end
	deleting map[roomRef]bool
	listing  map[[32]byte][]relayctl.Room // the relay's rooms as last listed
	seen     map[seenRequest]bool
	busy     map[seenRequest]bool // approvals under way
	closed   bool
	wg       sync.WaitGroup // approvals and the worker's jobs

	docsMu sync.Mutex
	docs   map[*hostroom.Room]*docsRef

	kick, stop, done chan struct{}
}

func (o *outside) init(on bool) {
	o.on = on
	o.rooms = map[roomRef]*outsideRoom{}
	o.locks = map[e2e.RoomID]opLock{}
	o.mgmt = map[[32]byte]opLock{}
	o.deleting = map[roomRef]bool{}
	o.listing = map[[32]byte][]relayctl.Room{}
	o.seen = map[seenRequest]bool{}
	o.busy = map[seenRequest]bool{}
	o.docs = map[*hostroom.Room]*docsRef{}
	o.kick, o.stop, o.done = make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
}

func lockOf[K comparable](mu *sync.Mutex, m map[K]opLock, k K) opLock {
	mu.Lock()
	defer mu.Unlock()
	l := m[k]
	if l == nil {
		l = newOpLock()
		m[k] = l
	}
	return l
}

func (e *Engine) roomLock(room e2e.RoomID) opLock { return lockOf(&e.out.mu, e.out.locks, room) }

func (e *Engine) mgmtLock(relay [32]byte) opLock { return lockOf(&e.out.mu, e.out.mgmt, relay) }

// useDocs returns the signed documents of room. release must be called once.
func (e *Engine) useDocs(room *hostroom.Room, ident identity.Device) (d *hostdocs.Docs, release func(), err error) {
	o := &e.out
	o.docsMu.Lock()
	defer o.docsMu.Unlock()
	r := o.docs[room]
	if r == nil {
		d, err := room.OpenDocs(ownerIdentity(ident), ident.Sign)
		if err != nil {
			return nil, nil, err
		}
		r = &docsRef{d: d}
		o.docs[room] = r
	}
	r.n++
	return r.d, sync.OnceFunc(func() {
		o.docsMu.Lock()
		defer o.docsMu.Unlock()
		if r.n--; r.n == 0 {
			delete(o.docs, room)
		}
	}), nil
}

func ownerIdentity(ident identity.Device) e2e.PublicIdentity {
	return e2e.PublicIdentity{X25519: ident.X25519.Public, Ed25519: ident.SignPublic()}
}

// identity is the device identity; e.mu must not be held.
func (e *Engine) identity() (identity.Device, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.loadIdentity()
}

// roomKey is the public key of a room of rel.
func roomKey(rel relaystore.Relay, room e2e.RoomID) (key [32]byte, first, ok bool) {
	if room == rel.Room {
		return rel.Key, true, true
	}
	sub, ok := rel.Further(room)
	return sub.Key, false, ok
}

// openRoom is the stored state of a room of rel.
func (e *Engine) openRoom(rel relaystore.Relay, room e2e.RoomID) (*hostroom.Room, error) {
	if room != rel.Room {
		return e.homes.Further(room)
	}
	r, err := e.homes.First()
	if err != nil {
		return nil, err
	}
	if r.ID() != room {
		return nil, ErrRelayRoom
	}
	return r, nil
}

func (e *Engine) dialConfig(rel relaystore.Relay, key [32]byte, ident identity.Device) relayctl.DialConfig {
	addr := rel.Address()
	addr.Key = key
	return relayctl.DialConfig{Relay: addr, Key: ident.X25519, Network: e.opt.ClientNetwork, Stamper: e.stamper}
}

func (e *Engine) outsideRoomOf(ref roomRef) *outsideRoom {
	e.out.mu.Lock()
	defer e.out.mu.Unlock()
	return e.out.rooms[ref]
}

// approverFor makes the entry of one room.
func (e *Engine) approverFor(rel relaystore.Relay, room e2e.RoomID) *outsideRoom {
	o := &outsideRoom{ref: roomRef{rel.Key, room}, addr: rel.Addr}
	key, first, ok := roomKey(rel, room)
	o.first = first
	if !ok {
		o.broken = ErrNoSuchRoom
		return o
	}
	ident, err := e.identity()
	if err != nil {
		o.broken = err
		return o
	}
	if o.room, err = e.openRoom(rel, room); err != nil {
		o.broken = err
		return o
	}
	o.appr, o.broken = relayctl.StartApprover(relayctl.ApproverConfig{
		Dial: e.dialConfig(rel, key, ident), Room: room, Sign: ident.SignPublic(), RetryMax: approverRetryMax,
		OnChange: func() {
			e.wakeOutside()
			e.notify()
		},
	})
	return o
}

// startApproverOp starts the Approver of a room unless it has one. opMu must be
// held. The first room's waits while its relay's rooms are being managed over a
// session of their own, which the Approver's would replace.
func (e *Engine) startApproverOp(rel relaystore.Relay, room e2e.RoomID) *outsideRoom {
	ref := roomRef{rel.Key, room}
	e.out.mu.Lock()
	o, closed, deleting := e.out.rooms[ref], e.out.closed, e.out.deleting[ref]
	e.out.mu.Unlock()
	if closed || deleting || !e.out.on {
		return nil
	}
	if o != nil && o.appr != nil {
		return o
	}
	if room == rel.Room {
		l := e.mgmtLock(rel.Key)
		select {
		case l <- struct{}{}:
			defer l.Unlock()
		default:
			e.out.mu.Lock()
			e.out.skipped = true
			e.out.mu.Unlock()
			return nil
		}
	}
	o = e.approverFor(rel, room)
	e.out.mu.Lock()
	e.out.rooms[ref] = o
	e.out.mu.Unlock()
	return o
}

// stopApprover removes the Approver of a room. silent: the relay is not told, so
// that who waits stays (Approver.Abandon).
func (e *Engine) stopApprover(ref roomRef, silent bool) {
	e.out.mu.Lock()
	o := e.out.rooms[ref]
	delete(e.out.rooms, ref)
	e.out.mu.Unlock()
	switch {
	case o == nil || o.appr == nil:
	case silent:
		o.appr.Abandon()
	default:
		o.appr.Close()
	}
}

// syncApproversOp makes the Approvers match the saved relays and the room that
// is hosted. opMu must be held.
func (e *Engine) syncApproversOp() {
	if !e.out.on {
		return
	}
	e.mu.Lock()
	closed := e.closed
	var hosted roomRef
	if e.rh != nil {
		hosted = roomRef{e.rh.rel.Key, e.rh.room.ID()}
	}
	e.mu.Unlock()
	if closed {
		return
	}
	rs, err := e.relayStore()
	if err != nil {
		return
	}
	want := map[roomRef]relaystore.Relay{}
	var order []roomRef
	for _, rel := range rs.List() {
		rooms := []e2e.RoomID{rel.Room}
		for _, sub := range rel.Rooms {
			rooms = append(rooms, sub.Room)
		}
		for _, id := range rooms {
			if ref := (roomRef{rel.Key, id}); ref != hosted {
				want[ref] = rel
				order = append(order, ref)
			}
		}
	}
	var gone, moved []roomRef
	e.out.mu.Lock()
	for ref, o := range e.out.rooms {
		switch rel, ok := want[ref]; {
		case !ok:
			gone = append(gone, ref)
		case o.addr != rel.Addr || o.appr == nil:
			moved = append(moved, ref)
		}
	}
	e.out.mu.Unlock()
	for _, ref := range gone {
		e.stopApprover(ref, ref == hosted)
	}
	for _, ref := range moved {
		e.stopApprover(ref, false)
	}
	for _, ref := range order {
		e.startApproverOp(want[ref], ref.room)
	}
	e.notify()
}

func (e *Engine) syncApprovers() {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	e.syncApproversOp()
}

// keepWaiting starts the Approver of the hosted room while the owner's session
// is still there, when people wait: the relay sends them away the moment nobody
// of the owner's can answer them. While the owner is in the room the manage
// session reaches nobody (docs/14, 14.12). opMu must be held.
func (e *Engine) keepWaiting(rh *relayHost) {
	if !e.out.on || e.handoff.Load() || rh.sess.State() != client.StateConnected || len(rh.ctl.Snapshot().Waiting) == 0 {
		return
	}
	o := e.startApproverOp(rh.rel, rh.room.ID())
	if o == nil || o.appr == nil {
		return
	}
	for start := time.Now(); !o.appr.Connected() && time.Since(start) < leaveWait; {
		time.Sleep(20 * time.Millisecond)
	}
}

func (e *Engine) wakeOutside() {
	select {
	case e.out.kick <- struct{}{}:
	default:
	}
}

// beginJob counts work that Close waits for; false after Close.
func (e *Engine) beginJob() bool {
	e.out.mu.Lock()
	defer e.out.mu.Unlock()
	if e.out.closed {
		return false
	}
	e.out.wg.Add(1)
	return true
}

// runOutside is the worker: it plays the request cue, lists the relay's rooms
// when a session with a first room comes up, and delivers what could not be.
func (e *Engine) runOutside() {
	defer close(e.out.done)
	t := time.NewTicker(outsideTick)
	defer t.Stop()
	for {
		select {
		case <-e.out.stop:
			return
		case <-e.out.kick:
		case <-t.C:
		}
		e.outsideStep()
	}
}

func (e *Engine) outsideStep() {
	e.out.mu.Lock()
	skipped := e.out.skipped
	e.out.skipped = false
	e.out.mu.Unlock()
	if skipped {
		e.syncApprovers()
	}
	e.out.mu.Lock()
	var rooms []*outsideRoom
	for _, o := range e.out.rooms {
		if o.appr != nil {
			rooms = append(rooms, o)
		}
	}
	e.out.mu.Unlock()
	cue := false
	for _, o := range rooms {
		up := o.appr.Connected()
		requests := o.appr.Requests()
		e.out.mu.Lock()
		if up && e.out.newRequestLocked(o.ref, requests) {
			cue = true
		}
		if !up {
			o.listed = false
		}
		list := up && o.first && !o.listed && !o.listing
		flush := up && !o.flushing
		if list {
			o.listing = true
		}
		e.out.mu.Unlock()
		if flush && len(e.undosOf(o.room, o.ref.relay)) > 0 {
			e.startJob(o, &o.flushing, func() { e.flushRoom(o) })
		}
		if list {
			e.startJob(o, &o.listing, func() {
				if e.RefreshRooms(relayID(o.ref.relay)) == nil {
					e.out.mu.Lock()
					o.listed = true
					e.out.mu.Unlock()
					e.notify()
				}
			})
		}
	}
	if cue {
		e.PlayCue(CueRequest)
	}
}

// newRequestLocked reports whether somebody waits in the room who did not when it
// was last called for it. Who no longer waits is forgotten: a relay that
// restarted gives the same numbers again.
func (o *outside) newRequestLocked(ref roomRef, requests []relayctl.Request) bool {
	now := map[seenRequest]bool{}
	for _, r := range requests {
		now[seenRequest{ref, r.WaitID, r.Identity.X25519}] = true
	}
	for k := range o.seen {
		if k.ref == ref && !now[k] {
			delete(o.seen, k)
		}
	}
	found := false
	for k := range now {
		if !o.seen[k] {
			o.seen[k], found = true, true
		}
	}
	return found
}

// startJob runs f on its own goroutine with flag set meanwhile.
func (e *Engine) startJob(o *outsideRoom, flag *bool, f func()) {
	if !e.beginJob() {
		return
	}
	e.out.mu.Lock()
	*flag = true
	e.out.mu.Unlock()
	go func() {
		defer e.out.wg.Done()
		defer func() {
			e.out.mu.Lock()
			*flag = false
			e.out.mu.Unlock()
		}()
		f()
	}()
}

// startOutside runs when the engine was made.
func (e *Engine) startOutside() {
	if !e.out.on {
		close(e.out.done)
		return
	}
	go e.runOutside()
	e.syncApprovers()
}

// closeOutside ends every Approver and waits for what still writes into the data
// directory. silent: the app restarts for an update.
func (e *Engine) closeOutside(silent bool) {
	e.opMu.Lock()
	e.out.mu.Lock()
	was := e.out.closed
	e.out.closed = true
	var refs []roomRef
	for ref := range e.out.rooms {
		refs = append(refs, ref)
	}
	e.out.mu.Unlock()
	for _, ref := range refs {
		e.stopApprover(ref, silent)
	}
	e.opMu.Unlock()
	if !was {
		close(e.out.stop)
	}
	<-e.out.done
	e.out.wg.Wait()
}

// waitConnected returns the Approver's session, trying for a moment if there is
// none: the user asked for something that needs it.
func waitConnected(o *outsideRoom) (*relayctl.Manager, error) {
	if o.appr == nil {
		return nil, o.broken
	}
	if m, ok := o.appr.Manager(); ok {
		return m, nil
	}
	o.appr.Redial()
	// A handshake and the question whether the relay is there at all take 4 s.
	for start := time.Now(); time.Since(start) < 6*time.Second; {
		time.Sleep(50 * time.Millisecond)
		if m, ok := o.appr.Manager(); ok {
			return m, nil
		}
	}
	if err := o.appr.Err(); err != nil {
		return nil, outsideErr(err)
	}
	return nil, ErrRelayNoAnswer
}

// outsideErr gives an error of a manage session the text the UI shows.
func outsideErr(err error) error {
	switch {
	case errors.Is(err, relayctl.ErrNoManage), errors.Is(err, relayctl.ErrUpdateRequired):
		return ErrRelayNeedsUpdate
	case errors.Is(err, relayctl.ErrUnreachable), errors.Is(err, relayctl.ErrNoAnswer), errors.Is(err, relayctl.ErrDisconnected),
		errors.Is(err, relayctl.ErrClosed), errors.Is(err, relayctl.ErrEnded):
		return ErrRelayNoAnswer
	}
	return err
}

// nameKeys are the names the members of a room go by, except the person's own.
func nameKeys(room *hostroom.Room, except [32]byte) map[string]bool {
	out := map[string]bool{}
	for _, m := range room.Members().List() {
		if m.Key != except {
			out[proto.NameKey(m.Name)] = true
		}
	}
	return out
}
