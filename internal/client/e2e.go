package client

import (
	"bytes"
	"crypto/ed25519"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/proto"
)

// The end-to-end layer of a session (protocol v2, docs/11-e2e-and-relay.md).
//
// Everything a member sends to the room is sealed with keys only the members
// have. The forwarder (the host's server part) routes packets by a small clear
// header and holds no key. Who the members are is decided by the host, who
// signs the member list; the members open pairwise Noise channels, relayed by
// the forwarder as opaque datagrams, to learn that list and to hand each other
// their sender keys.
//
//	guest  ──IK──▶  host        join request, signed member list, sender keys
//	guest  ◀─KK─▶  guest        sender keys (the lower X25519 key initiates)
//
// All of it is soft state: datagrams can be lost, so every item is repeated on
// a decaying schedule (see sched) and handled idempotently.

// member is the e2e state of one session. Its methods take m.mu unless named
// *Locked. Nothing here calls back into Session while holding m.mu.
type member struct {
	s   *Session
	log *slog.Logger

	x      proto.Keypair
	sign   ed25519.PrivateKey
	self   e2e.PublicIdentity
	room   e2e.RoomID
	host   e2e.PublicIdentity // the pinned room authority (self for the host)
	isHost bool
	name   string
	hostCf *HostConfig

	kr *e2e.Keyring
	// tracker accepts the host's member lists; nil while a member that knows only
	// the host's device key (a room saved by protocol v1) has not learned the
	// host's signing key yet (learn).
	tracker atomic.Pointer[e2e.RosterTracker]
	learn   bool

	// Seal keys, read on the send paths without m.mu.
	room_  atomic.Pointer[sealState]
	share_ atomic.Pointer[sealState]
	// selfUID is this session's user ID on the current link (0: none).
	selfUID atomic.Int32
	// inRoster says the accepted member list holds this device under selfUID.
	inRoster atomic.Bool

	// Counters, for tests and diagnostics.
	noKey, openFail atomic.Uint64

	kick  chan struct{}
	appMu sync.Mutex
	app   appName
	dirty bool // something the session shows changed (guarded by mu)

	mu       sync.Mutex
	roster   *e2e.Roster
	hostUID  uint8
	link     bool // a transport link is up
	peers    map[uint8]*peer
	pend     map[pendKey]pendingKey
	shareKID uint8
	joinReq  []byte // a guest's marshalled join request
	out      bucket

	// Watching (docs/11 11.9): a share key goes only to the members who asked
	// for it. watching is what this member asks; watchers is who asked this
	// member, which holds a share key while it shares.
	watching map[uint8]*watchOut
	stops    map[uint8]*stopOut
	watchers map[uint8]*watcherIn
	// rotateWant: a watcher left, so the share key must be replaced; lastRot
	// spaces replacements so a member who flaps cannot force a keyframe storm.
	rotateWant bool
	lastRot    time.Time
	// Hooks to run after m.mu is released (see flush).
	fireKeyframe bool
	fireRekey    bool
	keyedIn      []uint8

	// Relay rooms (docs/02 2.15): see away.go.
	relay bool
	rl    relayState
	// tx, if set, takes the opaque pairwise datagrams instead of the link (tests).
	tx func(to uint8, op []byte) bool

	// Host authority.
	joins    map[uint8]*joinEntry
	fwd      []uint8 // user IDs the forwarder admitted, from its last roster
	fwdKnown bool
	signed   []byte // the last signed roster, for repeats
	// bumps asks for a new epoch although the members are the same: a listed
	// member opened a new channel to the host, so its program may have restarted
	// and its keyring is empty. Every member then rekeys, so a key that member
	// was given before is never given again (see renewal.go).
	bumps map[[32]byte]*bumpMark

	// What this member must not give a device again (see renewal.go).
	keyGen   uint64
	floors   map[[32]byte]uint64
	floorAll uint64
	forced   map[[32]byte]time.Time
}

// sealState is a key this member seals with: the sealer (which owns the packet
// counters) and the key itself, kept to hand to the other members.
type sealState struct {
	s     *e2e.Sealer
	key   e2e.SenderKey
	epoch uint32
	// info identifies the key for E2EStats. It is made here once, because the
	// secret may be wiped (with no lock a reader could take) at any time later.
	info KeyInfo
	// gen numbers the keys this member made, in the order it made them (room
	// and share keys alike). A device that lost its state must only be given keys
	// with a higher gen than the last one it could have held (renewal.go).
	gen uint64
	// given is the channel over which each device got this key (under member.mu).
	given map[[32]byte]*pairLink
}

// newSealState makes the seal state of k; every packet it seals is signed with
// sign, this device's identity key.
func newSealState(k e2e.SenderKey, sign ed25519.PrivateKey) *sealState {
	return &sealState{s: e2e.NewSealer(k, sign), key: k, epoch: k.Epoch, info: keyInfo(&k)}
}

func (s *sealState) wipe() {
	s.s.Wipe()
	s.key.Wipe()
}

type pendKey struct {
	uid   uint8
	class e2e.Class
}

type pendingKey struct {
	key e2e.SenderKey
	// from is the device key of the channel the key came over. The key is only
	// stored once the member list names that very device under the sender's
	// user ID, and then under its signing key.
	from [32]byte
}

// peer is the channel state towards one other member (or, on the host, one
// joining user).
type peer struct {
	uid uint8
	id  e2e.PublicIdentity // from the member list; zero before the user is in it

	ch   *pairLink // the established channel
	next *pairLink // a responder channel not yet confirmed by a message it opened
	init *pairLink // our handshake in progress
	// restart asks for a new handshake although ch is established (the peer
	// said hello: it lost its state).
	restart bool
	// acked: the host answered over the current channel (it sent a member list
	// that names this device), so it knows this member. A member asks to join until then, also when it
	// believes it is in the list: the host may have restarted.
	acked bool
	// holdList: the host does not send this listed member the list it holds, which
	// is of the epoch the member had before it opened a new channel: it waits for
	// the list that the new channel brings about (renewal.go).
	holdList bool

	hello, join, roster, key, share sched
	helloReq                        sched // a learning member asks the host for its HostHello
	// boot is the host's end of a bootstrap channel (see onHS1Locked): it only
	// answers HelloRequests.
	boot    *pairLink
	hsLimit bucket
	seen    time.Time

	// Relay rooms: what this member knows about the peer without the owner.
	ap awayPeer
}

// watchOut is a share this member watches: it asks the sharer for the key until
// it has it, then keeps asking so the sharer knows it is still there.
type watchOut struct {
	touched time.Time // last SendWatch: a watch nobody refreshes ends
	next    time.Time
	keyed   bool
}

// stopOut is a WatchStop on its way (sent a few times, the datagram can be lost).
type stopOut struct {
	left int
	next time.Time
	end  time.Time
}

// watcherIn is a member who asked this member for its share key.
type watcherIn struct {
	id   e2e.PublicIdentity
	seen time.Time
}

const (
	// watchAsk is how often a watcher repeats its request while it has no key,
	// and watchKeep how often afterwards. watchExpire is how long the sharer
	// keeps a watcher it has not heard from (a lost WatchStop must not keep a
	// former watcher on the key for long). watchLife ends a watch nobody refreshes.
	watchAsk    = 500 * time.Millisecond
	watchKeep   = 2 * time.Second
	watchExpire = 6 * time.Second
	watchLife   = 4 * time.Second
	// rotateGap is the least time between two share key replacements.
	rotateGap = 400 * time.Millisecond
)

