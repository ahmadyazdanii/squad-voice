package client

import (
	"bytes"
	"crypto/ed25519"
	"sort"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/proto"
)

// The room without its owner (docs/02, section 2.15).
//
// A member of a room on a private relay runs in one of three modes:
//
//	hosted   the owner is here and signs the member list; everything in e2e.go
//	         works as in a local room
//	pending  a link just came up and the owner (if any) has not sent its list yet
//	away     there is no owner: members decide who is who from the documents the
//	         owner signed (registry, guest passes), and make their own keys
//
// Nothing in this file takes a key, a name or a membership from the forwarder.
// A user ID is only a routing handle; a person is the static key a Noise
// handshake proved, looked up in an owner-signed document.

type relayMode uint8

const (
	modeHosted  relayMode = iota // also the mode of every local room and of the host
	modePending                  // relay member: waiting for the owner's list
	modeAway                     // relay member: the owner is away
)

const (
	// pendingMax is how long a member waits for the owner's list after the
	// forwarder named an owner, before it works as if the owner were away.
	pendingMax = 3 * time.Second
	// awayHold is the time a new room key is announced before it seals (see 2.15.5).
	awayHold = 250 * time.Millisecond
	// rosterWait is how long a member that runs the room itself waits, after the
	// owner's list arrived, for the list to name everybody it knows to be here.
	rosterWait = 2 * time.Second
	// withheldWait is how long a hosted member waits for the owner's list after it
	// learned from a newer registry that somebody in its list was removed or lost
	// its pass (see noteWithheldLocked).
	withheldWait = 2 * time.Second
	// maxHold bounds the time the old key keeps sealing while new keys wait.
	maxHold = time.Second
	// awayDebounce merges changes of the send set that are close together.
	awayDebounce = 100 * time.Millisecond
	// nameAckGap is the least time between two answers to a room name on one
	// channel.
	nameAckGap = 200 * time.Millisecond
	// guestWindow is how long a guest may be gone from the forwarder's roster
	// before members end its pass (the relay's reconnect window).
	guestWindow = 2 * time.Minute
	// kindIntro is the opaque pairwise kind of an Intro: "my transport key is
	// ...", a hint for the Noise handshake (2.15.3).
	kindIntro byte = 5
)

// sendEnt is one peer of the send set.
type sendEnt struct {
	uid uint8
	x   [32]byte
}

// relayState is the part of a member that exists for rooms on a relay.
type relayState struct {
	hold, window time.Duration

	mode     relayMode
	modeAt   time.Time
	admitted bool // the forwarder admitted this link

	// The owner's documents this member holds (the newest, never going back).
	regTr                  *e2e.RegistryTracker
	rulesTr                *e2e.RulesTracker
	regSigned, rulesSigned []byte
	docsChanged            bool // the held documents changed: tell the session (fired by flush)
	passes                 *e2e.PassSet
	gone                   map[e2e.PassID]time.Time // guests that left the forwarder's roster
	myPass                 []byte                   // the guest's own signed pass
	myPassInfo             *e2e.GuestPass
	passChanged            bool

	// The signed room name (docs/14, 14.14): a member's newest, or the one the
	// owner's app signed.
	nameTr     *e2e.RoomNameTracker
	nameSigned []byte
	name       string
	nameVer    uint32

	// offer is the newest list of the owner that names this device and waits to
	// take over (see offerRosterLocked).
	offer   *e2e.Roster
	offerAt time.Time

	// withheld, if set, is when a hosted member gives up waiting for the owner's
	// list that the newest registry makes necessary.
	withheld time.Time

	// Own keys in away mode.
	counter   uint32
	next      *sealState // announced, not sealing yet
	nextFirst time.Time  // when the first waiting key was announced
	switchAt  time.Time
	sendSet   []sendEnt
	rekeyAt   time.Time
	rekeyReq  bool
	rekeyNow  bool

	// Host side.
	grants    map[[32]byte][]byte      // signed passes to hand to the people allowed once
	guestPass map[uint8]*e2e.GuestPass // passes guests showed the host
	move      []byte                   // the signed RelayMove to hand to members
	passEnds  []passEnd                // PassEnd messages to hand to the app

	// Member side.
	moveTr   *e2e.RelayMoveTracker
	moveEv   *e2e.RelayMove
	moveSign []byte
}

// passEnd is a guest's "my pass ends" as the owner's session got it: the pass ID
// and the device key of the channel it came on.
type passEnd struct {
	id     e2e.PassID
	device [32]byte
}

// awayPeer is what this member knows about one other user without the owner.
type awayPeer struct {
	hint   [32]byte // the transport key the peer announced (an Intro), or zero
	hinted bool
	intro  sched
	heard  bool // a message opened on the current channel since this link came up

	verified bool
	vid      e2e.PublicIdentity
	vname    string
	pass     *e2e.GuestPass
	viaPass  bool

	restartedAt time.Time // when an Intro made us open the channel again

	docHave, docReg, docRules, passOut, move, grant sched
	theirReg, theirRules                            uint32
}

// key is the transport key to open a channel to: what the peer announced, else
// what the owner's last list said.
func (p *peer) peerKey() [32]byte {
	if p.ap.hinted {
		return p.ap.hint
	}
	return p.id.X25519
}

