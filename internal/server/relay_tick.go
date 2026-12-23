package server

import (
	"sort"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/relaywire"
)

// relayTick runs on the maintenance goroutine (every Tick).
func (s *Server) relayTick(now time.Time) {
	rel := s.rel
	s.mu.RLock()
	here := s.ownerHereLocked()
	s.mu.RUnlock()
	if here != rel.lastHere {
		rel.lastHere = here
		if here {
			s.log.Info("owner connected")
		} else {
			s.log.Info("owner away: the room continues for remembered members")
			s.relayOwnerAway()
		}
		s.notify()
	}
	if n := len(*s.room.Load()); n != rel.lastCount {
		if (n == 0) != (rel.lastCount == 0) {
			s.log.Info("room", "active", n > 0)
		}
		rel.lastCount = n
		s.log.Info("members", "count", n)
	}
	// The worker writes: rosters and expiry must not wait for the disk either.
	if rel.invDirty.Load() || rel.passDirty.Load() {
		select {
		case rel.flushQ <- struct{}{}:
		default:
		}
	}
	if here && (rel.dirty.Swap(false) || now.Sub(rel.lastState) >= 2*time.Second) {
		rel.lastState = now
		s.relaySendState(now)
	}
	if now.Sub(rel.lastLog) >= 5*time.Minute {
		rel.lastLog = now
		in := s.RelayInfo()
		s.log.Info("status", "members", in.Members, "waiting", in.Waiting, "invites", in.Invites, "owner", in.OwnerHere)
	}
}

// relayOwnerAway is called when the owner has gone. Anyone waiting for the
// owner's decision is sent away, and so is every member who may only be here
// while the owner is (a remembered member with that switch on stays, and so does
// a guest with a pass).
func (s *Server) relayOwnerAway() {
	s.mu.Lock()
	var wait, drop []*sess
	for _, sc := range s.sessions {
		switch sc.state.Load() {
		case stWaiting:
			wait = append(wait, sc)
		case stAdmitted:
			if !s.isHostKey(sc.key) && !s.approvedLocked(sc.key) {
				drop = append(drop, sc)
			}
		}
	}
	s.mu.Unlock()
	s.dropAll(append(wait, drop...), proto.ByeHostClosed)
}

// relaySendState tells the owner what the relay knows: its status, the waiting
// room, the invites and the members. The owner's app asks for it with Sync, and
// it is repeated often enough that a lost datagram does not matter.
func (s *Server) relaySendState(now time.Time) {
	rel := s.rel
	s.mu.RLock()
	owner := s.byKey[s.hostKeyV()]
	if owner == nil || owner.state.Load() != stAdmitted {
		s.mu.RUnlock()
		return
	}
	room := *s.room.Load()
	st := relaywire.RelayStatus{
		Proto: proto.Version, Flags: relaywire.StatusOwnerHere, Members: uint8(len(room)), MaxMembers: uint8(s.maxUsers),
		Waiting: uint8(min(len(s.pending), 255)), Version: rel.cfg.Version,
		UptimeSeconds: uint32(min(now.Sub(rel.started)/time.Second, 1<<31)),
	}
	if s.locked {
		st.Flags |= relaywire.StatusLocked
	}
	if s.egress != nil {
		st.Flags |= relaywire.StatusBWCap
	}
	st.RegistryVersion, st.RulesVersion = rel.regVersion, rel.rulesVersion
	members := make([]relaywire.MemberEntry, 0, len(room))
	for _, sc := range room {
		var f byte
		switch {
		case s.isHostKey(sc.key):
			f |= relaywire.MemberOwner
		case rel.passes[sc.key] != nil:
			f |= relaywire.MemberGuest
		}
		if rel.inRegistryLocked(sc.key) {
			f |= relaywire.MemberRemembered
		}
		if sc.srvMuted.Load() {
			f |= relaywire.MemberServerMute
		}
		members = append(members, relaywire.MemberEntry{UID: sc.uid, Key: sc.key, Flags: f})
	}
	waiting := make([]relaywire.WaitingEntry, 0, len(s.pending))
	for _, pe := range s.pending {
		age := max(now.UnixNano()-pe.sess.waitSince, 0) / int64(time.Second)
		waiting = append(waiting, relaywire.WaitingEntry{ID: pe.id, UID: pe.sess.uid, Key: pe.sess.key, AgeSec: uint16(min(age, 65535))})
	}
	s.mu.RUnlock()
	sort.Slice(waiting, func(i, j int) bool { return waiting[i].ID < waiting[j].ID })

	// Sharing and music flags come from their own hubs.
	for i := range members {
		if u := s.userByID(room, members[i].UID); u != nil {
			var u2 User
			s.shareInfo(&u2, u, now.UnixNano())
			if u2.Sharing {
				members[i].Flags |= relaywire.MemberSharing
			}
		}
	}
	if ms := s.MusicStatus(); ms.Active {
		for i := range members {
			if members[i].UID == ms.Player {
				members[i].Flags |= relaywire.MemberMusic
			}
		}
	}
	rates := s.meter.AllRates(now)
	st.EgressKbps, st.IngressKbps = uint32(rates.Up), uint32(rates.Down)
	invs := s.invites.List()
	st.Invites = uint8(min(len(invs), 255))
	list := make([]relaywire.InviteEntry, 0, len(invs))
	for _, in := range invs {
		left := in.Expires.Sub(s.cfg.Clock()) / time.Second
		list = append(list, relaywire.InviteEntry{ID: in.ID, UsesLeft: uint8(in.UsesLeft), SecondsLeft: uint32(max(left, 0)), Reserved: in.Reserved})
	}

	s.sendPayload(owner, relaywire.AppendRelayStatus(nil, st))
	s.sendPayload(owner, relaywire.AppendWaiting(nil, waiting))
	s.sendPayload(owner, relaywire.AppendInvites(nil, list))
	s.sendPayload(owner, relaywire.AppendMembers(nil, members))
}