// joinEntry is a join request the host holds for a user ID.
type joinEntry struct {
	id   e2e.PublicIdentity
	name string
	at   time.Time
}

func (j *joinEntry) fresh(now time.Time) bool { return now.Sub(j.at) < 45*time.Second }

func newMember(s *Session, x proto.Keypair, sign ed25519.PrivateKey, room e2e.RoomID, host e2e.PublicIdentity, isHost bool) *member {
	m := &member{
		s: s, log: s.log, x: x, sign: sign, room: room, host: host, isHost: isHost, name: s.cfg.Name,
		hostCf: s.cfg.Host,
		self:   e2e.PublicIdentity{X25519: x.Public, Ed25519: bytes.Clone(sign.Public().(ed25519.PublicKey))},
		kr:     e2e.NewKeyring(nil),
		peers:  map[uint8]*peer{}, pend: map[pendKey]pendingKey{}, joins: map[uint8]*joinEntry{},
		watching: map[uint8]*watchOut{}, stops: map[uint8]*stopOut{}, watchers: map[uint8]*watcherIn{},
		kick:  make(chan struct{}, 1),
		bumps: map[[32]byte]*bumpMark{}, floors: map[[32]byte]uint64{}, forced: map[[32]byte]time.Time{},
	}
	m.initRelay(s, isHost)
	if len(host.Ed25519) == 0 {
		m.learn = true // room saved by protocol v1: see learnHostLocked
	} else {
		m.tracker.Store(e2e.NewRosterTracker(room, host))
	}
	if !isHost {
		if jr, err := e2e.NewJoinRequest(sign, x.Public, s.cfg.Name); err == nil {
			m.joinReq, _ = jr.Marshal()
		}
	}
	return m
}

// SafetyCode is the code a member and the host compare by voice.
func (m *member) safetyCode() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return e2e.SafetyCode(m.host, m.self)
}

// hostInfo returns what this member pins about the room authority (after a
// learning member has learned it).
func (m *member) hostInfo() (e2e.PublicIdentity, e2e.RoomID, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.host, m.room, !m.learn
}

func (m *member) wake() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// run is the pump: it repeats whatever is due.
func (m *member) run(done <-chan struct{}) {
	t := time.NewTicker(40 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
		case <-m.kick:
		}
		m.pump(time.Now())
	}
}

// close wipes every key.
func (m *member) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.room_.Swap(nil); s != nil {
		s.wipe()
	}
	if s := m.share_.Swap(nil); s != nil {
		s.wipe()
	}
	m.kr.Wipe()
	m.inRoster.Store(false)
}

// ---- links ------------------------------------------------------------------

// onLinkUp runs when a transport link is established (the first one or a
// reconnect). Pairwise channels are end to end and survive a reconnect, except
// the one to the host: the host may have restarted, so a guest opens it again.
func (m *member) onLinkUp(uid uint8) {
	m.mu.Lock()
	m.link = true
	m.selfUID.Store(int32(uid))
	if !m.isHost {
		if p := m.peers[m.hostUID]; p != nil && m.hostUID != 0 {
			p.restart = true
			p.join.reset()
		}
	}
	if m.awayMember() {
		// A new link is a new user ID space: the forwarder tells us who the owner
		// is again, and until a list of the owner arrives nobody is trusted.
		m.hostUID = 0
		m.rl.admitted = false
		m.rl.mode, m.rl.modeAt = modePending, time.Now()
		m.rl.sendSet, m.rl.rekeyReq, m.rl.offer, m.rl.withheld = nil, false, nil, time.Time{}
		// User IDs belong to a link: after a reconnect (and after a restart of the
		// relay, which hands them out again) the same ID can be another person, so
		// nothing keyed by one survives: channels, keys, the member list.
		clear(m.peers)
		clear(m.pend)
		clear(m.watching)
		clear(m.stops)
		clear(m.watchers)
		m.kr.Wipe()
		m.roster = nil
		if old := m.room_.Swap(nil); old != nil {
			old.wipe()
		}
		if old := m.share_.Swap(nil); old != nil {
			old.wipe()
		}
		if m.rl.next != nil {
			m.rl.next.wipe()
			m.rl.next = nil
		}
	}
	m.updateInRosterLocked()
	for _, p := range m.peers {
		p.key.reset()
		p.roster.reset()
		p.share.reset()
	}
	for _, w := range m.watching {
		w.next = time.Time{}
	}
	m.fwdKnown = false
	m.mu.Unlock()
	m.wake()
}

func (m *member) onLinkDown() {
	m.mu.Lock()
	m.link = false
	m.mu.Unlock()
}

// onStatus records the host's user ID from the forwarder's Status.
func (m *member) onStatus(hostUID uint8) {
	if m.awayMember() {
		m.mu.Lock()
		m.relayStatusLocked(hostUID, time.Now())
		m.mu.Unlock()
		return
	}
	if hostUID == 0 {
		return
	}
	m.mu.Lock()
	changed := m.hostUID != hostUID
	m.hostUID = hostUID
	if !m.isHost && changed {
		m.hostPeerLocked(hostUID)
	}
	m.mu.Unlock()
	if changed {
		m.wake()
	}
}

// hostPeerLocked makes the entry for the user ID the forwarder now calls the
// host. After the host's program restarted the user IDs are handed out again, in
// the order people come back, so this ID may have been another member's. Its
// channel, identity and keys say nothing about the host: kept, they would stand
// in the way of the host's own channel, and this member would wait for a member
// list for ever.
func (m *member) hostPeerLocked(uid uint8) {
	if p := m.peers[uid]; p != nil && !m.ownerChannelLocked(p) {
		dev, known := p.deviceKey()
		if known && dev != m.host.X25519 {
			m.markLostLocked(dev)
			m.forgetPeerKeysLocked(uid)
			delete(m.peers, uid)
		}
	}
	m.peerLocked(uid, true)
}

// peerLocked returns the peer for uid, creating it if create is set. Pre-roster
// peers (users waiting at the host) are bounded.
func (m *member) peerLocked(uid uint8, create bool) *peer {
	p := m.peers[uid]
	if p != nil || !create {
		return p
	}
	if len(m.peers) >= 2*e2e.MaxMembers {
		return nil
	}
	p = &peer{uid: uid}
	m.peers[uid] = p
	return p
}

func (m *member) memberLocked(uid uint8) *e2e.Member {
	if m.roster == nil {
		return nil
	}
	for i := range m.roster.Members {
		if m.roster.Members[i].UserID == uid {
			return &m.roster.Members[i]
		}
	}
	return nil
}

// updateInRosterLocked recomputes whether this device is in the member list
// under the user ID of the current link.
func (m *member) updateInRosterLocked() {
	in := false
	if m.roster != nil {
		uid := uint8(m.selfUID.Load())
		if mb := m.memberLocked(uid); mb != nil && mb.Identity.Equal(m.self) && m.selfUID.Load() > 0 {
			in = true
		}
	}
	if !in && m.awayMember() && m.rl.mode == modeAway && m.rl.admitted && m.selfUID.Load() > 0 {
		in = true // without the owner, the forwarder's admission is what there is to go by
	}
	m.inRoster.Store(in)
}

// ---- roster -----------------------------------------------------------------

