package client

import (
	"time"

	"squadvoice/internal/e2e"
)

// Keys are never given again over a new channel (docs/02 2.12.3, 2.15.5).
//
// A packet that a forwarder recorded opens again if a receiver, whose replay
// window was reset, is handed the very key the packet was sealed with: a
// receiver that restarted, lost its link, or only lost its state because a
// forwarder made it look so (an unauthenticated "hello" is enough). So a member
// that sees a new channel to a device, which means the device lost what it held,
// never gives that device a key it made before: it makes a new one. The number
// "before" is the generation of the newest key made so far (sealState.gen), kept
// per device key, which survives the peer entry and the user ID.

const (
	// renewGap is the least time between two room keys that are made because the
	// new channels of one device require it. Changes of the send set (somebody
	// added, gone, not verified any more) are not limited by it.
	renewGap = time.Second
	// bumpGap is the least time between two member lists that the new channels of
	// one listed member cause at the host. The first is immediate.
	bumpGap = 2 * time.Second
	// maxMarks bounds the per-device records. When it is full, every device is
	// treated as having lost its state (nothing is forgotten, keys are made anew).
	maxMarks = 256
)

// bumpMark is a listed member's new channels at the host.
type bumpMark struct {
	uid  uint8
	wait bool      // a new channel opened since the last list
	last time.Time // when a list last answered one
}

// newSealLocked makes the seal state of a new key and numbers it.
func (m *member) newSealLocked(k e2e.SenderKey) *sealState {
	ns := newSealState(k, m.sign)
	m.keyGen++
	ns.gen = m.keyGen
	return ns
}

// deviceKey returns the device key behind the peer: what its channel proved, else
// what verified it or what the member list says.
func (p *peer) deviceKey() ([32]byte, bool) {
	if k, ok := p.channelKey(); ok {
		return k, true
	}
	if p.ap.verified && p.ap.vid.X25519 != ([32]byte{}) {
		return p.ap.vid.X25519, true
	}
	if p.id.X25519 != ([32]byte{}) {
		return p.id.X25519, true
	}
	return [32]byte{}, false
}

// floorOf returns the generation up to which keys must not be given to dev.
func (m *member) floorOf(dev [32]byte) uint64 {
	return max(m.floorAll, m.floors[dev])
}

// markLostLocked records that dev may have lost the keys it was given: every key
// made so far stays away from it.
func (m *member) markLostLocked(dev [32]byte) {
	if _, ok := m.floors[dev]; !ok && len(m.floors) >= maxMarks {
		m.floorAll = m.keyGen
		clear(m.floors)
		clear(m.forced)
		return
	}
	m.floors[dev] = m.keyGen
}

// mayGiveLocked reports whether ss may be given to p: it was made after the last
// time the device behind p lost its state, and that device did not get it over
// another channel. The second rule covers a device that comes back under another
// user ID while the forwarder still lists the old one: that is a first channel of
// a new peer entry, so nothing was replaced, but its keyring is empty all the same.
func (m *member) mayGiveLocked(p *peer, ss *sealState) bool {
	dev, ok := p.deviceKey()
	if !ok {
		return false
	}
	if via := ss.given[dev]; via != nil && via != p.ch {
		m.markLostLocked(dev)
	}
	return ss.gen > m.floorOf(dev)
}

// gaveLocked records the channel over which ss was given to the device behind p.
func (ss *sealState) gaveLocked(p *peer) {
	if dev, ok := p.channelKey(); ok {
		if ss.given == nil {
			ss.given = map[[32]byte]*pairLink{}
		}
		ss.given[dev] = p.ch
	}
}

// channelReplacedLocked runs when p's channel was replaced by a new one that a
// message opened: the peer lost its state. What it held of ours is gone, so no
// key we made so far goes to it again, and the share key it was a watcher of is
// replaced.
func (m *member) channelReplacedLocked(p *peer) {
	dev, ok := p.channelKey()
	if !ok {
		return
	}
	m.markLostLocked(dev)
	if m.watchers[p.uid] != nil {
		delete(m.watchers, p.uid)
		m.rotateWant = true
	}
}

// renewForLostLocked asks for a new room key (with the normal hold) when a
// device of the send set may not be given the key this member has. One device
// causes it at most once per renewGap, and all that are due at once share one
// key; until then the device simply gets no key.
func (m *member) renewForLostLocked(cur []sendEnt, now time.Time) {
	r := &m.rl
	rs := m.keyForPeersLocked()
	if rs == nil || r.rekeyReq {
		return // a key is being made anyway
	}
	for _, e := range cur {
		if rs.gen > m.floorOf(e.x) || now.Sub(m.forced[e.x]) < renewGap {
			continue
		}
		if len(m.forced) >= maxMarks {
			clear(m.forced)
		}
		m.forced[e.x] = now
		r.rekeyReq, r.rekeyAt = true, now
	}
}