func (m *member) initRelay(s *Session, isHost bool) {
	m.relay = s.tgt.relay
	r := &m.rl
	r.hold, r.window = awayHold, guestWindow
	if s.cfg.AwayHold > 0 {
		r.hold = s.cfg.AwayHold
	}
	if s.cfg.GuestWindow > 0 {
		r.window = s.cfg.GuestWindow
	}
	r.gone = map[e2e.PassID]time.Time{}
	r.grants = map[[32]byte][]byte{}
	r.guestPass = map[uint8]*e2e.GuestPass{}
	r.passes = e2e.NewPassSet()
	if !m.relay {
		return
	}
	if !isHost {
		r.mode = modePending
	}
	if len(m.host.Ed25519) == 0 {
		return
	}
	r.regTr = e2e.NewRegistryTracker(m.room, m.host)
	r.rulesTr = e2e.NewRulesTracker(m.room, m.host)
	r.nameTr = e2e.NewRoomNameTracker(m.room, m.host)
	if b := s.cfg.RoomName; len(b) > 0 && !isHost {
		if n, err := r.nameTr.Accept(b); err == nil {
			m.holdNameLocked(b, n)
		}
	}
	if b := s.cfg.Registry; len(b) > 0 {
		if reg, err := r.regTr.Accept(b); err == nil {
			r.regSigned = bytes.Clone(b)
			m.endPassesLocked(reg)
		}
	}
	if b := s.cfg.Rules; len(b) > 0 {
		if _, err := r.rulesTr.Accept(b); err == nil {
			r.rulesSigned = bytes.Clone(b)
		}
	}
	if b := s.cfg.GuestPass; len(b) > 0 {
		m.takeMyPassLocked(b)
	}
}

// moveTracker returns the tracker of RelayMove documents (made on first use,
// from what the session pins and remembers).
func (m *member) moveTrackerLocked() *e2e.RelayMoveTracker {
	if m.isHost || m.learn || len(m.host.Ed25519) == 0 {
		return nil
	}
	if m.rl.moveTr == nil {
		m.rl.moveTr = e2e.NewRelayMoveTrackerAt(m.room, m.host.Ed25519, m.s.cfg.MoveVersion)
	}
	return m.rl.moveTr
}

// ---- modes ------------------------------------------------------------------

func (m *member) awayMember() bool { return m.relay && !m.isHost }

// setModeLocked changes the mode of a relay member.
func (m *member) setModeLocked(to relayMode, now time.Time) {
	r := &m.rl
	if r.mode == to {
		return
	}
	from := r.mode
	r.mode, r.modeAt, r.withheld = to, now, time.Time{}
	switch to {
	case modeAway:
		// A new key for the people who are here now (2.15.5). The key held
		// from the owner's list keeps sealing for the hold, so nothing stops.
		r.sendSet, r.rekeyReq, r.rekeyNow, r.rekeyAt = nil, true, false, now
		for _, p := range m.peers {
			p.ap.intro.reset()
			p.key.reset()
			p.ap.docHave.reset()
			if p.ch != nil {
				p.ap.heard, p.ap.restartedAt = true, now // they know us already: no new channels for their intros
			}
		}
		// The people the owner's list held are known by their channels: work out
		// who they are from the documents now, so that the room shown does not
		// lose anybody in between (a viewer of a share would close).
		m.reverifyLocked(now)
		// Whoever is not verified after that loses its keys and its place as a
		// watcher at once: what it was given in the owner's room does not carry
		// over (2.15.5). The owner's own channel is no peer of the away room, and
		// somebody whose channel is still being set up and whom the registry will
		// verify keeps what it has, so that it costs no gap.
		for uid, p := range m.peers {
			if p.ap.verified || m.ownerChannelLocked(p) {
				continue
			}
			if _, have := p.channelKey(); !have && m.registryAllowsLocked(p.peerKey()) {
				continue
			}
			m.forgetPeerKeysLocked(uid)
		}
		// Somebody the owner's last list held who is not verified now (its switch
		// is off, no pass of it is here) may read only until this moment: the new
		// key seals at once. A person who is verified, or a guest whose pass is
		// here, costs no gap.
		if m.roster != nil {
			for _, mb := range m.roster.Members {
				if mb.Identity.Equal(m.self) || mb.Identity.Equal(m.host) {
					continue
				}
				p := m.peers[mb.UserID]
				if p != nil && p.ap.verified && p.ap.vid.Equal(mb.Identity) {
					continue
				}
				if _, have := p.channelKeyOrZero(); !have && m.registryAllowsLocked(mb.Identity.X25519) {
					continue // its channel is still being set up and the registry will verify it
				}
				r.rekeyNow = true
			}
		}
	case modeHosted:
		_ = from
		r.sendSet, r.rekeyReq = nil, false
		for _, p := range m.peers {
			p.ap.verified = false
			p.ap.docHave.reset()
		}
	}
	m.updateInRosterLocked()
	m.dirty = true
	m.wake()
}

// offerRosterLocked handles a verified member list of the owner. In the usual
// case it takes over at once. A member that has been running the room itself
// waits (two seconds at most) until the list names every person it verified and
// sees in the room: the owner signs a list as the join requests reach it, so its
// first list after it returned can lack people that are here, and showing the
// room without them would close what is open to them (a screen share they
// watch).
func (m *member) offerRosterLocked(r *e2e.Roster, now time.Time) {
	if !m.awayMember() || m.rl.mode == modeHosted {
		m.applyRosterLocked(r)
		return
	}
	self := uint8(m.selfUID.Load())
	if mb := memberByUID(r, self); mb == nil || !mb.Identity.Equal(m.self) || self == 0 {
		return // not a list this device is in
	}
	if m.rl.offer == nil {
		m.rl.offerAt = now
	}
	m.rl.offer = r
	m.takeOfferLocked(now)
}

// takeOfferLocked lets a waiting list take over when it is time.
func (m *member) takeOfferLocked(now time.Time) {
	r := m.rl.offer
	if r == nil {
		return
	}
	if m.rl.mode == modeAway && now.Sub(m.rl.offerAt) < rosterWait && m.rosterMissesPeersLocked(r) {
		return
	}
	m.rl.offer = nil
	m.applyRosterLocked(r)
	m.dirty = true
}