// acceptRoster verifies a signed member list and, if it is the newest from the
// pinned host, adopts it.
func (m *member) acceptRoster(signed []byte) bool {
	t := m.tracker.Load()
	if t == nil {
		return false
	}
	r, err := t.Accept(signed)
	if err != nil {
		return false
	}
	m.mu.Lock()
	m.applyRosterLocked(r)
	m.mu.Unlock()
	m.s.e2eChanged()
	return true
}

// applyRosterLocked adopts a verified member list: forgets members who are gone,
// and makes this member's new sender key for the epoch. Everybody does this on
// every epoch, so a member who left (or one who just joined) is never given a
// key that could read what is sent from now on, or before.
func (m *member) applyRosterLocked(r *e2e.Roster) {
	old := m.roster
	now := time.Now()
	prevMode := m.rl.mode
	if m.awayMember() && prevMode != modeHosted {
		// The owner's list takes over only if it names this device.
		if mb := memberByUID(r, uint8(m.selfUID.Load())); mb == nil || !mb.Identity.Equal(m.self) || m.selfUID.Load() <= 0 {
			return
		}
	}
	m.roster = r
	m.rl.withheld = time.Time{} // a newer list of the owner is here: nothing is withheld
	if m.awayMember() && prevMode != modeHosted {
		// Away (or waiting) to hosted. Whoever the owner's list does not hold is
		// not in the room any more: their keys and channels go.
		for uid, p := range m.peers {
			if mb := memberByUID(r, uid); !m.ownerChannelLocked(p) && (mb == nil || !mb.Identity.Equal(p.ap.vid) && p.ap.verified) {
				m.dropAwayPeerLocked(uid, p, now)
			}
		}
		m.setModeLocked(modeHosted, now)
		if r := &m.rl; r.next != nil {
			r.next.wipe()
			r.next = nil
		}
	}
	// Members who left, or whose user ID now belongs to another device.
	if old != nil {
		for _, o := range old.Members {
			n := memberByUID(r, o.UserID)
			if n == nil || !n.Identity.Equal(o.Identity) {
				if p := m.peers[o.UserID]; p != nil && p.ap.pass != nil && n == nil {
					m.rl.gone[p.ap.pass.ID] = now
				}
				m.kr.RemoveSender(o.UserID)
				if n == nil || n.Identity.X25519 != o.Identity.X25519 {
					delete(m.peers, o.UserID) // another device: its channel is of no use
				}
				delete(m.pend, pendKey{o.UserID, e2e.ClassRoom})
				delete(m.pend, pendKey{o.UserID, e2e.ClassShare})
			}
		}
	}
	for k := range m.pend {
		if mb := memberByUID(r, k.uid); mb == nil {
			delete(m.pend, k)
		}
	}
	m.updateInRosterLocked()
	if m.inRoster.Load() {
		// A fresh key for the new epoch. It has never sealed anything, so the
		// sealer's counters are new too. The old one is wiped: nothing is sent
		// with it from now on, and receivers keep its key for a grace period.
		if k, err := e2e.NewSenderKey(e2e.ClassRoom, r.Epoch, 0); err == nil {
			// Coming back from an away room the new key is announced first and
			// seals after the hold, so nobody has a gap (docs/02 2.15.5).
			hold := time.Duration(0)
			if m.awayMember() && prevMode == modeAway {
				hold = m.rl.hold
			}
			m.installRoomLocked(k, hold, now)
		}
	} else {
		if old := m.room_.Swap(nil); old != nil {
			old.wipe()
		}
		if old := m.share_.Swap(nil); old != nil {
			old.wipe()
		}
		clear(m.watchers)
	}
	// A watcher who is no longer in the list loses the share key: a new one
	// goes to those who remain. Members who are added get no share key until
	// they ask for it.
	for uid, w := range m.watchers {
		if mb := memberByUID(r, uid); mb == nil || !mb.Identity.Equal(w.id) {
			delete(m.watchers, uid)
			m.rotateWant = true
		}
	}
	self := uint8(m.selfUID.Load())
	for i := range r.Members {
		mb := &r.Members[i]
		if mb.UserID == self && m.inRoster.Load() {
			continue
		}
		if mb.Identity.Equal(m.self) {
			continue
		}
		p := m.peerLocked(mb.UserID, true)
		if p == nil {
			continue
		}
		if p.id.X25519 != ([32]byte{}) && p.id.X25519 != mb.Identity.X25519 {
			p.ch, p.next, p.init = nil, nil, nil // the user ID belongs to another device now
		}
		if p.ch != nil {
			if rs, ok := p.ch.ch.RemoteStatic(); ok && rs != mb.Identity.X25519 {
				p.ch = nil
			}
		}
		p.id = mb.Identity
		p.key.reset()
		p.share.reset()
		p.roster.reset()
		p.hello.reset()
	}
	// Keys that arrived before this list and now qualify.
	for k, pk := range m.pend {
		mb := memberByUID(r, k.uid)
		if mb == nil {
			continue
		}
		if mb.Identity.X25519 != pk.from {
			delete(m.pend, k) // the user ID is another device now
			continue
		}
		switch {
		case pk.key.Class == e2e.ClassRoom && pk.key.Epoch == r.Epoch:
			if m.krAdd(k.uid, pk.key, mb.Identity.Ed25519) == nil {
				delete(m.pend, k)
			}
		case pk.key.Class == e2e.ClassShare && (pk.key.Epoch <= r.Epoch || e2e.IsAwayEpoch(pk.key.Epoch)):
			if w := m.watching[k.uid]; w != nil && m.krAdd(k.uid, pk.key, mb.Identity.Ed25519) == nil {
				delete(m.pend, k)
				if !w.keyed {
					w.keyed = true
					m.keyedIn = append(m.keyedIn, k.uid)
				}
			}
		}
	}
	m.wake()
}

func memberByUID(r *e2e.Roster, uid uint8) *e2e.Member {
	for i := range r.Members {
		if r.Members[i].UserID == uid {
			return &r.Members[i]
		}
	}
	return nil
}

// rotateShareLocked makes a new share key: the same share with a new key ID.
// The sealer is new, so its counters start again under the new key, and the key
// goes to the current watchers only (their p.share is reset).
func (m *member) rotateShareLocked(epoch uint32, now time.Time) {
	m.shareKID++
	keyID := m.shareKID
	if m.relay {
		// Share keys of a relay room are named from the member's own counter in
		// both modes (docs/02 2.15.5), so one rule orders them.
		epoch, keyID = m.nextAwayEpochLocked(), 0
	}
	k, err := e2e.NewSenderKey(e2e.ClassShare, epoch, keyID)
	if err != nil {
		return
	}
	if old := m.share_.Swap(m.newSealLocked(k)); old != nil {
		old.wipe()
	}
	m.lastRot, m.rotateWant = now, false
	for uid, p := range m.peers {
		if m.watchers[uid] != nil {
			p.share.reset()
		}
	}
}

// startShare makes the share key when a share begins. Nobody has it yet: it
// goes to a member when that member asks.
func (m *member) startShare() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.share_.Load() != nil || !m.inRoster.Load() || (m.roster == nil && !m.awayMember()) {
		return
	}
	m.rotateShareLocked(m.rosterEpochLocked(), time.Now())
	m.wake()
}

// stopShare drops the share key when the share ends.
func (m *member) stopShare() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if old := m.share_.Swap(nil); old != nil {
		old.wipe()
	}
	clear(m.watchers)
	m.rotateWant = false
}

