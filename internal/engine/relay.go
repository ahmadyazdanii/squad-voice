package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/e2e"
	"squadvoice/internal/hostdocs"
	"squadvoice/internal/hostroom"
	"squadvoice/internal/identity"
	"squadvoice/internal/invite"
	"squadvoice/internal/members"
	"squadvoice/internal/proto"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaystore"
	"squadvoice/internal/relaywire"
	"squadvoice/internal/server"
	"squadvoice/internal/udpsock"
)

// Relay mode (docs/11, docs/12, docs/02 2.15). The owner's app claims a private
// relay once (ClaimRelay), then hosts its room on it (HostOnRelay): its member
// client connects to the relay with the device key and drives it with the
// relayctl Controller, doing there what the host's own server does in local mode.

// Errors of relay mode, with the text the UI shows.
var (
	ErrBadRelayAddress  = errors.New("That is not a relay address. It starts with SQR1-.")
	ErrNoRelay          = errors.New("That relay is not saved.")
	ErrRelayUnreachable = errors.New("The relay did not answer. The address or the claim code may be wrong, the code may be used up or expired (the relay stays silent in all those cases), or the relay is not running or not reachable from here.")
	ErrRelayVersion     = errors.New("The relay runs another version of SquadVoice. Update the relay and this app to the same version.")
	ErrRelayRoom        = errors.New("This relay was claimed for another room of yours (the room file changed). Claim the relay again.")
	// ErrNotOnRelay: the operation is for a room hosted on a relay.
	ErrNotOnRelay = errors.New("not hosting on a relay")
)

// RelayView is a saved relay as the UI shows it.
type RelayView struct {
	ID      string
	Label   string
	Address string // SQR1-...
	Claimed time.Time
	// Hosting: the room is hosted on this relay now.
	Hosting bool
	// Announcing: the members of the room hosted on this PC are told to move to
	// this relay (docs/11 11.7.2).
	Announcing bool
}

// HostMode says where the room being hosted lives.
type HostMode int

// Host modes.
const (
	HostNone  HostMode = iota
	HostLocal          // on this PC
	HostRelay          // on a private relay
)

// RelayStatusView is what the UI shows about the relay of the room being hosted.
type RelayStatusView struct {
	ID, Label string
	// Connected: the owner's session is up and the relay answered recently.
	Connected                     bool
	Members, MaxMembers, Waiting  int
	EgressKbps, IngressKbps       uint32
	Version                       string
	Uptime                        time.Duration
	RegistryVersion, RulesVersion uint32
	// Err is the last problem pushing the documents or reaching the relay.
	Err string
}

func (e *Engine) relayStore() (*relaystore.Store, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.relayStoreLocked()
}

func (e *Engine) relayStoreLocked() (*relaystore.Store, error) {
	if e.relays != nil {
		return e.relays, nil
	}
	path := ""
	if e.opt.DataDir != "" {
		path = filepath.Join(e.opt.DataDir, "relays.json")
	}
	rs, err := relaystore.Open(path)
	if errors.Is(err, relaystore.ErrDamaged) {
		// It holds the keys and names of the rooms: kept, under a name that no file
		// has yet. A file that only could not be read just now stays where it is.
		if err := keepAside(path); err != nil {
			return nil, err
		}
		e.relaysDamaged = true
		e.log.Warn("the list of relays is damaged: a copy is kept")
		rs, err = relaystore.Open(path)
	}
	if err != nil {
		return nil, err
	}
	e.relays = rs
	return rs, nil
}

// keepAside renames a damaged file to path.bak, or path.bak2 and so on: no
// earlier copy is replaced.
func keepAside(path string) error {
	for i := 1; i <= 1000; i++ {
		to := path + ".bak"
		if i > 1 {
			to += strconv.Itoa(i)
		}
		if _, err := os.Lstat(to); errors.Is(err, fs.ErrNotExist) {
			return os.Rename(path, to)
		}
	}
	return errors.New("engine: too many damaged copies of " + filepath.Base(path))
}

// RelaysDamaged reports that the list of relays could not be read and that the
// damaged file is kept next to it (relays.json.bak): until a relay is claimed
// again, or for the rest of this run.
func (e *Engine) RelaysDamaged() bool {
	_, _ = e.relayStore()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.relaysDamaged || e.opt.DataDir == "" {
		return e.relaysDamaged
	}
	path := filepath.Join(e.opt.DataDir, "relays.json")
	_, err := os.Lstat(path)
	_, bak := os.Lstat(path + ".bak")
	return errors.Is(err, fs.ErrNotExist) && bak == nil
}

// Relays lists the saved relays, newest first.
func (e *Engine) Relays() []RelayView {
	rs, err := e.relayStore()
	if err != nil {
		return nil
	}
	e.mu.Lock()
	var hosting [32]byte
	if e.rh != nil {
		hosting = e.rh.rel.Key
	}
	e.mu.Unlock()
	var out []RelayView
	for _, r := range rs.List() {
		out = append(out, RelayView{ID: r.ID(), Label: r.Label, Address: r.Addr, Claimed: r.Claimed,
			Hosting: hosting == r.Key, Announcing: r.Announcing})
	}
	return out
}

// firstRoomLocked loads what hosting the first room needs: the device identity
// and the room's state. e.mu must be held.
func (e *Engine) firstRoomLocked() (identity.Device, *hostroom.Room, error) {
	ident, err := e.loadIdentity()
	if err != nil {
		return ident, nil, err
	}
	room, err := e.homes.First()
	return ident, room, err
}