// rosterMissesPeersLocked reports whether a verified person in the forwarder's
// roster is not in the list.
func (m *member) rosterMissesPeersLocked(r *e2e.Roster) bool {
	in := map[uint8]bool{}
	for _, u := range m.fwd {
		in[u] = true
	}
	for uid, p := range m.peers {
		if !in[uid] || uid == m.hostUID || !p.ap.verified {
			continue
		}
		if mb := memberByUID(r, uid); mb == nil || !mb.Identity.Equal(p.ap.vid) {
			return true
		}
	}
	return false
}

// onAdmitted records that the forwarder admitted the link.
func (m *member) onAdmitted() {
	m.mu.Lock()
	m.rl.admitted = true
	m.updateInRosterLocked()
	m.mu.Unlock()
	m.wake()
	m.s.e2eChanged()
}

// relayStatusLocked handles the forwarder's Status for a relay member.
func (m *member) relayStatusLocked(hostUID uint8, now time.Time) {
	changed := m.hostUID != hostUID
	m.hostUID = hostUID
	if hostUID != 0 {
		if !m.isHost && changed {
			m.hostPeerLocked(hostUID)
			// Still waiting to be let in, and the owner's session is another one
			// than before (entering the room, or watching it from outside, under an
			// ID that may have been used already): a channel from then is one it
			// does not hold, and the join request sent over it reaches nobody.
			if p := m.peers[hostUID]; p != nil && p.ch != nil && !p.acked && !m.rl.admitted {
				p.restart = true
				p.join.reset()
			}
		}
	} else if !m.isHost {
		m.rl.offer = nil // no owner: a list that waited for it is of no use
		if m.rl.mode != modeAway {
			m.setModeLocked(modeAway, now)
		}
	}
	if changed {
		m.dirty = true
		m.wake()
	}
}

// Away reports whether this session runs without an owner (the forwarder said
// there is none, or none sent its list in time).
func (s *Session) Away() bool {
	m := s.mp.Load()
	if m == nil || !m.awayMember() {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rl.mode == modeAway
}

// ---- own keys ---------------------------------------------------------------

// nextAwayEpochLocked returns a fresh away epoch.
func (m *member) nextAwayEpochLocked() uint32 {
	m.rl.counter++
	if m.rl.counter > e2e.MaxAwayCounter {
		m.rl.counter = e2e.MaxAwayCounter // never reached; the sealer would refuse anyway
	}
	return e2e.AwayEpoch(m.rl.counter)
}

// krAdd stores a key in the keyring; in a relay room it may cross the two epoch
// spaces.
// pub is the device signing key of the member that made the key, taken from the
// member list, the registry or a guest pass, never from a packet.
func (m *member) krAdd(sender uint8, k e2e.SenderKey, pub ed25519.PublicKey) error {
	if m.relay {
		return m.kr.AddSwitch(sender, k, pub)
	}
	return m.kr.Add(sender, k, pub)
}

// installRoomLocked makes k the room key: it seals at once, or (hold > 0 and a
// key is sealing) after the hold, announced to the peers in the meantime.
func (m *member) installRoomLocked(k e2e.SenderKey, hold time.Duration, now time.Time) {
	ns := m.newSealLocked(k)
	r := &m.rl
	if hold <= 0 || m.room_.Load() == nil {
		if r.next != nil {
			r.next.wipe()
			r.next = nil
		}
		m.swapRoomLocked(ns)
		return
	}
	if r.next != nil {
		r.next.wipe() // announced, never used to seal
	} else {
		r.nextFirst = now
	}
	// A key that replaces a waiting one does not restart the hold: from the first
	// announcement on, the old key seals for one second at most, however often
	// the people in the room change.
	r.switchAt = now.Add(hold)
	if limit := r.nextFirst.Add(maxHold); r.switchAt.After(limit) {
		r.switchAt = limit
	}
	r.next = ns
}

func (m *member) swapRoomLocked(ns *sealState) {
	if old := m.room_.Swap(ns); old != nil {
		old.wipe()
	}
	_ = m.krAdd(uint8(m.selfUID.Load()), ns.key, m.self.Ed25519) // so our own MusicInfo opens
	m.fireRekey = true
}

// sealingForPeersLocked is the key the peers are given: the announced one if a
// key waits to start, else the current one.
func (m *member) keyForPeersLocked() *sealState {
	if m.rl.next != nil {
		return m.rl.next
	}
	return m.room_.Load()
}

func (m *member) maybeSwitchKeyLocked(now time.Time) {
	r := &m.rl
	if r.next != nil && !now.Before(r.switchAt) {
		ns := r.next
		r.next = nil
		m.swapRoomLocked(ns)
	}
}

// ---- the pump ---------------------------------------------------------------

// relayPumpLocked runs the periodic work of a relay member.
func (m *member) relayPumpLocked(now time.Time) {
	r := &m.rl
	if m.isHost {
		return
	}
	if r.mode == modePending && now.Sub(r.modeAt) > pendingMax {
		m.setModeLocked(modeAway, now)
	}
	m.checkWithheldLocked(now)
	m.takeOfferLocked(now)
	m.maybeSwitchKeyLocked(now)
	m.expireGuestsLocked(now)
	if r.mode == modeAway && r.admitted {
		m.awayPumpLocked(now)
	}
}

// awayPumpLocked keeps the peers, their verification and this member's key
// right while the owner is away.
func (m *member) awayPumpLocked(now time.Time) {
	r := &m.rl
	if !m.fwdKnown {
		return
	}
	self := uint8(m.selfUID.Load())
	want := map[uint8]bool{}
	for _, uid := range m.fwd {
		if uid != self && uid != m.hostUID {
			want[uid] = true
		}
	}
	for uid := range want {
		m.peerLocked(uid, true)
	}
	for uid, p := range m.peers {
		if !want[uid] && uid != m.hostUID {
			m.dropAwayPeerLocked(uid, p, now)
		}
	}
	for uid := range want {
		if p := m.peers[uid]; p != nil {
			m.verifyLocked(p, now)
		}
	}
	cur := m.sendSetLocked(want)
	m.renewForLostLocked(cur, now)
	if !sameSendSet(cur, r.sendSet) && !r.rekeyReq {
		r.rekeyReq, r.rekeyAt = true, now.Add(awayDebounce)
	}
	if r.rekeyReq && !now.Before(r.rekeyAt) {
		m.awayRekeyLocked(cur, now)
	}
}

// sendSetLocked lists the verified peers that have a channel and are in the
// forwarder's roster.
func (m *member) sendSetLocked(want map[uint8]bool) []sendEnt {
	var out []sendEnt
	for uid, p := range m.peers {
		if want[uid] && p.ap.verified && p.ch != nil && p.ch.ch.Done() {
			out = append(out, sendEnt{uid, p.ap.vid.X25519})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].uid < out[j].uid })
	return out
}