// watch starts, refreshes or ends this member's watching of sharer's share
// (called with every Watch the session sends). Ending it wipes the share key
// held for that sharer at once and tells the sharer, who then replaces the key.
func (m *member) watch(sharer uint8, on bool) {
	now := time.Now()
	m.mu.Lock()
	if on {
		w := m.watching[sharer]
		if w == nil {
			if len(m.watching) >= e2e.MaxMembers {
				m.mu.Unlock()
				return
			}
			w = &watchOut{}
			m.watching[sharer] = w
			delete(m.stops, sharer)
		}
		w.touched = now
	} else if m.watching[sharer] != nil {
		delete(m.watching, sharer)
		m.dropShareLocked(sharer)
		m.stops[sharer] = &stopOut{left: 3, end: now.Add(3 * time.Second)}
	}
	m.mu.Unlock()
	m.wake()
}

// dropShareLocked forgets every share key of sharer.
func (m *member) dropShareLocked(sharer uint8) {
	m.kr.RemoveShare(sharer)
	delete(m.pend, pendKey{sharer, e2e.ClassShare})
}

// pumpWatchLocked sends what is due towards one sharer p (this member watches
// it) or, if p is a watcher of ours, the share key.
func (m *member) pumpWatchLocked(p *peer, now time.Time) {
	if w := m.watching[p.uid]; w != nil {
		if !now.Before(w.next) {
			if m.sendPlainLocked(p, e2e.MarshalWatchRequest(p.uid), now) {
				w.next = now.Add(watchKeep)
				if !w.keyed {
					w.next = now.Add(watchAsk)
				}
			}
		}
	}
	if st := m.stops[p.uid]; st != nil {
		switch {
		case st.left <= 0 || now.After(st.end):
			delete(m.stops, p.uid)
		case !now.Before(st.next):
			if m.sendPlainLocked(p, e2e.MarshalWatchStop(p.uid), now) {
				st.left--
				st.next = now.Add(150 * time.Millisecond)
			}
		}
	}
	if m.watchers[p.uid] != nil {
		if ss := m.share_.Load(); ss != nil && p.share.due(now) {
			if !m.mayGiveLocked(p, ss) {
				// This watcher lost its state since the key was made: it gets a new
				// key, not this one (renewal.go).
				m.rotateWant = true
			} else if msg, err := e2e.MarshalShareKey(uint8(m.selfUID.Load()), ss.key); err == nil && m.sendPlainLocked(p, msg, now) {
				p.share.sent(now)
				ss.gaveLocked(p)
			}
		}
	}
}

// housekeepLocked expires watchers that went quiet and replaces the share key
// when the set of watchers shrank.
func (m *member) housekeepLocked(now time.Time) {
	for uid, w := range m.watchers {
		if now.Sub(w.seen) > watchExpire {
			delete(m.watchers, uid)
			m.rotateWant = true
		}
	}
	for uid, w := range m.watching {
		if now.Sub(w.touched) > watchLife {
			delete(m.watching, uid)
			m.dropShareLocked(uid)
			m.stops[uid] = &stopOut{left: 3, end: now.Add(3 * time.Second)}
		}
	}
	for uid, st := range m.stops {
		if m.peers[uid] == nil || now.After(st.end) {
			delete(m.stops, uid)
		}
	}
	if m.rotateWant && m.share_.Load() != nil && (m.roster != nil || m.awayMember()) && m.inRoster.Load() && now.Sub(m.lastRot) >= rotateGap {
		m.rotateShareLocked(m.rosterEpochLocked(), now)
		m.fireKeyframe = true
	}
}

// flush runs the hooks the last locked step asked for. Call it without m.mu.
func (m *member) flush() {
	m.mu.Lock()
	kf, keyed, rk := m.fireKeyframe, m.keyedIn, m.fireRekey
	m.fireKeyframe, m.keyedIn, m.fireRekey = false, nil, false
	docs, reg, rules, pass, passNew, mv, mvSigned := m.takeRelayEventsLocked()
	ends := m.rl.passEnds
	m.rl.passEnds = nil
	m.mu.Unlock()
	if m.hostCf != nil && m.hostCf.PassEnded != nil {
		for _, e := range ends {
			m.hostCf.PassEnded(e.id, e.device)
		}
	}
	if docs || passNew {
		m.s.saveRelayDocs(reg, rules, pass, docs, passNew)
	}
	if mv != nil {
		m.s.relayMoved(mv, mvSigned)
	}
	if rk {
		if f := m.s.cfg.OnRoomRekey; f != nil {
			f()
		}
	}
	if kf {
		if f := m.s.cfg.OnShareKeyframe; f != nil {
			f()
		}
	}
	if f := m.s.cfg.OnShareKeyIn; f != nil {
		for _, u := range keyed {
			f(u)
		}
	}
}

// names returns the display names of the member list by user ID.
func (m *member) names() map[uint8]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.awayMember() && m.rl.mode != modeHosted {
		if m.rl.mode == modeAway && m.rl.admitted {
			return m.awayNamesLocked()
		}
		return nil // waiting for the owner's list, or not admitted: nobody is shown
	}
	if m.roster == nil {
		return nil
	}
	out := make(map[uint8]string, len(m.roster.Members))
	for _, mb := range m.roster.Members {
		out[mb.UserID] = proto.SanitizeName(mb.Name)
	}
	return out
}

// ownerUIDs returns the user IDs the held member list marks as the owner (the
// host entry, which must carry the pinned owner's identity). Without the owner's
// list (away or waiting) nobody is shown as the owner.
func (m *member) ownerUIDs() map[uint8]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.roster == nil || (m.awayMember() && m.rl.mode != modeHosted) {
		return nil
	}
	out := map[uint8]bool{}
	for _, mb := range m.roster.Members {
		if mb.Flags&1 != 0 && mb.Identity.Equal(m.host) {
			out[mb.UserID] = true
		}
	}
	return out
}

// rosterEpochLocked is the epoch of the held member list (0: none).
func (m *member) rosterEpochLocked() uint32 {
	if m.roster == nil {
		return 0
	}
	return m.roster.Epoch
}

// rosterEpoch is the epoch of the accepted member list (0: none).
func (m *member) rosterEpoch() uint32 {
	if t := m.tracker.Load(); t != nil {
		return t.Epoch()
	}
	return 0
}

// ---- sending ----------------------------------------------------------------

// sendOpaque sends one opaque pairwise message through the current link if the
// rate allows. It reports whether it went out.
func (m *member) sendOpaque(to uint8, op []byte, now time.Time) bool {
	if !m.link || !m.out.take(now, pairOutRate, pairOutBurst) {
		return false
	}
	if h := m.tx; h != nil {
		return h(to, op) // tests only: a stand-in for the forwarder
	}
	l := m.s.link.Load()
	if l == nil {
		return false
	}
	return l.sendPair(to, op) == nil
}

// sendPlainLocked seals plain on p's channel and sends it, in as many datagrams
// as it takes. It reports whether all went out.
func (m *member) sendPlainLocked(p *peer, plain []byte, now time.Time) bool {
	return m.sendOnLocked(p, p.ch, plain, now)
}

// sendOnLocked is sendPlainLocked on a given link of p.
func (m *member) sendOnLocked(p *peer, l *pairLink, plain []byte, now time.Time) bool {
	if l == nil || !l.ch.Done() {
		return false
	}
	frags, err := l.fragments(plain)
	if err != nil {
		return false
	}
	for _, f := range frags {
		if !m.sendOpaque(p.uid, f, now) {
			return false
		}
	}
	return true
}