// ClaimRelay claims the relay at addr (SQR1-...) with its claim code and saves
// it. The relay makes this device its owner; the room ID registered with it is
// this device's room ID, so that members of the room hosted on this PC can be
// moved to it (docs/11 11.7.2).
func (e *Engine) ClaimRelay(addr, code, label string) (RelayView, error) {
	a, err := relaywire.DecodeAddress(addr)
	if err != nil {
		return RelayView{}, ErrBadRelayAddress
	}
	e.mu.Lock()
	ident, room, err := e.firstRoomLocked()
	e.mu.Unlock()
	if err != nil {
		return RelayView{}, err
	}
	rs, err := e.relayStore()
	if err != nil {
		return RelayView{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, err := relayctl.Claim(ctx, relayctl.DialConfig{Relay: a, Key: ident.X25519, Network: e.opt.ClientNetwork, HandshakeTimeout: 4 * time.Second, Stamper: e.stamper}, code, ident.Sign, room.ID())
	switch {
	case errors.Is(err, relayctl.ErrUpdateRequired):
		return RelayView{}, ErrRelayVersion
	case err != nil:
		return RelayView{}, ErrRelayUnreachable
	}
	conn.Close() // the session of the claim; hosting opens the owner's own
	norm, _ := a.Encode()
	label = strings.TrimSpace(label)
	if label == "" {
		label = "Relay " + norm[len(relaywire.AddressPrefix):][:6]
	}
	rel := relaystore.Relay{Addr: norm, Key: a.Key, Candidates: a.Candidates, Room: room.ID(), Label: label, Claimed: time.Now()}
	if old, ok := rs.Get(a.Key); ok {
		rel.Move, rel.Announcing, rel.Rooms, rel.Name, rel.Creating = old.Move, old.Announcing, old.Rooms, old.Name, old.Creating
	}
	if err := rs.Upsert(rel); err != nil {
		return RelayView{}, err
	}
	e.syncApprovers()
	e.notify()
	return RelayView{ID: rel.ID(), Label: rel.Label, Address: rel.Addr, Claimed: rel.Claimed}, nil
}

// ForgetRelay removes a saved relay from this app. The relay itself is not told
// (to free it, run reset-owner on the relay).
//
// The first room's files stay: it is also the room hosted on this PC. The local
// state of the relay's further rooms is deleted: their keys go with the entry,
// and claiming the relay again needs reset-owner, which removes them there.
func (e *Engine) ForgetRelay(id string) error {
	e.opMu.Lock() // no room of the relay starts meanwhile
	defer e.opMu.Unlock()
	rs, err := e.relayStore()
	if err != nil {
		return err
	}
	rel, ok := rs.ByID(id)
	if !ok {
		return ErrNoRelay
	}
	e.mu.Lock()
	busy := e.rh != nil && e.rh.rel.Key == rel.Key
	e.mu.Unlock()
	if busy {
		return ErrBusy
	}
	defer e.notify()
	defer e.syncApproversOp()
	rooms := []e2e.RoomID{rel.Room}
	for _, sub := range rel.Rooms {
		rooms = append(rooms, sub.Room)
	}
	for _, id := range rooms {
		e.stopApprover(roomRef{rel.Key, id}, false)
		l := e.roomLock(id)
		l.Lock() // an approval that was under way has ended
		defer l.Unlock()
	}
	if err := rs.Remove(rel.Key); err != nil {
		return err
	}
	e.out.mu.Lock()
	delete(e.out.listing, rel.Key)
	e.out.mu.Unlock()
	for _, sub := range rel.Rooms {
		if err := e.homes.Delete(sub.Room); err != nil {
			e.log.Warn("deleting the files of a forgotten room failed", "err", err)
		}
	}
	return nil
}

// SetRelayLabel renames a saved relay.
func (e *Engine) SetRelayLabel(id, label string) error {
	rs, err := e.relayStore()
	if err != nil {
		return err
	}
	rel, ok := rs.ByID(id)
	if !ok {
		return ErrNoRelay
	}
	defer e.notify()
	_, err = rs.Update(rel.Key, func(r *relaystore.Relay) error {
		if label = strings.TrimSpace(label); label != "" {
			r.Label = label
		}
		return nil
	})
	return err
}

// AnnounceRelayMove tells the members of the room hosted on this PC to move to
// the relay: a signed RelayMove goes to each of them over their channel, now and
// in every later local session, until StopRelayMove (docs/11 11.7.2).
func (e *Engine) AnnounceRelayMove(id string) error {
	rs, err := e.relayStore()
	if err != nil {
		return err
	}
	rel, ok := rs.ByID(id)
	if !ok {
		return ErrNoRelay
	}
	e.mu.Lock()
	ident, first, err := e.firstRoomLocked()
	e.mu.Unlock()
	if err != nil {
		return err
	}
	room := first.ID()
	if room != rel.Room {
		return ErrRelayRoom
	}
	raw, err := rel.Address().Marshal()
	if err != nil {
		return err
	}
	ver, err := rs.NextMoveVersion(rel.Key)
	if err != nil {
		return err
	}
	signed, err := (&e2e.RelayMove{Room: room, Version: ver, Address: raw}).Sign(ident.Sign)
	if err != nil {
		return err
	}
	for _, o := range rs.List() {
		if o.Key != rel.Key && o.Announcing {
			_, _ = rs.Update(o.Key, func(r *relaystore.Relay) error {
				r.Announcing = false // one move at a time
				return nil
			})
		}
	}
	defer e.notify()
	_, err = rs.Update(rel.Key, func(r *relaystore.Relay) error {
		r.Move, r.Announcing = signed, true
		return nil
	})
	return err
}

// StopRelayMove stops telling the room's members to move.
func (e *Engine) StopRelayMove(id string) error {
	rs, err := e.relayStore()
	if err != nil {
		return err
	}
	rel, ok := rs.ByID(id)
	if !ok {
		return ErrNoRelay
	}
	defer e.notify()
	_, err = rs.Update(rel.Key, func(r *relaystore.Relay) error {
		r.Announcing = false
		return nil
	})
	return err
}

// currentMove returns the RelayMove local sessions hand to their members.
func (e *Engine) currentMove() []byte {
	rs, err := e.relayStore()
	if err != nil {
		return nil
	}
	for _, r := range rs.List() {
		if r.Announcing && len(r.Move) > 0 {
			return r.Move
		}
	}
	return nil
}

// onRelayMove runs when the owner of the room this session is in sent a valid
// RelayMove: the saved room now points at the relay.
func (e *Engine) onRelayMove(mv *e2e.RelayMove, signed []byte) {
	a, err := relaywire.Unmarshal(mv.Address)
	if err != nil {
		return
	}
	e.mu.Lock()
	old, ok := e.rooms.Get(e.hostKey)
	e.mu.Unlock()
	if !ok || old.RoomID != mv.Room || old.Relay {
		return
	}
	if mv.Version <= old.MoveVersion {
		return
	}
	nr := old
	nr.HostKey, nr.Candidates, nr.Relay, nr.MoveVersion = a.Key, a.Candidates, true, mv.Version
	nr.Registry, nr.Rules, nr.Pass, nr.NameDoc = nil, nil, nil, nil
	// The saved room keeps its label and its place in the list (LastJoined is
	// the order); only where it lives changes.
	// Volumes and mutes are kept per host key; the people are the same. They go
	// first, so that the moved room never shows without them, and what is changed
	// later in this session is kept under the new key too.
	e.movePrefs(old.HostKey, nr.HostKey)
	if err := e.rooms.Upsert(nr); err != nil {
		e.log.Warn("saving the moved room failed", "err", err)
		e.movePrefs(nr.HostKey, old.HostKey)
		return
	}
	if nr.HostKey != old.HostKey {
		_ = e.rooms.Remove(old.HostKey)
	}
	e.notify()
}

func (e *Engine) movePrefs(from, to [32]byte) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cfg.MoveHostPrefs(from, to)
	if e.prefKey == from {
		e.prefKey = to
	}
}

// ---- hosting on a relay -----------------------------------------------------

// guestInfo is a person this host allowed once.
type guestInfo struct {
	name string
	sign []byte
	pass []byte
	id   e2e.PassID
	seen time.Time // last time the relay listed them
}

// relayHost is the owner's side of one hosted room on a relay.
type relayHost struct {
	e    *Engine
	rel  relaystore.Relay
	addr *relaywire.Address // of the hosted room: the relay's addresses and the room's key
	ctl  *relayctl.Controller
	sess *client.Session
	id   e2e.PublicIdentity
	sign []byte
	room *hostroom.Room // the hosted room; all of its state comes from here
	docs *hostdocs.Docs // room's signed documents
	// release gives the documents back (useDocs).
	release func()

	mu     sync.Mutex
	locked bool
	guests map[[32]byte]*guestInfo
	codes  map[[8]byte]string
	errStr string

	// name is the signed room name the session hands to the members (nil: none).
	name atomic.Pointer[[]byte]

	kick chan struct{}
	stop chan struct{}
	done chan struct{}

	// Work that runs on its own goroutine (a guest pass ending) is counted in bg
	// and cut short through base, so stopRelayHost can wait for all of it: none of
	// it may write into the data folder after the engine was closed. ending is
	// set under mu, and nothing starts after it.
	bg         sync.WaitGroup
	base       context.Context
	cancelBase context.CancelFunc
	ending     bool
}

// members are the remembered members of the hosted room.
func (rh *relayHost) members() *members.Store { return rh.room.Members() }

func (rh *relayHost) wake() {
	select {
	case rh.kick <- struct{}{}:
	default:
	}
}

func (rh *relayHost) setErr(s string) {
	rh.mu.Lock()
	rh.errStr = s
	rh.mu.Unlock()
}

// keyOf is the transport key of the user the relay admitted under uid (the
// relay reports it to its owner).
func (rh *relayHost) keyOf(uid uint8) ([32]byte, bool) {
	for _, m := range rh.ctl.Snapshot().Members {
		if m.UID == uid {
			return m.Key, true
		}
	}
	return [32]byte{}, false
}

func (rh *relayHost) onControl(pl []byte) {
	rh.ctl.Handle(pl)
}

// vet decides whether a user the relay admitted may be listed under this
// identity: a remembered member must show the signing key it is remembered
// with, a person allowed once the one it first showed. Anyone else is left to
// the pass the person shows (client.HostConfig).
func (rh *relayHost) vet(id e2e.PublicIdentity, name string) bool {
	if rh.members().Has(id.X25519) {
		return vetMember(rh.members(), id)
	}
	rh.mu.Lock()
	defer rh.mu.Unlock()
	if g := rh.guests[id.X25519]; g != nil {
		return bytes.Equal(g.sign, id.Ed25519)
	}
	return false
}

func (rh *relayHost) guestName(id e2e.PublicIdentity) (string, bool) {
	rh.mu.Lock()
	defer rh.mu.Unlock()
	if g := rh.guests[id.X25519]; g != nil && bytes.Equal(g.sign, id.Ed25519) {
		return g.name, true
	}
	return "", false
}

// rules is what the room rules say now.
func (rh *relayHost) rules() hostdocs.Rules {
	pol := rh.room.Policies()
	rh.mu.Lock()
	locked := rh.locked
	rh.mu.Unlock()
	return hostdocs.Rules{Share: e2e.Policy(policyOf(pol.Share)), Music: e2e.Policy(policyOf(pol.Music)),
		VideoLimitKbps: pol.VideoLimitKbps, Locked: locked}
}

// ownName is what the owner called this room (empty: nothing). It never falls
// back to the relay's label, which is the owner's alone.
func ownName(rel relaystore.Relay, room e2e.RoomID) string {
	if room == rel.Room {
		return rel.Name
	}
	sub, _ := rel.Further(room)
	return sub.Name
}

// hostedName is ownName of the hosted room as saved now. e.mu must not be held.
func (e *Engine) hostedName(rh *relayHost) string {
	rs, err := e.relayStore()
	if err != nil {
		return ""
	}
	rel, ok := rs.Get(rh.rel.Key)
	if !ok {
		return ""
	}
	return ownName(rel, rh.room.ID())
}

// signName keeps the signed name of the hosted room current. It is for the
// members alone: the relay is never given it.
func (rh *relayHost) signName() {
	signed, err := rh.docs.RoomName(rh.e.hostedName(rh))
	if err != nil {
		rh.e.log.Warn("signing the room name failed", "err", err)
	}
	rh.name.Store(&signed)
}

// syncDocs signs what changed and makes the relay hold the newest documents.
func (rh *relayHost) syncDocs() {
	rh.signName()
	if _, _, err := rh.docs.UpdateRegistryFrom(rh.members().List); err != nil {
		rh.e.log.Warn("signing the member registry failed", "err", err)
	}
	if _, err := rh.docs.UpdateRules(rh.rules()); err != nil {
		rh.e.log.Warn("signing the room rules failed", "err", err)
	}
	rh.pushDocs()
}

// pushDocs sends the relay the documents it does not hold yet (by the versions
// it reports). It is called on every change, every second, and so after every
// reconnect, until the relay says it has them.
func (rh *relayHost) pushDocs() bool {
	snap := rh.ctl.Snapshot()
	if !snap.HaveStatus || time.Since(snap.Updated) > 6*time.Second || rh.sess.State() != client.StateConnected {
		return false
	}
	ctx, cancel := context.WithTimeout(rh.base, 4*time.Second)
	defer cancel()
	ok := true
	if signed, r := rh.docs.Registry(); r != nil && snap.Status.RegistryVersion < r.Version {
		if err := rh.ctl.PushRegistry(ctx, signed); err != nil {
			rh.setErr("The relay did not take the member list: " + err.Error())
			ok = false
		}
	}
	if signed, r := rh.docs.Rules(); r != nil && snap.Status.RulesVersion < r.Version {
		if err := rh.ctl.PushRules(ctx, signed); err != nil {
			rh.setErr("The relay did not take the room rules: " + err.Error())
			ok = false
		}
	}
	if ok {
		rh.setErr("")
	}
	return ok
}

// pushNow brings the documents to the relay and waits for its answer; the
// decisions that need the relay to know first (a member is remembered, a member
// is removed) call it before they act.
func (rh *relayHost) pushNow() error {
	if _, _, err := rh.docs.UpdateRegistryFrom(rh.members().List); err != nil {
		return err
	}
	if _, err := rh.docs.UpdateRules(rh.rules()); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(rh.base, 6*time.Second)
	defer cancel()
	snap := rh.ctl.Snapshot()
	if signed, r := rh.docs.Registry(); r != nil && snap.Status.RegistryVersion < r.Version {
		if err := rh.ctl.PushRegistry(ctx, signed); err != nil {
			return err
		}
	}
	if signed, r := rh.docs.Rules(); r != nil && snap.Status.RulesVersion < r.Version {
		if err := rh.ctl.PushRules(ctx, signed); err != nil {
			return err
		}
	}
	return nil
}

func (rh *relayHost) run() {
	defer close(rh.done)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	wasUp := false
	for {
		// After every (re)connect the owner asks the relay for its state at once
		// and brings the documents up to date.
		up := rh.sess.State() == client.StateConnected
		if up && !wasUp {
			ctx, cancel := rh.ctx()
			_ = rh.ctl.Sync(ctx)
			cancel()
		}
		wasUp = up
		rh.syncDocs()
		rh.forgetGuests()
		rh.e.confirmHosted(rh)
		select {
		case <-rh.stop:
			return
		case <-rh.kick:
		case <-t.C:
		}
	}
}

// guestGoneAfter is how long a guest may be away from the relay before the owner
// gives up on its pass (the nanoseconds of a duration; tests shorten it).
var guestGoneAfter atomic.Int64

func init() { guestGoneAfter.Store(int64(3 * time.Minute)) }

// forgetGuests drops the passes of people who are no longer in the relay.
func (rh *relayHost) forgetGuests() {
	snap := rh.ctl.Snapshot()
	if !snap.HaveMembers || time.Since(snap.Updated) > 6*time.Second {
		return
	}
	present := map[[32]byte]bool{}
	for _, m := range snap.Members {
		present[m.Key] = true
	}
	now := time.Now()
	rh.mu.Lock()
	var gone [][32]byte
	var goneIDs []e2e.PassID
	for k, g := range rh.guests {
		if present[k] {
			g.seen = now
		} else if now.Sub(g.seen) > time.Duration(guestGoneAfter.Load()) {
			gone = append(gone, k)
			goneIDs = append(goneIDs, g.id)
			delete(rh.guests, k)
		}
	}
	rh.mu.Unlock()
	for _, k := range gone {
		rh.sess.RevokePass(k)
	}
	for _, id := range goneIDs {
		rh.endPass(id) // nobody may use a pass of a guest we gave up on
	}
}

// endPass ends a guest pass for good: the registry the owner signs lists it, so
// the relay, the members and this app refuse it from then on. The registry is
// pushed before the caller goes on (a kick follows).
func (rh *relayHost) endPass(id e2e.PassID) error {
	if id == (e2e.PassID{}) {
		return nil
	}
	_, forced, err := rh.docs.EndPass(id)
	rh.dropForcedPasses(forced)
	if err != nil {
		return err
	}
	return rh.pushNow()
}

// endPassLater ends a pass in the background (after a failure that must not wait
// for the relay), and tries again at the next change if it cannot.
func (rh *relayHost) endPassLater(id e2e.PassID) {
	if err := rh.endPass(id); err != nil {
		rh.e.log.Warn("ending a guest pass failed", "err", err)
		rh.wake()
	}
}

// dropForcedPasses forgets the guests whose passes ended because too many passes
// ended above the minimum for the registry to list them (hostdocs.EndPass): the
// registry that follows sends them away.
func (rh *relayHost) dropForcedPasses(ids []e2e.PassID) {
	if len(ids) == 0 {
		return
	}
	var keys [][32]byte
	rh.mu.Lock()
	for k, g := range rh.guests {
		for _, id := range ids {
			if g.id == id {
				keys = append(keys, k)
				delete(rh.guests, k)
			}
		}
	}
	rh.mu.Unlock()
	for _, k := range keys {
		rh.sess.RevokePass(k)
	}
}

// passEnded handles a guest saying, on its own channel, that its pass ends.
func (rh *relayHost) passEnded(id e2e.PassID, device [32]byte) {
	rh.mu.Lock()
	g := rh.guests[device]
	known := g != nil && g.id == id
	if known {
		delete(rh.guests, device)
	}
	rh.mu.Unlock()
	if shown, ok := rh.sess.GuestPassShown(device); ok && shown == id {
		known = true
	}
	if !known {
		return
	}
	rh.sess.RevokePass(device)
	rh.spawn(func() {
		if err := rh.endPass(id); err != nil {
			rh.e.log.Warn("ending a guest pass failed", "err", err)
			rh.wake()
		}
	})
}

// HostOnRelay hosts the first room on a saved relay: the owner's member client
// connects to it and everything the host does in local mode goes through the
// relay's owner control messages. No port is opened on this PC.
func (e *Engine) HostOnRelay(id string) error { return e.hostRelay(id, e2e.RoomID{}, nil) }

// hostRelay is HostOnRelay for one room of the relay: roomID names a further room
// of the saved relay; zero or the relay's own room ID is the first room. No user
// interface names a further room yet (docs/14, 14.8). carry is set after an
// update restart.
func (e *Engine) hostRelay(id string, roomID e2e.RoomID, carry *hostCarry) error {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	if err := e.enterRoom(id, roomID); err != nil {
		e.syncApproversOp()
		return err
	}
	// Registered before e.mu is taken, so that it runs after it is let go: when
	// the room did not start, it is watched again.
	started := false
	defer func() {
		if !started {
			e.syncApproversOp()
		}
	}()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sess != nil || e.closed {
		return ErrBusy
	}
	rs, err := e.relayStoreLocked()
	if err != nil {
		return err
	}
	rel, ok := rs.ByID(id)
	if !ok {
		return ErrNoRelay
	}
	ident, err := e.loadIdentity()
	if err != nil {
		return err
	}
	// The room's public key, and the key the per-person preferences of this
	// session are kept under: the device's for the first room (as for the room on
	// this PC), the room's own for a further room.
	key, prefKey, want := rel.Key, ident.X25519.Public, rel.Room
	var room *hostroom.Room
	if sub, ok := rel.Further(roomID); ok {
		key, prefKey, want = sub.Key, sub.Key, sub.Room
		room, err = e.homes.Further(sub.Room)
	} else if roomID != (e2e.RoomID{}) && roomID != rel.Room {
		return ErrRelayRoom
	} else {
		room, err = e.homes.First()
	}
	if err != nil {
		return err
	}
	if carry != nil {
		if err := room.State().Adopt(carry.Room, carry.Epoch); err != nil {
			return err
		}
	}
	if room.ID() != want {
		return ErrRelayRoom
	}
	self := ownerIdentity(ident)
	docs, release, err := e.useDocs(room, ident)
	if err != nil {
		return err
	}
	defer func() {
		if !started {
			release()
		}
	}()
	if carry != nil {
		_ = docs.Adopt(carry.Registry, carry.Rules)
	}
	addr := rel.Address()
	addr.Key = key
	rh := &relayHost{e: e, rel: rel, addr: addr, room: room, docs: docs, release: release, id: self,
		guests: map[[32]byte]*guestInfo{}, codes: map[[8]byte]string{},
		kick: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	rh.base, rh.cancelBase = context.WithCancel(context.Background())
	rh.sign = ident.Sign
	if _, r := docs.Rules(); r != nil {
		rh.locked = r.Locked // the lock is part of the signed rules and survives a restart
	}
	// The people allowed once who are still in the room (or were when the app last
	// ran) come back with their passes: the passes that were issued and have not
	// ended are kept next to registry.sig. A guest that is gone is given up on by
	// the usual rule (guestGoneAfter), which ends its pass in the registry, so no
	// pass of an earlier run stays alive for ever. A carry from an update restart
	// names the same passes: it adds nothing the file does not hold.
	var superseded []e2e.PassID
	for _, lp := range docs.LivePasses() { // lowest issue number first: the newest pass of a person wins
		if old := rh.guests[lp.Guest.X25519]; old != nil {
			superseded = append(superseded, old.id)
		}
		rh.guests[lp.Guest.X25519] = &guestInfo{sign: bytes.Clone(lp.Guest.Ed25519), name: lp.Name, pass: lp.Signed, id: lp.ID, seen: time.Now()}
	}
	for _, id := range superseded {
		if _, _, err := docs.EndPass(id); err != nil {
			e.log.Warn("ending a guest pass failed", "err", err)
		}
	}
	hostCfg := &client.HostConfig{
		Room: room.ID(), Epochs: room.State(), KeyOf: rh.keyOf, Vet: rh.vet, GuestName: rh.guestName, PassEnded: rh.passEnded,
		Docs: func() ([]byte, []byte) {
			reg, _ := docs.Registry()
			rules, _ := docs.Rules()
			return reg, rules
		},
		RoomName: func() []byte {
			if p := rh.name.Load(); p != nil {
				return *p
			}
			return nil
		},
	}
	m := new(udpsock.Meter)
	sess := e.newSession(ident.X25519, ident, nil, m, hostCfg, rh.onControl)
	rh.sess = sess
	rh.ctl = relayctl.New(sess.SendControl)
	rh.ctl.OnChange(func() {
		e.checkNewPending()
		e.notify()
	})
	e.rh = rh
	e.beginLocked(sess, nil, prefKey, m)
	if err := sess.ConnectRelayHost(key, rel.Candidates); err != nil {
		e.rh = nil
		e.abortUnlocked()
		return err
	}
	e.rhw.Store(rh)
	go rh.run()
	started = true
	return nil
}

// enterRoom prepares a room of a saved relay for the owner's session: its
// Approver stops (without a word, so that who waits is still there) and what an
// unfinished approval left is taken out of its files. opMu must be held.
func (e *Engine) enterRoom(id string, roomID e2e.RoomID) error {
	e.mu.Lock()
	busy := e.sess != nil || e.closed
	e.mu.Unlock()
	if busy {
		return ErrBusy
	}
	_, rel, err := e.savedRelay(id)
	if err != nil {
		return err
	}
	if roomID == (e2e.RoomID{}) {
		roomID = rel.Room
	}
	if _, _, ok := roomKey(rel, roomID); !ok {
		return nil // hostRelay says what is wrong
	}
	ref := roomRef{rel.Key, roomID}
	e.out.mu.Lock()
	deleting := e.out.deleting[ref]
	e.out.mu.Unlock()
	if deleting {
		return ErrBusy
	}
	e.stopApprover(ref, true)
	l := e.roomLock(roomID)
	l.Lock() // an approval that was under way has ended
	defer l.Unlock()
	room, err := e.openRoom(rel, roomID)
	if err != nil {
		return nil // as above
	}
	return e.revertBeforeHosting(room)
}

// stopRelayHost stops the relay host's loop (before the session ends).
func (e *Engine) stopRelayHost(rh *relayHost) {
	if rh == nil {
		return
	}
	e.rhw.CompareAndSwap(rh, nil)
	rh.mu.Lock()
	rh.ending = true
	rh.mu.Unlock()
	close(rh.stop)
	rh.cancelBase() // a call that waits for the relay gives up now
	<-rh.done
	rh.bg.Wait()
}

// endPassHook, when set, runs first in every background job of a relay host
// (tests slow it down to catch one that outlives the engine).
var endPassHook atomic.Pointer[func()]

// spawn runs f on its own goroutine, which stopRelayHost waits for. After the
// host was stopped it does nothing: the pass that was to end is ended by the
// usual rule (guestGoneAfter) when the room is hosted again.
func (rh *relayHost) spawn(f func()) {
	rh.mu.Lock()
	if rh.ending {
		rh.mu.Unlock()
		return
	}
	rh.bg.Add(1)
	rh.mu.Unlock()
	go func() {
		defer rh.bg.Done()
		if h := endPassHook.Load(); h != nil {
			(*h)()
		}
		f()
	}()
}

// relayHostOf returns the relay host of the running session.
func (e *Engine) relayHostOf() (*relayHost, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.rh == nil {
		return nil, ErrNotOnRelay
	}
	return e.rh, nil
}

// ---- what the host does, through the relay -----------------------------------

func (rh *relayHost) ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(rh.base, 6*time.Second)
}

func (rh *relayHost) createInvite(expiry time.Duration, uses int) (string, error) {
	ctx, cancel := rh.ctx()
	defer cancel()
	inv, err := rh.ctl.CreateInvite(ctx, rh.addr, rh.id, rh.room.ID(), invite.Options{Expiry: expiry, Uses: uses})
	if err != nil {
		if errors.Is(err, relayctl.ErrNoAnswer) || errors.Is(err, client.ErrNotConnected) {
			return "", errors.New("The relay does not answer. Wait for the connection and try again.")
		}
		return "", err
	}
	rh.mu.Lock()
	rh.codes[inv.ID] = inv.Code
	rh.mu.Unlock()
	return inv.Code, nil
}

// pending lists the people waiting at the relay, with the name and the safety
// code from their join request.
func (rh *relayHost) pending() []server.PendingInfo {
	snap := rh.ctl.Snapshot()
	joins := rh.sess.Joins()
	names := map[string]int{}
	for _, u := range rh.sess.Status().Roster {
		names[proto.NameKey(u.Name)]++
	}
	var out []server.PendingInfo
	for _, w := range snap.Waiting {
		for _, j := range joins {
			if j.Identity.X25519 == w.Key {
				out = append(out, server.PendingInfo{ID: w.ID, Name: j.Name, Key: w.Key, Fingerprint: proto.Fingerprint(w.Key),
					SafetyCode: j.SafetyCode, Since: time.Now().Add(-time.Duration(w.AgeSec) * time.Second)})
				names[proto.NameKey(j.Name)]++
				break
			}
		}
	}
	for i := range out {
		out[i].DuplicateName = names[proto.NameKey(out[i].Name)] > 1
	}
	return out
}

// takenNames are the names in use now: the people in the room and the members
// the registry names.
func (rh *relayHost) takenNames() map[string]bool {
	taken := map[string]bool{}
	for _, u := range rh.sess.Status().Roster {
		taken[proto.NameKey(u.Name)] = true
	}
	for _, m := range rh.members().List() {
		taken[proto.NameKey(m.Name)] = true
	}
	rh.mu.Lock()
	for _, g := range rh.guests {
		taken[proto.NameKey(g.name)] = true
	}
	rh.mu.Unlock()
	return taken
}

func (rh *relayHost) allow(id uint32, remember bool) error {
	if err := rh.e.settleHosted(rh); err != nil {
		return err
	}
	var pi *server.PendingInfo
	pend := rh.pending()
	for i := range pend {
		if pend[i].ID == id {
			pi = &pend[i]
		}
	}
	if pi == nil {
		return server.ErrNotFound
	}
	var ident e2e.PublicIdentity
	for _, j := range rh.sess.Joins() {
		if j.Identity.X25519 == pi.Key {
			ident = j.Identity
		}
	}
	if len(ident.Ed25519) == 0 {
		return server.ErrNotFound
	}
	ctx, cancel := rh.ctx()
	defer cancel()
	if remember {
		was := rh.members().Has(pi.Key)
		if err := rh.members().AddIdentity(pi.Key, pi.Name, ident.Ed25519, time.Now()); err != nil {
			return err
		}
		// The relay learns who is remembered before it admits the person, so
		// there is no moment in which the person is in and the registry is not.
		if err := rh.pushNow(); err != nil {
			if !was {
				_, _ = rh.members().Remove(pi.Key)
				_ = rh.pushNow()
			}
			return err
		}
		// A pass the person held from an earlier "allow once" is not needed any more
		// (the registry admits it) and must not outlive its removal from the registry:
		// it ends now, with the registry already pushed.
		rh.mu.Lock()
		var older e2e.PassID
		if old := rh.guests[pi.Key]; old != nil {
			older = old.id
			delete(rh.guests, pi.Key)
		}
		rh.mu.Unlock()
		if older != (e2e.PassID{}) {
			rh.sess.RevokePass(pi.Key)
			_ = rh.endPass(older)
		}
		if err := rh.ctl.Allow(ctx, id); err != nil {
			if !was {
				_, _ = rh.members().Remove(pi.Key)
				rh.wake()
			}
			return relayErr(err)
		}
		rh.wake()
		return nil
	}
	name := uniqueNameIn(pi.Name, rh.takenNames())
	pass, pid, err := rh.docs.IssuePass(ident, name)
	if err != nil {
		return err
	}
	rh.mu.Lock()
	var older e2e.PassID
	if old := rh.guests[pi.Key]; old != nil {
		older = old.id
	}
	rh.guests[pi.Key] = &guestInfo{name: name, sign: bytes.Clone(ident.Ed25519), pass: pass, id: pid, seen: time.Now()}
	rh.mu.Unlock()
	if older != (e2e.PassID{}) {
		_ = rh.endPass(older) // the person is allowed again with a new pass
	}
	rh.sess.GrantPass(pi.Key, pass)
	if err := rh.ctl.AllowOnce(ctx, id, pass); err != nil {
		rh.mu.Lock()
		delete(rh.guests, pi.Key)
		rh.mu.Unlock()
		rh.sess.RevokePass(pi.Key)
		rh.spawn(func() { rh.endPassLater(pid) }) // the pass was never used, and must not keep the minimum down
		return relayErr(err)
	}
	return nil
}

func relayErr(err error) error {
	switch {
	case errors.Is(err, relayctl.ErrNotFound):
		return server.ErrNotFound
	case errors.Is(err, relayctl.ErrFull):
		return server.ErrRoomFull
	case errors.Is(err, relayctl.ErrNoAnswer), errors.Is(err, client.ErrNotConnected):
		return errors.New("The relay does not answer. Try again in a moment.")
	}
	return err
}

func uniqueNameIn(base string, taken map[string]bool) string {
	base = proto.SanitizeName(base) // a name from an older version may be laxer than ours
	if !taken[proto.NameKey(base)] {
		return base
	}
	for n := 2; ; n++ {
		suffix := fmt.Sprintf(" (%d)", n)
		cand := proto.TruncateName(base, proto.MaxNameBytes-len(suffix)) + suffix
		if !taken[proto.NameKey(cand)] {
			return cand
		}
	}
}

func (rh *relayHost) deny(id uint32) error {
	ctx, cancel := rh.ctx()
	defer cancel()
	return relayErr(rh.ctl.Deny(ctx, id))
}

// uidKey finds the transport key of a user the relay lists.
func (rh *relayHost) uidKey(uid uint8) ([32]byte, bool) { return rh.keyOf(uid) }

// kick removes a user. A remembered member is also taken out of the registry,
// first and for good: the relay's ban lasts only until it restarts.
func (rh *relayHost) kickUser(uid uint8) error {
	key, ok := rh.uidKey(uid)
	if !ok {
		return server.ErrNotFound
	}
	if rh.members().Has(key) {
		if _, err := rh.members().Remove(key); err != nil {
			return err
		}
		if err := rh.pushNow(); err != nil {
			return relayErr(err)
		}
	}
	// A person allowed once loses the pass first and for good: the registry that
	// lists it is pushed before the kick, so that a relay that restarts, a
	// forwarder that readmits the guest and every member refuse the pass.
	rh.mu.Lock()
	var pid e2e.PassID
	if g := rh.guests[key]; g != nil {
		pid = g.id
		delete(rh.guests, key)
	}
	rh.mu.Unlock()
	if shown, ok := rh.sess.GuestPassShown(key); ok && pid == (e2e.PassID{}) {
		pid = shown
	}
	if pid != (e2e.PassID{}) {
		rh.sess.RevokePass(key)
		if err := rh.endPass(pid); err != nil {
			return relayErr(err)
		}
	}
	ctx, cancel := rh.ctx()
	defer cancel()
	err := rh.ctl.Kick(ctx, uid)
	if errors.Is(err, relayctl.ErrNotFound) {
		return nil // the registry already removed them
	}
	return relayErr(err)
}

func (rh *relayHost) removeMember(key [32]byte) error {
	if _, err := rh.members().Remove(key); err != nil {
		return err
	}
	if err := rh.pushNow(); err != nil {
		return relayErr(err)
	}
	// A person who also holds a guest pass of the room (it was allowed once before
	// it was remembered) loses it too, or the pass would let it back in: the
	// registry that removed it is pushed first, then the one that ends the pass.
	rh.mu.Lock()
	var pid e2e.PassID
	if g := rh.guests[key]; g != nil {
		pid = g.id
		delete(rh.guests, key)
	}
	rh.mu.Unlock()
	if shown, ok := rh.sess.GuestPassShown(key); ok && pid == (e2e.PassID{}) {
		pid = shown
	}
	if pid != (e2e.PassID{}) {
		rh.sess.RevokePass(key)
		return relayErr(rh.endPass(pid))
	}
	return nil
}

// status describes the relay for the snapshot.
func (rh *relayHost) status() *RelayStatusView {
	snap := rh.ctl.Snapshot()
	rh.mu.Lock()
	errStr := rh.errStr
	rh.mu.Unlock()
	v := &RelayStatusView{ID: rh.rel.ID(), Label: rh.rel.Label, Err: errStr}
	if snap.HaveStatus {
		s := snap.Status
		v.Connected = time.Since(snap.Updated) < 8*time.Second && rh.sess.State() == client.StateConnected
		v.Members, v.MaxMembers, v.Waiting = int(s.Members), int(s.MaxMembers), int(s.Waiting)
		v.EgressKbps, v.IngressKbps, v.Version = s.EgressKbps, s.IngressKbps, s.Version
		v.Uptime = time.Duration(s.UptimeSeconds) * time.Second
		v.RegistryVersion, v.RulesVersion = s.RegistryVersion, s.RulesVersion
	}
	return v
}

func (rh *relayHost) invites() []invite.Info {
	var out []invite.Info
	now := time.Now()
	for _, i := range rh.ctl.Snapshot().Invites {
		out = append(out, invite.Info{ID: i.ID, Expires: now.Add(time.Duration(i.SecondsLeft) * time.Second), UsesLeft: int(i.UsesLeft), Reserved: i.Reserved})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Expires.Before(out[b].Expires) })
	return out
}