func sameSendSet(a, b []sendEnt) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func inSendSet(set []sendEnt, uid uint8) bool {
	for _, e := range set {
		if e.uid == uid {
			return true
		}
	}
	return false
}

// awayRekeyLocked makes the new room key for the send set cur (2.15.5).
func (m *member) awayRekeyLocked(cur []sendEnt, now time.Time) {
	r := &m.rl
	immediate := r.rekeyNow
	r.rekeyReq, r.rekeyNow = false, false
	r.sendSet = cur
	if len(cur) == 0 {
		// Nobody to give the key to, and nobody to announce it to: the key that
		// seals now may be one that a person who is gone (or no longer verified)
		// still holds, so it is replaced at once.
		immediate = true
	}
	k, err := e2e.NewSenderKey(e2e.ClassRoom, m.nextAwayEpochLocked(), 0)
	if err != nil {
		return
	}
	hold := r.hold
	if immediate {
		hold = 0
	}
	m.installRoomLocked(k, hold, now)
	for _, p := range m.peers {
		p.key.reset()
	}
	m.wake()
}

// ---- peers ------------------------------------------------------------------

// dropAwayPeerLocked forgets a user who left the forwarder's roster.
func (m *member) dropAwayPeerLocked(uid uint8, p *peer, now time.Time) {
	if dev, ok := p.deviceKey(); ok {
		m.markLostLocked(dev) // if it comes back, it gets keys made after it left
	}
	if p.ap.verified && p.ap.pass != nil && p.ap.viaPass {
		m.rl.gone[p.ap.pass.ID] = now
	}
	m.kr.RemoveSender(uid)
	delete(m.pend, pendKey{uid, e2e.ClassRoom})
	delete(m.pend, pendKey{uid, e2e.ClassShare})
	if m.watchers[uid] != nil {
		delete(m.watchers, uid)
		m.rotateWant = true
	}
	delete(m.watching, uid)
	delete(m.stops, uid)
	delete(m.peers, uid)
	m.dirty = true
}

// forgetPeerKeysLocked ends what a peer may do: its keys are wiped and a share
// key it held goes to nobody new.
func (m *member) forgetPeerKeysLocked(uid uint8) {
	m.kr.RemoveSender(uid)
	delete(m.pend, pendKey{uid, e2e.ClassRoom})
	delete(m.pend, pendKey{uid, e2e.ClassShare})
	if m.watchers[uid] != nil {
		delete(m.watchers, uid)
		m.rotateWant = true
	}
}

// channelKey returns the static key the peer's channel proved.
func (p *peer) channelKey() ([32]byte, bool) {
	if p.ch == nil || !p.ch.ch.Done() {
		return [32]byte{}, false
	}
	return p.ch.ch.RemoteStatic()
}

// ownerChannelLocked reports whether p's established channel proved the pinned
// owner's device key. That, and nothing else, makes a channel the owner's: the
// user ID the forwarder calls the owner (m.hostUID) is a routing hint and can be
// anybody's. Everything the owner alone may do or be told goes through here.
func (m *member) ownerChannelLocked(p *peer) bool {
	if p == nil || m.host.X25519 == ([32]byte{}) {
		return false
	}
	k, ok := p.channelKey()
	return ok && k == m.host.X25519
}

// channelKeyOrZero is channelKey that accepts a nil peer.
func (p *peer) channelKeyOrZero() ([32]byte, bool) {
	if p == nil {
		return [32]byte{}, false
	}
	return p.channelKey()
}

// registryAllowsLocked reports whether the newest registry holds the key with
// the switch "can join without the owner" on.
func (m *member) registryAllowsLocked(k [32]byte) bool {
	if m.rl.regTr == nil {
		return false
	}
	reg := m.rl.regTr.Current()
	if reg == nil {
		return false
	}
	e, ok := reg.Find(k)
	return ok && e.Flags&e2e.RegistryCanJoinWithoutOwner != 0
}