// pump sends what is due.
func (m *member) pump(now time.Time) {
	m.mu.Lock()
	if m.link && m.selfUID.Load() > 0 {
		m.expireLocked(now)
		m.housekeepLocked(now)
		if m.isHost {
			m.reconcileLocked(now)
		}
		if m.isHost {
			m.pollHostDocsLocked()
		}
		if m.relay {
			m.relayPumpLocked(now)
		}
		for _, p := range m.peers {
			m.pumpPeerLocked(p, now)
		}
	}
	dirty := m.dirty
	m.dirty = false
	m.mu.Unlock()
	if dirty {
		m.s.e2eChanged()
	}
	m.flush()
}

// initiates says whether this device opens the channel to p.
func (m *member) initiatesLocked(p *peer) (kind e2e.PairKind, remote [32]byte, ok bool) {
	if m.isHost {
		return 0, remote, false // the host answers; guests open the channel to it
	}
	if p.uid == m.hostUID && m.hostUID != 0 {
		return e2e.PairIK, m.host.X25519, true
	}
	key := p.id.X25519
	if m.awayMember() {
		if m.rl.mode == modePending {
			return 0, remote, false // only the owner's channel, until its list is here
		}
		if m.rl.mode == modeAway {
			key = p.peerKey()
		}
	}
	if key == ([32]byte{}) {
		return 0, remote, false
	}
	if bytes.Compare(m.self.X25519[:], key[:]) < 0 {
		return e2e.PairKK, key, true
	}
	return 0, remote, false
}

func (m *member) pumpPeerLocked(p *peer, now time.Time) {
	if m.awayMember() && m.rl.mode == modeAway && p.uid != m.hostUID && !p.ap.heard && p.ap.intro.due(now) {
		// Tell the peer which transport key to expect (docs/02 2.15.3).
		op := append([]byte{kindIntro}, m.self.X25519[:]...)
		if m.sendOpaque(p.uid, op, now) {
			p.ap.intro.sent(now)
		}
	}
	kind, remote, init := m.initiatesLocked(p)
	if init && (p.ch == nil || p.restart) {
		if p.init == nil {
			ch, err := e2e.NewPairInitiator(kind, m.room, m.x, remote)
			if err != nil {
				return
			}
			msg, _, err := ch.Handshake(nil)
			if err != nil {
				return
			}
			l := newPairLink(ch, kind, true)
			l.hs1 = framePair(kindHS1, msg)
			p.init = l
		}
		l := p.init
		// Retransmit the first message every 250 ms for a while, then slowly.
		gap := 250 * time.Millisecond
		if l.tries > 40 {
			gap = 2 * time.Second
		}
		if now.Sub(l.at) >= gap && m.sendOpaque(p.uid, l.hs1, now) {
			l.at = now
			l.tries++
		}
	}
	if p.ch == nil || !p.ch.ch.Done() {
		// A responder with nothing to answer asks an initiator that may have
		// a channel from before to start over.
		if !init && !m.isHost && p.peerKey() != ([32]byte{}) && p.hello.due(now) &&
			m.sendOpaque(p.uid, []byte{kindHello}, now) {
			p.hello.sent(now)
		}
		return
	}
	if m.learn {
		// Only the host's device key is pinned: ask it who it is, on this
		// bootstrap channel, and do nothing else until it answered.
		if !m.isHost && p.uid == m.hostUID && m.ownerChannelLocked(p) && p.helloReq.due(now) && m.sendPlainLocked(p, e2e.MarshalHelloRequest(), now) {
			p.helloReq.sent(now)
		}
		return
	}
	// A guest asks to join until the host's list has it.
	if !m.isHost && p.uid == m.hostUID && m.ownerChannelLocked(p) && !p.acked && p.join.due(now) && m.joinReq != nil {
		if m.sendPlainLocked(p, m.joinReq, now) {
			p.join.sent(now)
		}
	}
	if m.awayMember() && m.rl.mode != modeHosted {
		if p.uid == m.hostUID {
			m.pumpDocsLocked(p, false, now)
		} else {
			m.pumpAwayPeerLocked(p, now)
		}
		return
	}
	mb := (*e2e.Member)(nil)
	if m.roster != nil {
		mb = memberByUID(m.roster, p.uid)
	}
	if mb == nil || !mb.Identity.Equal(p.id) {
		if m.isHost {
			m.pumpHostExtrasLocked(p, false, now) // a person allowed once gets its pass before the list holds it
		}
		return
	}
	if m.isHost && m.signed != nil && !p.holdList && p.roster.due(now) {
		if msg, err := e2e.MarshalRosterUpdate(m.signed); err == nil && m.sendPlainLocked(p, msg, now) {
			p.roster.sent(now)
		}
	}
	if rs := m.keyForPeersLocked(); rs != nil && p.key.due(now) {
		if msg, err := e2e.MarshalSenderKey(uint8(m.selfUID.Load()), rs.key); err == nil && m.sendPlainLocked(p, msg, now) {
			p.key.sent(now)
		}
	}
	if m.isHost {
		m.pumpHostExtrasLocked(p, true, now)
	}
	m.pumpDocsLocked(p, true, now)
	m.pumpWatchLocked(p, now)
}

// pumpAwayPeerLocked is pumpPeerLocked for a peer of a room without its owner.
func (m *member) pumpAwayPeerLocked(p *peer, now time.Time) {
	m.pumpDocsLocked(p, p.ap.verified, now)
	if !p.ap.verified {
		return
	}
	if inSendSet(m.rl.sendSet, p.uid) && p.key.due(now) {
		if rs := m.keyForPeersLocked(); rs != nil && m.mayGiveLocked(p, rs) {
			if msg, err := e2e.MarshalSenderKey(uint8(m.selfUID.Load()), rs.key); err == nil && m.sendPlainLocked(p, msg, now) {
				p.key.sent(now)
				rs.gaveLocked(p)
			}
		}
	}
	m.pumpWatchLocked(p, now)
}

// expireLocked forgets users who never made it into the list.
func (m *member) expireLocked(now time.Time) {
	if m.awayMember() && m.rl.mode != modeHosted {
		return // away peers follow the forwarder's roster (awayPumpLocked)
	}
	for uid, p := range m.peers {
		if m.roster != nil && memberByUID(m.roster, uid) != nil {
			continue
		}
		if uid == m.hostUID && !m.isHost {
			continue
		}
		if p.seen.IsZero() {
			p.seen = now
		}
		if now.Sub(p.seen) > time.Minute {
			delete(m.peers, uid)
			delete(m.joins, uid)
		}
	}
}

// ---- receiving --------------------------------------------------------------

// onPair handles one opaque pairwise message from user from.
func (m *member) onPair(from uint8, op []byte) {
	if !checkOpaque(op) {
		return
	}
	now := time.Now()
	m.mu.Lock()
	changed := m.onPairLocked(from, op, now)
	m.mu.Unlock()
	if changed {
		m.s.e2eChanged()
	}
	m.flush()
}