func (s *Server) userByID(room []*sess, uid uint8) *sess {
	for _, sc := range room {
		if sc.uid == uid {
			return sc
		}
	}
	return nil
}

// relayFlush writes what changed to disk. The caller holds the write lock and
// not s.mu.
func (s *Server) relayFlush() {
	rel := s.rel
	s.relayFlushInvites()
	if rel.passDirty.Swap(false) {
		s.mu.RLock()
		ps := PassState{}
		for _, p := range rel.passes {
			ps.Active = append(ps.Active, append([]byte(nil), p.signed...))
		}
		for _, id := range rel.endedList {
			ps.Ended = append(ps.Ended, id)
		}
		s.mu.RUnlock()
		sort.Slice(ps.Active, func(i, j int) bool { return string(ps.Active[i]) < string(ps.Active[j]) })
		if err := rel.store.SavePasses(ps); err != nil {
			s.log.Error("saving guest passes failed", "err", err)
			rel.passDirty.Store(true) // try again at the next tick
		}
	}
}

// relayFlushInvites writes the invites if they changed and reports success. The
// caller holds the write lock.
func (s *Server) relayFlushInvites() bool {
	rel := s.rel
	if !rel.invDirty.Swap(false) {
		return true
	}
	if err := rel.store.SaveInvites(s.invites.ExportSecrets()); err != nil {
		s.log.Error("saving invites failed", "err", err)
		rel.invDirty.Store(true)
		return false
	}
	return true
}

// RelayApplyReset makes a running relay forget its owner (the operator ran
// reset-owner): the room closes, every owner-related state is cleared and the
// new claim code takes effect. claim is the new pending claim, already written
// to disk by the caller.
func (s *Server) RelayApplyReset(claim *ClaimRecord) error {
	return s.relayForgetOwner(claim, true)
}

// RelayFailClosed closes the room of a relay that can no longer be sure who its
// owner is (its owner file is gone, or the file in which `reset-owner` says so
// cannot be read): every session gets a goodbye, the owner is forgotten in
// memory, and nobody can claim or join until the program is restarted, which
// reads the directory again. Nothing on disk is changed: what is there is
// exactly what the operator has to look at.
func (s *Server) RelayFailClosed() {
	if s.relayForgetOwner(nil, false) == nil {
		s.log.Warn("the room is closed until the relay is restarted")
	}
}

// RelayClose sends everyone in a room away and leaves it unable to let anyone in
// again, for a room that is being deleted. Nothing on disk is changed.
func (s *Server) RelayClose() {
	_ = s.relayForgetOwner(nil, false)
}

func (s *Server) relayForgetOwner(claim *ClaimRecord, clearStore bool) error {
	rel := s.rel
	if rel == nil {
		return errInvalidCfg
	}
	// Waits for the message the worker is on. Every session is dropped before the
	// lock is let go, so what still waits in the queue is not acted on.
	rel.lockWrites()
	defer rel.unlockWrites()
	if clearStore {
		if err := rel.store.ClearOwnerState(); err != nil {
			return err
		}
	}
	s.mu.Lock()
	rel.owner = nil
	rel.docs = nil
	rel.regVersion, rel.rulesVersion, rel.minPass = 0, 0, 0
	rel.regSigned, rel.rulesSigned = nil, nil
	rel.regFlags = map[[32]byte]uint16{}
	rel.passes = map[[32]byte]*passEntry{}
	rel.endedList = nil
	rel.ended = map[[8]byte]struct{}{}
	rel.invDirty.Store(false)
	rel.passDirty.Store(false)
	s.setHostKey([32]byte{})
	s.admittedRun = map[[32]byte]struct{}{}
	s.banned = map[[32]byte]struct{}{}
	s.mutedKeys = map[[32]byte]struct{}{}
	s.revoked = map[[32]byte]struct{}{}
	s.departed = map[[32]byte]time.Time{}
	s.locked = false
	if claim != nil {
		c := *claim
		rel.claim = &c
	} else {
		rel.claim = nil
	}
	all := make([]*sess, 0, len(s.sessions))
	for _, sc := range s.sessions {
		all = append(all, sc)
	}
	s.mu.Unlock()
	for _, in := range s.invites.List() {
		s.invites.Revoke(in.ID)
	}
	s.SetSharePolicy(SharePolicyEveryone)
	s.SetMusicPolicy(MusicPolicyEveryone)
	s.SetShareUploadLimit(0)
	s.dropAll(all, proto.ByeHostClosed)
	if clearStore {
		s.log.Info("owner forgotten: waiting for a new claim")
	}
	s.notify()
	return nil
}

// RelaySetClaim installs a new pending claim code on a relay that has no owner.
func (s *Server) RelaySetClaim(claim *ClaimRecord) {
	rel := s.rel
	if rel == nil {
		return
	}
	s.mu.Lock()
	if rel.owner == nil {
		if claim != nil {
			c := *claim
			rel.claim = &c
		} else {
			rel.claim = nil
		}
	}
	s.mu.Unlock()
}

// RelayClaimTag returns the proof hash of the pending claim (zero: none), so a
// watcher can tell whether the claim file on disk is the one in use.
func (s *Server) RelayClaimTag() (tag [32]byte, ok bool) {
	if s.rel == nil {
		return tag, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.rel.claim == nil {
		return tag, false
	}
	return s.rel.claim.ProofHash, true
}