// verifyLocked decides who the peer is from the owner's documents (2.15.2).
func (m *member) verifyLocked(p *peer, now time.Time) {
	r := &m.rl
	was, wasID, wasName := p.ap.verified, p.ap.vid, p.ap.vname
	ok, viaPass := false, false
	var id e2e.PublicIdentity
	name := ""
	if k, have := p.channelKey(); have {
		if r.regTr != nil {
			if reg := r.regTr.Current(); reg != nil {
				if e, found := reg.Find(k); found && e.Flags&e2e.RegistryCanJoinWithoutOwner != 0 {
					ok, id, name = true, e.Identity, e.Name
				}
			}
		}
		if !ok && p.ap.pass != nil && p.ap.pass.Guest.X25519 == k && !r.passes.Dead(p.ap.pass) {
			ok, viaPass, id, name = true, true, p.ap.pass.Guest, p.ap.pass.Name
			delete(r.gone, p.ap.pass.ID)
		}
	}
	p.ap.verified, p.ap.vid, p.ap.vname, p.ap.viaPass = ok, id, name, viaPass
	switch {
	case was && (!ok || !wasID.Equal(id)):
		// The peer lost its place (the registry dropped it, its pass ended, its
		// switch is off): nothing it sends is opened from now on and the next
		// key goes without it, at once.
		m.forgetPeerKeysLocked(p.uid)
		m.rl.rekeyNow = true
		if !m.rl.rekeyReq {
			m.rl.rekeyReq, m.rl.rekeyAt = true, now
		}
		m.dirty = true
	case !was && ok:
		p.key.reset()
		p.ap.docHave.reset()
		m.dirty = true
	case ok && wasName != name:
		m.dirty = true
	}
}

// reverifyLocked checks every peer again (a document changed).
func (m *member) reverifyLocked(now time.Time) {
	if m.rl.mode != modeAway {
		return
	}
	for _, p := range m.peers {
		m.verifyLocked(p, now)
	}
}

// expireGuestsLocked ends the pass of a guest that has been gone for the window.
func (m *member) expireGuestsLocked(now time.Time) {
	for id, t := range m.rl.gone {
		if now.Sub(t) > m.rl.window {
			m.rl.passes.End(id)
			delete(m.rl.gone, id)
		}
	}
}

// onIntroLocked handles a peer announcing its transport key.
func (m *member) onIntroLocked(from uint8, key [32]byte, now time.Time) {
	if !m.awayMember() || m.rl.mode != modeAway || from == m.hostUID || from == uint8(m.selfUID.Load()) {
		return
	}
	if key == ([32]byte{}) || key == m.self.X25519 {
		return
	}
	p := m.peerLocked(from, true)
	if p == nil {
		return
	}
	if (p.ap.hinted && p.ap.hint != key) || (!p.ap.hinted && p.id.X25519 != ([32]byte{}) && p.id.X25519 != key) {
		// The user ID changed hands: nothing of the old occupant is kept.
		if dev, ok := p.deviceKey(); ok {
			m.markLostLocked(dev) // a forwarder can hand the user ID back to it
		}
		m.forgetPeerKeysLocked(from)
		old := p.ap.verified
		p.ch, p.next, p.init = nil, nil, nil
		p.ap = awayPeer{}
		p.id = e2e.PublicIdentity{}
		if old {
			m.rl.rekeyNow = true
			if !m.rl.rekeyReq {
				m.rl.rekeyReq, m.rl.rekeyAt = true, now
			}
		}
	}
	if !p.ap.hinted {
		p.ap.hint, p.ap.hinted = key, true
		p.ap.intro.reset() // answer with our own, so the peer can open its side
		m.wake()
	}
	// A peer that announces itself to us while we hold a channel with it has lost
	// its end (it restarted, possibly under the same user ID before the forwarder
	// showed it gone): if the channel is ours to open, open it again. Not twice
	// within a few seconds, so intros that were already on the way do no harm.
	if p.ch != nil && p.ch.ch.Done() && now.Sub(p.ap.restartedAt) > 3*time.Second {
		// The peer has no hint for us either (that is why it asks): tell it, and
		// open the channel again if it is ours to open.
		p.ap.restartedAt = now
		p.ap.heard = false
		p.ap.intro.reset()
		if _, _, init := m.initiatesLocked(p); init {
			p.restart = true
		}
		m.wake()
	}
}

// ---- documents --------------------------------------------------------------

func (m *member) regVersionLocked() uint32 {
	if m.rl.regTr == nil {
		return 0
	}
	return m.rl.regTr.Version()
}

func (m *member) rulesVersionLocked() uint32 {
	if m.rl.rulesTr == nil {
		return 0
	}
	return m.rl.rulesTr.Version()
}

// acceptRegistryLocked takes a signed registry if it is the owner's, for this
// room, and newer than the one held.
func (m *member) acceptRegistryLocked(signed []byte, now time.Time) bool {
	r := &m.rl
	if r.regTr == nil {
		return false
	}
	if v, ok := e2e.PeekRegistryVersion(signed); !ok || v <= r.regTr.Version() {
		return false
	}
	prev := r.regTr.Current()
	reg, err := r.regTr.Accept(signed)
	if err != nil {
		return false
	}
	r.regSigned = bytes.Clone(signed)
	r.docsChanged = true
	for _, p := range m.peers {
		p.ap.docHave.reset()
		p.ap.docReg.reset()
	}
	m.noteWithheldLocked(prev, reg, now)
	m.endPassesLocked(reg)
	m.reverifyLocked(now)
	m.dirty = true
	return true
}

func (m *member) acceptRulesLocked(signed []byte) bool {
	r := &m.rl
	if r.rulesTr == nil {
		return false
	}
	if v, ok := e2e.PeekRulesVersion(signed); !ok || v <= r.rulesTr.Version() {
		return false
	}
	if _, err := r.rulesTr.Accept(signed); err != nil {
		return false
	}
	r.rulesSigned = bytes.Clone(signed)
	r.docsChanged = true
	for _, p := range m.peers {
		p.ap.docHave.reset()
		p.ap.docRules.reset()
	}
	m.dirty = true
	return true
}