func (m *member) onPairLocked(from uint8, op []byte, now time.Time) (changed bool) {
	if from == uint8(m.selfUID.Load()) {
		return false
	}
	switch op[0] {
	case kindIntro:
		if len(op) == 1+32 {
			m.onIntroLocked(from, [32]byte(op[1:]), now)
		}
		return false
	case kindHS1:
		return m.onHS1Locked(from, op[1:], now)
	case kindHS2:
		p := m.peers[from]
		if p == nil || p.init == nil || !p.init.initiator {
			return false
		}
		_, done, err := p.init.ch.Handshake(op[1:])
		if err != nil || !done {
			p.init = nil // dead: a new attempt makes a new one
			return false
		}
		if kind := p.init.kind; kind == e2e.PairIK {
			if rs, ok := p.init.ch.RemoteStatic(); !ok || rs != m.host.X25519 {
				p.init = nil
				return false
			}
		}
		hadChannel := p.ch != nil
		p.ch, p.init, p.restart, p.acked = p.init, nil, false, false
		p.ap.heard = true // it answered, so it knows our key
		if hadChannel {
			// We opened the channel again because the peer lost its end: no key we
			// made so far goes to it again (renewal.go).
			m.channelReplacedLocked(p)
			if m.awayMember() && m.rl.mode == modeAway && from != m.hostUID {
				// Every key it made went with it (docs/02 2.15.3).
				m.forgetPeerKeysLocked(from)
				p.ap.docHave.reset()
				p.ap.passOut.reset()
			}
		}
		p.seen = now
		p.join.reset()
		p.key.reset()
		p.roster.reset()
		p.share.reset()
		m.wake()
		return false
	case kindHello:
		p := m.peers[from]
		if p == nil {
			return false
		}
		if _, _, ok := m.initiatesLocked(p); ok {
			p.restart = true
			m.wake()
		}
		return false
	case kindData:
		if m.isHost {
			m.askAgainLocked(from, now)
		}
		p := m.peers[from]
		if p == nil {
			return false
		}
		return m.onDataLocked(p, op[1:], now)
	}
	return false
}

// askAgainLocked runs at the host when a message came over a channel. If the host
// has none with that user, the channel is one of the owner's session before this
// one: an owner who is back at once can get the same user ID, and then the user
// cannot see that anything changed. The hello makes it open a new channel.
func (m *member) askAgainLocked(from uint8, now time.Time) {
	p := m.peerLocked(from, true)
	if p == nil || p.ch != nil || p.next != nil || p.boot != nil || !p.hello.due(now) {
		return
	}
	if p.seen.IsZero() {
		p.seen = now
	}
	if m.sendOpaque(from, []byte{kindHello}, now) {
		p.hello.sent(now)
	}
}

// onHS1Locked answers a first handshake message: the join of a guest at the host
// (Noise IK), or the opening of a channel by a member with a lower key (KK).
func (m *member) onHS1Locked(from uint8, msg []byte, now time.Time) bool {
	var kind e2e.PairKind
	var remote *[32]byte
	switch {
	case m.isHost:
		kind = e2e.PairIK // the joining device's key is learned from the handshake
	default:
		if from == m.hostUID {
			return false // the host never initiates
		}
		if m.awayMember() && m.rl.mode != modeHosted {
			// Without the owner's list the peer's key is what it announced (an
			// Intro): a hint, proven by the handshake or the handshake fails.
			if m.rl.mode != modeAway {
				return false
			}
			ap := m.peerLocked(from, true)
			if ap == nil {
				return false
			}
			k := ap.peerKey()
			if k == ([32]byte{}) || bytes.Compare(k[:], m.self.X25519[:]) >= 0 {
				return false
			}
			kind, remote = e2e.PairKK, &k
			break
		}
		var mb *e2e.Member
		if m.roster != nil {
			mb = memberByUID(m.roster, from)
		}
		if mb == nil || bytes.Compare(mb.Identity.X25519[:], m.self.X25519[:]) >= 0 {
			return false // not a member we know, or it should not be the initiator
		}
		kind, remote = e2e.PairKK, &mb.Identity.X25519
	}
	p := m.peerLocked(from, true)
	if p == nil {
		return false
	}
	// A retransmitted first message: repeat the answer, no new work.
	for _, l := range []*pairLink{p.next, p.ch, p.boot} {
		if l != nil && !l.initiator && bytes.Equal(l.hs1, msg) && l.hs2 != nil {
			m.sendOpaque(from, l.hs2, now)
			return false
		}
	}
	if !p.hsLimit.take(now, hsRate, hsBurst) {
		return false
	}
	want := 48
	if kind == e2e.PairIK {
		want = 96
	}
	if len(msg) != want {
		return false
	}
	ch, err := e2e.NewPairResponder(kind, m.room, m.x, remote)
	if err != nil {
		return false
	}
	reply, done, err := ch.Handshake(msg)
	boot := false
	if err != nil || !done {
		// A member that knows only the host's device key (a room saved by
		// protocol v1) does not know the room ID: it opens a bootstrap channel
		// with an empty one, good for nothing but asking the host's HostHello.
		if !m.isHost || kind != e2e.PairIK {
			return false
		}
		if ch, err = e2e.NewPairResponder(kind, e2e.RoomID{}, m.x, remote); err != nil {
			return false
		}
		if reply, done, err = ch.Handshake(msg); err != nil || !done {
			return false
		}
		boot = true
	}
	rs, ok := ch.RemoteStatic()
	if !ok {
		return false
	}
	if boot {
		l := newPairLink(ch, kind, false)
		l.hs1 = append([]byte(nil), msg...)
		l.hs2 = framePair(kindHS2, reply)
		l.boot = true
		p.boot = l
		p.seen = now
		m.sendOpaque(from, l.hs2, now)
		return false
	}
	if mb := memberByUID(m.rosterOrEmpty(), from); mb != nil && mb.Identity.X25519 != rs && !(m.awayMember() && m.rl.mode != modeHosted) {
		return false // this user ID is another device in the list
	}
	l := newPairLink(ch, kind, false)
	l.hs1 = append([]byte(nil), msg...)
	l.hs2 = framePair(kindHS2, reply)
	if p.ch == nil {
		p.ch = l                      // nothing to protect: use it at once
		m.hostNewChannelLocked(p, rs) // a listed member with no channel: see renewal.go
	} else {
		p.next = l // used once a message opens on it
	}
	p.ap.heard = true
	p.seen = now
	m.sendOpaque(from, l.hs2, now)
	return false
}

func (m *member) rosterOrEmpty() *e2e.Roster {
	if m.roster == nil {
		return &e2e.Roster{}
	}
	return m.roster
}

// onDataLocked opens a sealed pairwise message and handles what is inside.
func (m *member) onDataLocked(p *peer, b []byte, now time.Time) bool {
	var plain []byte
	var via *pairLink
	for _, l := range []*pairLink{p.ch, p.next, p.boot} {
		if l == nil {
			continue
		}
		ct, ok := l.feed(b, now)
		if !ok {
			// Fragments of one message go to one link; try the other for the
			// same fragment only if this one did not take it.
			continue
		}
		pt, err := l.ch.Open(ct)
		if err != nil {
			continue
		}
		plain, via = pt, l
		break
	}
	if via == nil {
		return false
	}
	if via == p.boot {
		return m.onBootLocked(p, plain, now)
	}
	p.ap.heard = true
	if via == p.next {
		// The message opened on the new channel: the peer completed it.
		p.ch, p.next = via, nil
		// Another handshake over a live channel: the peer lost its state. No key we
		// made so far goes to it again (renewal.go).
		m.channelReplacedLocked(p)
		if m.awayMember() && m.rl.mode == modeAway && p.uid != m.hostUID {
			// Every key it made went with it (docs/02 2.15.3).
			m.forgetPeerKeysLocked(p.uid)
			p.ap.docHave.reset()
			p.ap.passOut.reset()
		}
		if dev, ok := p.channelKey(); ok {
			m.hostNewChannelLocked(p, dev)
		}
		p.join.reset()
		p.key.reset()
		p.roster.reset()
		p.share.reset()
		m.wake()
	}
	p.seen = now
	return m.onPlainLocked(p, plain, now)
}