// ---- the host: new channels of listed members --------------------------------

// hostNewChannelLocked runs at the host when a listed member opened a new channel
// (dev is the device key the channel proved). The member may have restarted, and
// then its keyring is empty: it must not be handed the list of the epoch it had
// before, because the keys of that epoch that the others still hold would be
// given to it again. It waits for a new list.
func (m *member) hostNewChannelLocked(p *peer, dev [32]byte) {
	if !m.isHost || m.roster == nil {
		return
	}
	mb := memberByUID(m.roster, p.uid)
	if mb == nil || mb.Identity.X25519 != dev {
		return
	}
	p.holdList = true
	mk := m.bumps[dev]
	if mk == nil {
		mk = &bumpMark{}
		m.bumps[dev] = mk
	}
	mk.uid, mk.wait = p.uid, true
}

// bumpDueLocked reports whether a new list is due because of a listed member's
// new channel: the first of a member at once, then one per bumpGap. Several
// members that wait together share one list.
func (m *member) bumpDueLocked(now time.Time) bool {
	for _, mk := range m.bumps {
		if mk.wait && (mk.last.IsZero() || now.Sub(mk.last) >= bumpGap) {
			return true
		}
	}
	return false
}

// listSignedLocked runs after a new list was signed (for any reason): every wait
// is answered, nobody holds the old list back any more, and the records of
// devices that are not listed are dropped.
func (m *member) listSignedLocked(now time.Time, list []e2e.Member) {
	for dev, mk := range m.bumps {
		listed := false
		for _, mb := range list {
			if mb.Identity.X25519 == dev {
				listed = true
				break
			}
		}
		switch {
		case !listed:
			delete(m.bumps, dev)
		case mk.wait:
			mk.wait, mk.last = false, now
			m.log.Info("new member list for a listed member's new channel", "uid", mk.uid)
		}
	}
	for _, p := range m.peers {
		p.holdList = false
	}
}

// ---- a member list that is withheld --------------------------------------------

// noteWithheldLocked runs when a hosted relay member accepted a newer registry
// (prev is the one it held before, reg the new one). A person who is in this
// member's current list, is not this member or the owner, and either was in the
// registry before and is not in the new one, or holds a guest pass the new
// registry ends, has lost its place: the owner is about to sign a new list
// without it. If the list does not come, a forwarder is withholding it, and this
// member would go on sealing with a key that person holds. So it gives the list
// withheldWait and then works as if the owner were away (checkWithheldLocked),
// which seals a new key at once without that person.
//
// The evidence is the owner's own signed registry and nothing else. Another
// member's key epoch that is newer than this member's list is deliberately NOT
// taken as evidence that a list is missing: any member could send one and
// silence everybody else.
func (m *member) noteWithheldLocked(prev, reg *e2e.Registry, now time.Time) {
	r := &m.rl
	if !m.awayMember() || r.mode != modeHosted || m.roster == nil || !r.withheld.IsZero() {
		return
	}
	self := uint8(m.selfUID.Load())
	for _, mb := range m.roster.Members {
		if mb.UserID == self || mb.Identity.Equal(m.self) || mb.Identity.Equal(m.host) {
			continue
		}
		if _, is := reg.Find(mb.Identity.X25519); is {
			continue // still a member, also if a guest pass it held before ended
		}
		if prev != nil {
			if _, was := prev.Find(mb.Identity.X25519); was {
				r.withheld = now.Add(withheldWait)
				return
			}
		}
		if p := m.peers[mb.UserID]; p != nil && p.ap.pass != nil && reg.EndsPass(p.ap.pass) {
			r.withheld = now.Add(withheldWait)
			return
		}
	}
}

// checkWithheldLocked ends the wait: no newer list of the owner was applied in
// time, so this member works as if the owner were away. A newer list of the owner
// takes over again through the usual offer.
func (m *member) checkWithheldLocked(now time.Time) {
	r := &m.rl
	if r.withheld.IsZero() || now.Before(r.withheld) {
		return
	}
	r.withheld = time.Time{}
	if r.mode == modeHosted {
		m.log.Info("the owner's member list did not follow the registry: working as if the owner were away")
		m.setModeLocked(modeAway, now)
	}
}