// endPassesLocked takes what the owner's registry says about guest passes: the
// ones below its MinPass and the ones it lists are dead for good. Nobody is
// verified by one again, a guest that was shown one is not accepted by the
// owner's session, and the guest itself drops its pass.
func (m *member) endPassesLocked(reg *e2e.Registry) {
	r := &m.rl
	r.passes.RaiseMin(reg.MinPass)
	for _, id := range reg.Ended {
		r.passes.End(id)
		delete(r.gone, id)
	}
	for uid, gp := range r.guestPass {
		if r.passes.Dead(gp) {
			delete(r.guestPass, uid)
		}
	}
	for _, p := range m.peers {
		if p.ap.pass != nil && r.passes.Dead(p.ap.pass) {
			p.ap.pass = nil
		}
	}
	if r.myPassInfo != nil && r.passes.Dead(r.myPassInfo) {
		r.myPass, r.myPassInfo = nil, nil
		r.passChanged = true
	}
}

// GuestPassShown returns the ID of the pass the person with this device key
// showed this (the owner's) session on its own channel.
func (s *Session) GuestPassShown(device [32]byte) (e2e.PassID, bool) {
	m := s.mp.Load()
	if m == nil {
		return e2e.PassID{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, gp := range m.rl.guestPass {
		if gp.Guest.X25519 == device {
			return gp.ID, true
		}
	}
	return e2e.PassID{}, false
}

// pollHostDocsLocked lets the owner's session pick up the documents its app
// signs (the app keeps them current).
func (m *member) pollHostDocsLocked() {
	hc := m.hostCf
	r := &m.rl
	if hc == nil {
		return
	}
	if hc.Docs != nil && r.regTr != nil {
		reg, rules := hc.Docs()
		if len(reg) > 0 {
			if v, ok := e2e.PeekRegistryVersion(reg); ok && v > r.regTr.Version() {
				if doc, err := r.regTr.Accept(reg); err == nil {
					r.regSigned = bytes.Clone(reg)
					for _, p := range m.peers {
						p.ap.docHave.reset()
						p.ap.docReg.reset()
					}
					m.endPassesLocked(doc)
				}
			}
		}
		if len(rules) > 0 {
			if v, ok := e2e.PeekRulesVersion(rules); ok && v > r.rulesTr.Version() {
				if _, err := r.rulesTr.Accept(rules); err == nil {
					r.rulesSigned = bytes.Clone(rules)
					for _, p := range m.peers {
						p.ap.docHave.reset()
						p.ap.docRules.reset()
					}
				}
			}
		}
	}
	if hc.RoomName != nil && r.nameTr != nil {
		if b := hc.RoomName(); !bytes.Equal(b, r.nameSigned) {
			if n, err := e2e.ParseSignedRoomName(b, m.host); err == nil && n.Room == m.room {
				m.holdNameLocked(b, n)
				m.dirty = true
			} else if len(b) == 0 {
				r.nameSigned, r.name, r.nameVer = nil, "", 0
				m.dirty = true
			}
		}
	}
	if hc.RelayMove != nil {
		if mv := hc.RelayMove(); !bytes.Equal(mv, r.move) {
			r.move = bytes.Clone(mv)
			for _, p := range m.peers {
				p.ap.move.reset()
			}
		}
	}
}

// pumpDocsLocked sends what is due on an established channel: the versions this
// member holds, the documents the peer lacks (only to a peer this member has
// accepted), this member's own guest pass, and the RelayMove.
func (m *member) pumpDocsLocked(p *peer, trusted bool, now time.Time) {
	r := &m.rl
	if !m.relay || r.regTr == nil {
		return
	}
	if p.ap.docHave.due(now) && m.sendPlainLocked(p, e2e.MarshalDocHave(m.regVersionLocked(), m.rulesVersionLocked()), now) {
		p.ap.docHave.sent(now)
	}
	if r.myPass != nil && p.ap.passOut.due(now) {
		if msg, err := e2e.MarshalGuestPass(r.myPass); err == nil && m.sendPlainLocked(p, msg, now) {
			p.ap.passOut.sent(now)
		}
	}
	if !trusted {
		return
	}
	if r.regSigned != nil && m.regVersionLocked() > p.ap.theirReg && p.ap.docReg.due(now) {
		if msg, err := e2e.MarshalDocRegistry(r.regSigned); err == nil && m.sendPlainLocked(p, msg, now) {
			p.ap.docReg.sent(now)
		}
	}
	if r.rulesSigned != nil && m.rulesVersionLocked() > p.ap.theirRules && p.ap.docRules.due(now) {
		if msg, err := e2e.MarshalDocRules(r.rulesSigned); err == nil && m.sendPlainLocked(p, msg, now) {
			p.ap.docRules.sent(now)
		}
	}
	m.pumpNameLocked(p, now)
}

// pumpGrantLocked hands the owner's pass to the person allowed once, and the
// RelayMove to a member (host side).
func (m *member) pumpHostExtrasLocked(p *peer, member bool, now time.Time) {
	r := &m.rl
	if pass := r.grants[p.id.X25519]; pass != nil && p.id.X25519 != ([32]byte{}) && p.ap.grant.due(now) {
		if msg, err := e2e.MarshalGuestPass(pass); err == nil && m.sendPlainLocked(p, msg, now) {
			p.ap.grant.sent(now)
		}
	}
	if member && len(r.move) > 0 && p.ap.move.due(now) {
		if p.ch != nil && p.ch.ch.Done() && m.sendPlainLocked(p, r.move, now) {
			p.ap.move.sent(now)
		}
	}
}

// takeMyPassLocked keeps a pass the owner signed for this device.
func (m *member) takeMyPassLocked(signed []byte) bool {
	if len(m.host.Ed25519) == 0 {
		return false
	}
	p, err := e2e.VerifyGuestPass(signed, m.room, m.host.Ed25519)
	if err != nil || !p.Guest.Equal(m.self) || m.rl.passes.Dead(p) {
		return false
	}
	if m.rl.myPassInfo != nil && m.rl.myPassInfo.ID == p.ID {
		return true
	}
	m.rl.myPass, m.rl.myPassInfo = bytes.Clone(signed), p
	m.rl.passChanged = true
	for _, q := range m.peers {
		q.ap.passOut.reset()
	}
	return true
}

// ---- the room name ------------------------------------------------------------

func (m *member) holdNameLocked(signed []byte, n *e2e.RoomName) {
	m.rl.nameSigned, m.rl.name, m.rl.nameVer = bytes.Clone(signed), n.Name, n.Version
}

// pumpNameLocked gives the room name to a peer that has not shown it holds it.
// Only a person who is admitted gets it: one in the owner's member list, or
// verified while the owner is away, on the channel of that very device.
func (m *member) pumpNameLocked(p *peer, now time.Time) {
	r := &m.rl
	l := p.ch
	if r.nameSigned == nil || l == nil || l.nameHave >= r.nameVer || !m.peerIsMemberLocked(p) {
		return
	}
	if l.nameOf != r.nameVer {
		l.nameOf = r.nameVer
		l.name.reset() // a new name goes at once
	}
	if !l.name.due(now) {
		return
	}
	if msg, err := e2e.MarshalDocName(r.nameSigned); err == nil && m.sendPlainLocked(p, msg, now) {
		l.name.sent(now)
	}
}

// onNameLocked takes a signed room name from a channel and answers with its
// version, so the peer stops repeating it. The owner's session takes no name
// from anybody.
func (m *member) onNameLocked(p *peer, signed []byte, now time.Time) (changed bool) {
	r := &m.rl
	v, ok := e2e.PeekRoomNameVersion(signed)
	if !ok || r.nameTr == nil || p.ch == nil {
		return false
	}
	if !m.isHost && v > r.nameTr.Version() {
		n, err := r.nameTr.Accept(signed)
		if err != nil {
			return false
		}
		m.holdNameLocked(signed, n)
		r.docsChanged, m.dirty, changed = true, true, true
	}
	p.ch.nameHave = max(p.ch.nameHave, v)
	if !now.Before(p.ch.nameAck) && m.sendPlainLocked(p, e2e.MarshalNameHave(v), now) {
		p.ch.nameAck = now.Add(nameAckGap)
	}
	return changed
}

// roomName returns the signed room name this session holds and the name in it.
func (s *Session) roomName() (signed []byte, name string) {
	m := s.mp.Load()
	if m == nil {
		return nil, ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return bytes.Clone(m.rl.nameSigned), m.rl.name
}

// onDocLocked handles the document messages of a channel.
func (m *member) onDocLocked(p *peer, typ byte, pt []byte, now time.Time) (changed bool) {
	r := &m.rl
	switch typ {
	case e2e.MsgDocHave:
		reg, rules, err := e2e.DecodeDocHave(pt)
		if err != nil || !m.relay {
			return false
		}
		p.ap.theirReg, p.ap.theirRules = reg, rules
	case e2e.MsgDocRegistry:
		signed, err := e2e.DecodeDocRegistry(pt)
		if err != nil || !m.relay {
			return false
		}
		return m.acceptRegistryLocked(signed, now)
	case e2e.MsgDocRules:
		signed, err := e2e.DecodeDocRules(pt)
		if err != nil || !m.relay {
			return false
		}
		return m.acceptRulesLocked(signed)
	case e2e.MsgDocName:
		signed, err := e2e.DecodeDocName(pt)
		if err != nil || !m.relay {
			return false
		}
		return m.onNameLocked(p, signed, now)
	case e2e.MsgNameHave:
		if v, err := e2e.DecodeNameHave(pt); err == nil && p.ch != nil {
			p.ch.nameHave = max(p.ch.nameHave, v)
		}
	case e2e.MsgGuestPass:
		signed, err := e2e.DecodeGuestPass(pt)
		if err != nil || !m.relay || len(m.host.Ed25519) == 0 {
			return false
		}
		gp, err := e2e.VerifyGuestPass(signed, m.room, m.host.Ed25519)
		if err != nil {
			return false
		}
		k, ok := p.channelKey()
		if m.isHost {
			// A guest shows the owner the pass the owner signed for it.
			if ok && gp.Guest.X25519 == k && !r.passes.Dead(gp) {
				r.guestPass[p.uid] = gp
				m.wake()
			}
			return false
		}
		if gp.Guest.Equal(m.self) {
			// Our own pass, from the owner.
			if p.uid == m.hostUID && ok && k == m.host.X25519 {
				return m.takeMyPassLocked(signed)
			}
			return false
		}
		// Another guest showing us its own pass over its own channel.
		if ok && gp.Guest.X25519 == k && !r.passes.Dead(gp) && (p.ap.pass == nil || p.ap.pass.ID != gp.ID) {
			p.ap.pass = gp
			if r.mode == modeAway {
				m.verifyLocked(p, now)
			}
			return true
		}
	case e2e.MsgPassEnd:
		id, err := e2e.DecodePassEnd(pt)
		if err != nil {
			return false
		}
		if m.isHost {
			// A guest that leaves says so on its own channel; the owner's app ends
			// the pass (it signs the registry that tells everybody).
			if k, ok := p.channelKey(); ok && m.hostCf != nil && m.hostCf.PassEnded != nil {
				r.passEnds = append(r.passEnds, passEnd{id, k})
				m.wake()
			}
			return false
		}
		if p.ap.pass != nil && p.ap.pass.ID == id {
			r.passes.End(id)
			delete(r.gone, id)
			if r.mode == modeAway {
				m.verifyLocked(p, now)
			}
			return true
		}
	}
	return false
}

// sendPassEnd tells every peer that this guest's pass ends (the guest is
// leaving). A member that is not a guest sends nothing.
func (m *member) sendPassEnd() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rl.myPassInfo == nil || !m.link {
		return
	}
	msg := e2e.MarshalPassEnd(m.rl.myPassInfo.ID)
	now := time.Now()
	for _, p := range m.peers {
		if p.ch != nil && p.ch.ch.Done() {
			m.sendPlainLocked(p, msg, now)
		}
	}
}

// onMoveLocked handles a RelayMove from the owner.
func (m *member) onMoveLocked(p *peer, pt []byte) bool {
	if m.isHost || p.uid != m.hostUID || m.hostUID == 0 {
		return false
	}
	if k, ok := p.channelKey(); !ok || k != m.host.X25519 {
		return false
	}
	tr := m.moveTrackerLocked()
	if tr == nil {
		return false
	}
	mv, err := tr.Accept(pt)
	if err != nil {
		return false
	}
	m.rl.moveEv, m.rl.moveSign = mv, bytes.Clone(pt)
	return true
}

// ---- names and display ------------------------------------------------------

// awayNamesLocked returns the names the owner signed for the people here: this
// member and the verified peers. A name that two people share gets a number.
func (m *member) awayNamesLocked() map[uint8]string {
	out := map[uint8]string{}
	taken := map[string]bool{}
	self := uint8(m.selfUID.Load())
	if self > 0 {
		name := m.name
		if r := m.rl.regTr; r != nil {
			if reg := r.Current(); reg != nil {
				if e, ok := reg.Find(m.self.X25519); ok {
					name = e.Name
				}
			}
		}
		if m.rl.myPassInfo != nil {
			name = m.rl.myPassInfo.Name
		}
		out[self] = proto.SanitizeName(name)
		taken[nameKey(name)] = true
	}
	uids := make([]int, 0, len(m.peers))
	for uid, p := range m.peers {
		if p.ap.verified {
			uids = append(uids, int(uid))
		}
	}
	sort.Ints(uids)
	for _, u := range uids {
		n := uniqueName(m.peers[uint8(u)].ap.vname, taken)
		taken[nameKey(n)] = true
		out[uint8(u)] = n
	}
	return out
}

// flushRelay returns the events the last locked step collected (call without
// m.mu through flush).
func (m *member) takeRelayEventsLocked() (docs bool, reg, rules []byte, pass []byte, passNew bool, mv *e2e.RelayMove, mvSigned []byte) {
	r := &m.rl
	if r.docsChanged {
		docs, reg, rules = true, bytes.Clone(r.regSigned), bytes.Clone(r.rulesSigned)
		r.docsChanged = false
	}
	if r.passChanged {
		passNew, pass = true, bytes.Clone(r.myPass)
		r.passChanged = false
	}
	if r.moveEv != nil {
		mv, mvSigned = r.moveEv, r.moveSign
		r.moveEv, r.moveSign = nil, nil
	}
	return
}

// GrantPass gives the owner's session the pass to hand to the person with this
// device key, who was allowed once (host only). The pass goes over the person's
// channel and is repeated until the person is in the room.
func (s *Session) GrantPass(device [32]byte, signed []byte) {
	m := s.mp.Load()
	if m == nil || !m.isHost || !m.relay {
		return
	}
	m.mu.Lock()
	m.rl.grants[device] = bytes.Clone(signed)
	for _, p := range m.peers {
		if p.id.X25519 == device {
			p.ap.grant.reset()
		}
	}
	m.mu.Unlock()
	m.wake()
}

// RevokePass forgets a granted pass (the person left).
func (s *Session) RevokePass(device [32]byte) {
	m := s.mp.Load()
	if m == nil || !m.isHost {
		return
	}
	m.mu.Lock()
	delete(m.rl.grants, device)
	m.mu.Unlock()
}

// Docs returns the newest signed registry and rules this session holds.
func (s *Session) Docs() (registry, rules []byte) {
	m := s.mp.Load()
	if m == nil {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return bytes.Clone(m.rl.regSigned), bytes.Clone(m.rl.rulesSigned)
}

// saveRelayDocs writes what a member learned about the room (the newest
// documents and its own pass) into the saved room, and tells the app.
func (s *Session) saveRelayDocs(reg, rules, pass []byte, docs, passNew bool) {
	if docs {
		if f := s.cfg.OnDocs; f != nil {
			f(reg, rules)
		}
	}
	if passNew {
		if f := s.cfg.OnGuestPass; f != nil {
			f(pass)
		}
	}
	if s.cfg.Rooms == nil || !s.tgt.save || !s.tgt.relay {
		return
	}
	s.mu.Lock()
	saved := s.admittedOne
	s.mu.Unlock()
	if !saved {
		return // saveRoom writes them with the room when the session is first admitted
	}
	name, _ := s.roomName()
	err := s.cfg.Rooms.Update(s.tgt.host, func(r *Room) {
		if docs {
			r.Registry, r.Rules, r.NameDoc = reg, rules, name
		}
		if passNew {
			r.Pass = pass
		}
	})
	if err != nil {
		s.log.Warn("saving the room documents failed", "err", err)
	}
}

// relayMoved handles a verified RelayMove: the saved room points at the relay
// from now on (docs/02 2.15.8).
func (s *Session) relayMoved(mv *e2e.RelayMove, signed []byte) {
	if f := s.cfg.OnRelayMove; f != nil {
		f(mv, signed)
	}
}