func (m *member) onPlainLocked(p *peer, pt []byte, now time.Time) bool {
	typ, ok := e2e.PairMessageType(pt)
	if !ok {
		return false
	}
	switch typ {
	case e2e.MsgJoinRequest:
		if !m.isHost {
			return false
		}
		jr, err := e2e.DecodeJoinRequest(pt)
		if err != nil {
			return false
		}
		rs, ok := p.ch.ch.RemoteStatic()
		if !ok || rs != jr.Identity.X25519 {
			return false
		}
		p.id = jr.Identity
		m.joins[p.uid] = &joinEntry{id: jr.Identity, name: proto.SanitizeName(jr.Name), at: now}
		m.dirty = true
		m.wake()
	case e2e.MsgRosterUpdate:
		// The owner's authority comes from the channel: a list counts only when it
		// arrived on a channel that proved the pinned owner's device key. The
		// forwarder's Status (which user ID is the owner) is a routing hint it can
		// lie about, and a list stays validly signed for ever, so any member could
		// otherwise hand over an old one on its own channel.
		if m.isHost || !m.ownerChannelLocked(p) {
			return false
		}
		signed, err := e2e.DecodeRosterUpdate(pt)
		t := m.tracker.Load()
		if err != nil || t == nil {
			return false
		}
		r, err := t.Accept(signed)
		if err != nil {
			// Most often the list this member holds, sent again.
			p.acked = p.acked || m.inRoster.Load()
			return false
		}
		// Only a list that names this device answers its request. One made from
		// what an earlier session under this user ID asked for does not.
		mb := memberByUID(r, uint8(m.selfUID.Load()))
		p.acked = mb != nil && mb.Identity.Equal(m.self)
		m.offerRosterLocked(r, now)
		return true
	case e2e.MsgDocHave, e2e.MsgDocRegistry, e2e.MsgDocRules, e2e.MsgGuestPass, e2e.MsgPassEnd,
		e2e.MsgDocName, e2e.MsgNameHave:
		return m.onDocLocked(p, typ, pt, now)
	case e2e.MsgRelayMove:
		return m.onMoveLocked(p, pt)
	case e2e.MsgHostHello:
		if m.isHost || !m.learn || p.uid != m.hostUID || p.ch == nil {
			return false
		}
		if rs, ok := p.ch.ch.RemoteStatic(); !ok || rs != m.host.X25519 {
			return false
		}
		id, room, err := e2e.DecodeHostHello(pt, m.host.X25519)
		if err != nil {
			return false
		}
		m.learnHostLocked(p, id, room)
		return true
	case e2e.MsgSenderKey:
		k, err := e2e.DecodeSenderKey(pt, p.uid)
		if err != nil {
			return false
		}
		return m.acceptKeyLocked(p, k)
	case e2e.MsgShareKey:
		_, k, err := e2e.DecodeShareKey(pt, p.uid)
		if err != nil {
			return false
		}
		return m.acceptKeyLocked(p, k)
	case e2e.MsgWatchRequest:
		sharer, err := e2e.DecodeWatchRequest(pt)
		if err != nil || sharer != uint8(m.selfUID.Load()) || !m.peerIsMemberLocked(p) {
			return false
		}
		if m.share_.Load() == nil {
			return false // not sharing: the watcher asks again until we are
		}
		if w := m.watchers[p.uid]; w != nil {
			w.seen = now
			return false
		}
		if len(m.watchers) >= e2e.MaxMembers {
			return false
		}
		m.watchers[p.uid] = &watcherIn{id: p.id, seen: now}
		p.share.reset()
		m.fireKeyframe = true
		m.wake()
	case e2e.MsgWatchStop:
		sharer, err := e2e.DecodeWatchStop(pt)
		if err != nil || sharer != uint8(m.selfUID.Load()) || !m.peerIsMemberLocked(p) {
			return false
		}
		if m.watchers[p.uid] != nil {
			delete(m.watchers, p.uid)
			m.rotateWant = true
			m.wake()
		}
	}
	return false
}

// peerIsMemberLocked reports whether p's established channel is the one of the
// device the member list holds under p's user ID.
func (m *member) peerIsMemberLocked(p *peer) bool {
	if m.awayMember() && m.rl.mode != modeHosted {
		return m.rl.mode == modeAway && p.ap.verified && p.ch != nil
	}
	if m.roster == nil || p.ch == nil {
		return false
	}
	mb := memberByUID(m.roster, p.uid)
	rs, ok := p.ch.ch.RemoteStatic()
	if mb == nil || !ok || mb.Identity.X25519 != rs {
		return false
	}
	p.id = mb.Identity
	return true
}

// onBootLocked handles a message on a bootstrap channel: the host answers a
// HelloRequest with its HostHello, nothing else is taken.
func (m *member) onBootLocked(p *peer, pt []byte, now time.Time) bool {
	if !m.isHost || e2e.DecodeHelloRequest(pt) != nil {
		return false
	}
	hello, err := e2e.NewHostHello(m.sign, m.self.X25519, m.room)
	if err != nil {
		return false
	}
	m.sendOnLocked(p, p.boot, hello, now)
	return false
}

// learnHostLocked completes a member's pins: the host's signing key and the room
// ID, from the host's HostHello on the channel of the pinned device key. The
// bootstrap channel is dropped; the member opens the real one at once.
func (m *member) learnHostLocked(p *peer, id e2e.PublicIdentity, room e2e.RoomID) {
	m.host, m.room, m.learn = id, room, false
	m.tracker.Store(e2e.NewRosterTracker(room, id))
	p.ch, p.next, p.init, p.acked = nil, nil, nil, false
	p.join.reset()
	m.wake()
}

// acceptKeyLocked stores a key a member sent over its channel. The sender must
// be in the member list and the channel must be the one of that member's
// device. A key for an epoch whose list has not arrived yet waits for it.
func (m *member) acceptKeyLocked(p *peer, k e2e.SenderKey) bool {
	if m.awayMember() && m.rl.mode != modeHosted {
		return m.acceptAwayKeyLocked(p, k)
	}
	if m.roster == nil {
		return false
	}
	mb := memberByUID(m.roster, p.uid)
	rs, ok := p.ch.ch.RemoteStatic()
	if mb == nil || !ok || mb.Identity.X25519 != rs {
		return false
	}
	if k.Class == e2e.ClassRoom && e2e.IsAwayEpoch(k.Epoch) {
		return false // an away key means nothing while the owner's list is in force
	}
	// The key is verified with the signing key the member list holds for this
	// user ID. The channel proved the X25519 key of that same list entry, and the
	// entry (signed by the host, who checked the identity binding when the member
	// joined) ties the two keys together, so a key is never tied to a signing key
	// that came from the packets themselves.
	pub := mb.Identity.Ed25519
	switch {
	case k.Class == e2e.ClassRoom && k.Epoch > m.roster.Epoch:
		m.pend[pendKey{p.uid, k.Class}] = pendingKey{k, rs}
		return false
	case k.Class == e2e.ClassRoom && k.Epoch < m.roster.Epoch:
		return false
	case k.Class == e2e.ClassShare:
		// A share key is only taken from a sharer this member asked.
		w := m.watching[p.uid]
		if w == nil {
			return false
		}
		if k.Epoch > m.roster.Epoch && !e2e.IsAwayEpoch(k.Epoch) {
			m.pend[pendKey{p.uid, k.Class}] = pendingKey{k, rs}
			return false
		}
		if m.krAdd(p.uid, k, pub) != nil {
			return false
		}
		if !w.keyed {
			w.keyed = true
			m.keyedIn = append(m.keyedIn, p.uid)
		}
		return false
	}
	return m.krAdd(p.uid, k, pub) == nil
}