func (rh *relayHost) memberList() []server.MemberInfo {
	online := map[[32]byte]bool{}
	for _, m := range rh.ctl.Snapshot().Members {
		online[m.Key] = true
	}
	var out []server.MemberInfo
	for _, m := range rh.members().List() {
		out = append(out, server.MemberInfo{Key: m.Key, Fingerprint: proto.Fingerprint(m.Key), Name: m.Name, Added: m.Added,
			Online: online[m.Key], CanJoinWithoutOwner: !m.NeedsOwner})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Added.Before(out[b].Added) })
	return out
}

// SetMemberCanJoinWithoutOwner switches whether a remembered member may join a
// relay room while the owner is away (the registry flag, on by default). The
// relay and the members learn it from the new signed registry.
func (e *Engine) SetMemberCanJoinWithoutOwner(key [32]byte, can bool) error {
	e.mu.Lock()
	room, rh := e.hostedRoomLocked(), e.rh
	var err error
	if room == nil {
		_, room, err = e.firstRoomLocked()
	}
	e.mu.Unlock()
	if err != nil {
		return err
	}
	if _, err := room.Members().SetNeedsOwner(key, !can); err != nil {
		return err
	}
	if rh != nil {
		if err := rh.pushNow(); err != nil {
			return relayErr(err)
		}
	}
	e.refreshDocs()
	e.notify()
	return nil
}

// exportRelayCarry is exportCarry for a room on a relay: the room ID and epoch,
// the documents, and the people allowed once who are in the room (their pass
// names and signing keys; the passes themselves are held by the relay).
func exportRelayCarry(rh *relayHost) *hostCarry {
	c := &hostCarry{Room: rh.room.ID(), Epoch: rh.room.State().Last()}
	c.Registry, _ = rh.docs.Registry()
	c.Rules, _ = rh.docs.Rules()
	rh.mu.Lock()
	for k, g := range rh.guests {
		c.Pins = append(c.Pins, hostPin{X25519: k, Ed25519: bytes.Clone(g.sign), Name: g.name, PassID: g.id})
	}
	rh.mu.Unlock()
	return c
}