// acceptAwayKeyLocked takes a key in a room without its owner: only from a
// verified peer, on its own channel, and only a key named in the away space.
func (m *member) acceptAwayKeyLocked(p *peer, k e2e.SenderKey) bool {
	if m.rl.mode != modeAway || !p.ap.verified || p.ch == nil || !e2e.IsAwayEpoch(k.Epoch) || k.KeyID != 0 {
		return false
	}
	// The signing key is the one of the identity the owner's registry or guest
	// pass verified for this channel (verifyLocked), not one the peer announces.
	pub := p.ap.vid.Ed25519
	switch k.Class {
	case e2e.ClassRoom:
		return m.krAdd(p.uid, k, pub) == nil
	case e2e.ClassShare:
		w := m.watching[p.uid]
		if w == nil || m.krAdd(p.uid, k, pub) != nil {
			return false
		}
		if !w.keyed {
			w.keyed = true
			m.keyedIn = append(m.keyedIn, p.uid)
		}
	}
	return false
}

// ---- host authority ---------------------------------------------------------

// onForwarderRoster tells the host's authority which users the forwarder
// admitted.
func (m *member) onForwarderRoster(uids []uint8) {
	if !m.isHost && !m.awayMember() {
		return
	}
	m.mu.Lock()
	// The join request of a user who left goes with the session it was sent in.
	// The user ID is soon given to the next one, and a member who comes back must
	// be listed by the request of its new session: it takes the first list as the
	// answer to that and does not ask again.
	for _, uid := range m.fwd {
		if !slices.Contains(uids, uid) {
			delete(m.joins, uid)
		}
	}
	m.fwd = append(m.fwd[:0], uids...)
	m.fwdKnown = true
	m.mu.Unlock()
	m.wake()
}

// reconcileLocked signs a new member list when the set of members, or a name,
// changed: the host itself and every user the forwarder admitted whose join
// request is held and checks out.
func (m *member) reconcileLocked(now time.Time) {
	if !m.fwdKnown || m.hostCf == nil {
		return
	}
	hostUID := uint8(m.selfUID.Load())
	taken := map[string]bool{}
	var cur []e2e.Member
	if m.roster != nil {
		cur = m.roster.Members
	}
	nameOf := func(id e2e.PublicIdentity) (string, bool) {
		for _, c := range cur {
			if c.Identity.Equal(id) {
				return c.Name, true
			}
		}
		return "", false
	}
	var want []e2e.Member
	add := func(uid uint8, id e2e.PublicIdentity, asked string, flags uint16) {
		name, kept := nameOf(id)
		if !kept {
			name = uniqueName(asked, taken)
		}
		taken[nameKey(name)] = true
		want = append(want, e2e.Member{UserID: uid, Identity: id, Name: name, Flags: flags})
	}
	// Kept members first, so a newcomer cannot take a name from them.
	type cand struct {
		uid  uint8
		id   e2e.PublicIdentity
		name string
	}
	var cands []cand
	for _, uid := range m.fwd {
		if uid == hostUID {
			continue
		}
		j := m.joins[uid]
		if j == nil || !j.fresh(now) && !m.inListLocked(uid, j.id) {
			continue
		}
		key, ok := m.hostCf.KeyOf(uid)
		if !ok || key != j.id.X25519 {
			continue
		}
		name := j.name
		if gn := m.hostCf.GuestName; gn != nil {
			if n, ok := gn(j.id); ok {
				name = n // the name the owner approved is the name it signed into the pass
			}
		}
		if m.hostCf.Vet != nil && !m.hostCf.Vet(j.id, j.name) {
			// A person allowed once, back after the owner's app restarted: the pass
			// the owner signed for them, shown on their channel, is the proof.
			gp := m.rl.guestPass[uid]
			if gp == nil || !gp.Guest.Equal(j.id) || m.rl.passes.Dead(gp) {
				continue
			}
			name = gp.Name
		}
		cands = append(cands, cand{uid, j.id, name})
	}
	sort.Slice(cands, func(a, b int) bool { return cands[a].uid < cands[b].uid })
	hostEntry := func() {
		add(hostUID, m.self, m.name, 1)
	}
	hostDone := false
	for _, c := range cands {
		if !hostDone && c.uid > hostUID {
			hostEntry()
			hostDone = true
		}
		add(c.uid, c.id, c.name, 0)
	}
	if !hostDone {
		hostEntry()
	}
	if m.roster != nil && sameMembers(want, m.roster.Members) && !m.bumpDueLocked(now) {
		return
	}
	epoch, err := m.hostCf.Epochs.Next()
	if err != nil {
		m.log.Warn("room epoch counter failed", "err", err)
		return
	}
	r := &e2e.Roster{Room: m.room, Epoch: epoch, Host: m.self, Members: want}
	signed, err := r.Sign(m.sign)
	if err != nil {
		m.log.Warn("signing the member list failed", "err", err)
		return
	}
	acc, err := m.tracker.Load().Accept(signed)
	if err != nil {
		m.log.Warn("own member list not accepted", "err", err)
		return
	}
	m.signed = signed
	m.listSignedLocked(now, want)
	m.applyRosterLocked(acc)
	m.dirty = true
}

// inListLocked reports whether uid with identity id is in the current list.
func (m *member) inListLocked(uid uint8, id e2e.PublicIdentity) bool {
	if m.roster == nil {
		return false
	}
	mb := memberByUID(m.roster, uid)
	return mb != nil && mb.Identity.Equal(id)
}

func sameMembers(a, b []e2e.Member) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].UserID != b[i].UserID || a[i].Name != b[i].Name || a[i].Flags != b[i].Flags || !a[i].Identity.Equal(b[i].Identity) {
			return false
		}
	}
	return true
}

// nameKey is the key under which names are compared for uniqueness: names that
// look the same (case, Persian and Arabic letter variants, digits, look-alike
// letters, invisible characters) are the same name.
func nameKey(s string) string { return proto.NameKey(s) }

// uniqueName returns base, or base with " (2)", " (3)"... if the name is taken
// (compared case-insensitively), like the rule that has always applied.
func uniqueName(base string, taken map[string]bool) string {
	base = proto.SanitizeName(base) // a name signed by an older version may be laxer than ours
	if !taken[nameKey(base)] {
		return base
	}
	for n := 2; ; n++ {
		suffix := " (" + strconv.Itoa(n) + ")"
		cand := proto.TruncateName(base, proto.MaxNameBytes-len(suffix)) + suffix
		if !taken[nameKey(cand)] {
			return cand
		}
	}
}

// joinInfos lists the join requests held for users who are not yet in the list.
func (m *member) joinInfos(now time.Time) []JoinInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []JoinInfo
	for uid, j := range m.joins {
		if !j.fresh(now) {
			continue
		}
		out = append(out, JoinInfo{
			UID: uid, Identity: j.id, Name: j.name, SafetyCode: e2e.SafetyCode(m.self, j.id), Since: j.at,
		})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].UID < out[b].UID })
	return out
}

func (m *member) inList(uid uint8, id e2e.PublicIdentity) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inListLocked(uid, id)
}
