package server

import (
	"bytes"
	"crypto/subtle"
	"errors"
	"sync"
	"time"

	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
	"squadvoice/internal/relaywire"
)

// Owner control (relay mode). Only a session whose transport key is the owner's
// and that the relay admitted may send these; from anyone else they are dropped
// without any answer. Every message carries a sequence number the relay
// answers with an Ack, and answers a retransmission from a short memory of
// results without doing the work again.

const (
	ownerCtlRate  = 100.0
	ownerCtlBurst = 100.0
)

type xferKey struct{ kind, id byte }

type xfer struct {
	count byte
	parts [][]byte
	got   int
	size  int
}

// ownerCtl is the control state of one owner session.
type ownerCtl struct {
	mu    sync.Mutex
	done  map[uint16]byte
	order []uint16
	xfers map[xferKey]*xfer
}

func (sc *sess) ownerCtl() *ownerCtl {
	if oc := sc.oc.Load(); oc != nil {
		return oc
	}
	oc := &ownerCtl{done: map[uint16]byte{}, xfers: map[xferKey]*xfer{}}
	if sc.oc.CompareAndSwap(nil, oc) {
		return oc
	}
	return sc.oc.Load()
}

func (oc *ownerCtl) cached(seq uint16) (byte, bool) {
	oc.mu.Lock()
	defer oc.mu.Unlock()
	c, ok := oc.done[seq]
	return c, ok
}

func (oc *ownerCtl) remember(seq uint16, code byte) {
	oc.mu.Lock()
	defer oc.mu.Unlock()
	if _, ok := oc.done[seq]; !ok {
		if len(oc.order) >= ctlRememberSeqs {
			delete(oc.done, oc.order[0])
			oc.order = append(oc.order[:0], oc.order[1:]...)
		}
		oc.order = append(oc.order, seq)
	}
	oc.done[seq] = code
}

func (s *Server) sendAck(sc *sess, seq uint16, code byte) {
	var b [relaywire.AckLen]byte
	s.sendPayload(sc, relaywire.AppendAck(b[:0], relaywire.Ack{Seq: seq, Code: code}))
}

// ctlQueueLen bounds the owner messages and claims that wait for the worker.
const ctlQueueLen = 64

// ctlMsg is an owner message or a claim that waits for the worker.
type ctlMsg struct {
	sc *sess
	pl []byte // a copy: the reader's buffer is used again at once
	// target is the key of the person a Kick, ServerMute, StopShare or StopMusic
	// named when it arrived (zero: nobody had that user ID).
	target [32]byte
}

// ctlTarget returns the user ID an owner message names, if it is about a person
// in the room.
func ctlTarget(pl []byte) (uid uint8, ok bool) {
	switch pl[0] {
	case relaywire.MsgKick, relaywire.MsgStopShare, relaywire.MsgStopMusic:
		m, err := relaywire.ParseUserCmd(pl[0], pl)
		return m.UID, err == nil
	case relaywire.MsgServerMute:
		m, err := relaywire.ParseServerMute(pl)
		return m.UID, err == nil
	}
	return 0, false
}

// relayOwnerMsg takes one owner message (types 0x20 to 0x29) off the wire. It
// makes only the cheap checks: what a message asks for can need the disk, and
// the goroutine that reads the voice must never wait for that, so the work goes
// to relayWorker.
func (r *reader) relayOwnerMsg(sc *sess, pl []byte, now int64) {
	s := r.s
	if pl[0] == relaywire.MsgClaim {
		if sc.mode != proto.ModeClaim || !sc.claiml.allowAt(now, 5, 5) {
			return
		}
		if st := sc.state.Load(); st != stClaim && st != stAdmitted {
			return
		}
	} else if !s.ownerSession(sc) || !sc.ctll.allowAt(now, ownerCtlRate, ownerCtlBurst) {
		// Everything else: only the owner's admitted session, otherwise silence.
		return
	}
	m := ctlMsg{sc: sc, pl: bytes.Clone(pl)}
	if uid, ok := ctlTarget(pl); ok {
		m.target, _ = s.UserKey(uid)
	}
	select {
	case s.rel.ctlQ <- m:
	default: // the disk is far behind: the client repeats what is not answered
	}
}

// ownerSession reports whether sc is the owner's session and still in the room.
func (s *Server) ownerSession(sc *sess) bool {
	return sc.state.Load() == stAdmitted && s.ownerKeyIs(sc.key)
}

// relayWorker does what the owner's messages and claims ask, one at a time in
// the order they arrived, and writes what the maintenance goroutine saw change.
// Messages that still wait when the server stops are dropped.
func (s *Server) relayWorker() {
	rel := s.rel
	for {
		select {
		case <-s.done:
			return
		case m := <-rel.ctlQ:
			rel.lockWrites()
			if !s.stopped.Load() {
				s.relayRun(m)
			}
			rel.unlockWrites()
		case <-rel.flushQ:
			rel.lockWrites()
			s.relayFlush()
			rel.unlockWrites()
		}
	}
}

// relayRun acts on one queued message. The caller holds the write lock, which a
// reset takes too, so the owner cannot be forgotten between the checks here and
// what follows them. The session is checked again because it can have been
// removed or replaced while the message waited.
func (s *Server) relayRun(m ctlMsg) {
	sc, pl := m.sc, m.pl
	if pl[0] == relaywire.MsgClaim {
		switch sc.state.Load() {
		case stClaim:
			s.relayClaim(sc, pl)
		case stAdmitted:
			s.reAckClaim(sc, pl)
		}
		return
	}
	// The owner's session in the room, or the manage session, which may decide
	// and push documents and nothing else.
	if !s.ownerSession(sc) && !(s.managing(sc) && (pl[0] == relaywire.MsgDecide || pl[0] == relaywire.MsgPushDoc)) {
		return
	}
	seq, ok := relaywire.OwnerSeq(pl)
	if !ok {
		return
	}
	oc := sc.ownerCtl()
	if code, ok := oc.cached(seq); ok {
		s.sendAck(sc, seq, code)
		return
	}
	var code byte
	if uid, ok := ctlTarget(pl); ok && !s.uidIs(uid, m.target) {
		// The person left while the message waited, and somebody else may have
		// the user ID by now: they must not be kicked and banned for it.
		code = relaywire.AckNotFound
	} else {
		code = s.relayDispatch(oc, pl)
	}
	if code != 0xFF { // 0xFF: malformed, not remembered
		oc.remember(seq, code)
	} else {
		code = relaywire.AckRejected
	}
	s.sendAck(sc, seq, code)
}

func errCode(err error) byte {
	switch {
	case err == nil:
		return relaywire.AckOK
	case errors.Is(err, ErrNotFound):
		return relaywire.AckNotFound
	case errors.Is(err, ErrRoomFull):
		return relaywire.AckFull
	case errors.Is(err, ErrNotPersisted):
		return relaywire.AckOK // done for this run; the saved list is not used by relays
	default:
		return relaywire.AckRejected
	}
}

func (s *Server) relayDispatch(oc *ownerCtl, pl []byte) byte {
	switch pl[0] {
	case relaywire.MsgRegisterInvite:
		m, err := relaywire.ParseRegisterInvite(pl)
		if err != nil {
			return 0xFF
		}
		return s.relayRegisterInvite(m)
	case relaywire.MsgRevokeInvite:
		m, err := relaywire.ParseRevokeInvite(pl)
		if err != nil {
			return 0xFF
		}
		return s.relayRevokeInvite(m.ID)
	case relaywire.MsgDecide:
		m, err := relaywire.ParseDecide(pl)
		if err != nil {
			return 0xFF
		}
		return s.relayDecide(m)
	case relaywire.MsgPushDoc:
		m, err := relaywire.ParsePushDoc(pl)
		if err != nil {
			return 0xFF
		}
		return s.relayPushDoc(oc, m)
	case relaywire.MsgKick, relaywire.MsgStopShare, relaywire.MsgStopMusic:
		m, err := relaywire.ParseUserCmd(pl[0], pl)
		if err != nil {
			return 0xFF
		}
		if s.uidIsOwner(m.UID) {
			return relaywire.AckRejected
		}
		switch pl[0] {
		case relaywire.MsgKick:
			err = s.Kick(m.UID)
		case relaywire.MsgStopShare:
			err = s.StopShare(m.UID)
		default:
			err = s.StopMusic(m.UID)
		}
		s.rel.dirty.Store(true)
		return errCode(err)
	case relaywire.MsgServerMute:
		m, err := relaywire.ParseServerMute(pl)
		if err != nil {
			return 0xFF
		}
		if s.uidIsOwner(m.UID) {
			return relaywire.AckRejected
		}
		return errCode(s.SetServerMuted(m.UID, m.On))
	case relaywire.MsgSync:
		if _, err := relaywire.ParseSync(pl); err != nil {
			return 0xFF
		}
		s.rel.dirty.Store(true)
		s.kickMaintenance()
		return relaywire.AckOK
	}
	return 0xFF
}

// uidIs reports whether the person with this user ID is the one with key.
func (s *Server) uidIs(uid uint8, key [32]byte) bool {
	k, ok := s.UserKey(uid)
	return ok && k == key
}

func (s *Server) uidIsOwner(uid uint8) bool {
	k, ok := s.UserKey(uid)
	return ok && s.ownerKeyIs(k)
}

// ------------------------------------------------------------------ claim

// reAckClaim answers a claim that arrives again on the session that won it: the
// client sends the claim until it is acknowledged, and its first ack may have
// been lost. It answers only the owner's own session, and only for the claim
// that made this owner; it changes nothing.
func (s *Server) reAckClaim(sc *sess, pl []byte) {
	c, err := relaywire.ParseClaim(pl)
	if err != nil || !s.ownerKeyIs(sc.key) {
		return
	}
	s.mu.RLock()
	o := s.rel.owner
	same := o != nil && o.X25519 == sc.key && o.Ed25519 == c.Ed25519 && o.Room == c.Room
	s.mu.RUnlock()
	if same {
		s.sendAck(sc, c.Seq, relaywire.AckOK)
	}
}

// relayClaim completes a claim: the claimer proves its signing key and room ID,
// the relay stores them as the owner (before it commits to memory), forgets the
// claim code, and the claim session becomes the owner's session.
func (s *Server) relayClaim(sc *sess, pl []byte) {
	rel := s.rel
	c, err := relaywire.ParseClaim(pl)
	if err != nil {
		return
	}
	if !rel.cfg.Crypto.VerifyBinding(sc.key, c.Ed25519, c.Binding[:]) {
		s.sendAck(sc, c.Seq, relaywire.AckRejected)
		return
	}
	now := time.Now()
	s.mu.RLock()
	valid := rel.owner == nil && rel.claim != nil && now.Before(rel.claim.Expires) &&
		subtle.ConstantTimeCompare(rel.claim.ProofHash[:], sc.claimTag[:]) == 1 &&
		sc.state.Load() == stClaim
	s.mu.RUnlock()
	if !valid {
		return // a second use, an expired code or a claim after reset: silence
	}
	rec := OwnerRecord{X25519: sc.key, Ed25519: c.Ed25519, Room: c.Room, Claimed: now.UTC()}
	if err := rel.store.SaveOwner(rec); err != nil {
		s.log.Error("claim: saving the owner failed", "err", err)
		s.sendAck(sc, c.Seq, relaywire.AckUnavailable)
		return
	}
	if err := rel.store.SaveClaim(nil); err != nil {
		// The owner is saved; a stale claim file is ignored while an owner exists
		// and removed at the next start.
		s.log.Warn("claim: removing the claim code failed", "err", err)
	}
	s.mu.Lock()
	docs, err := rel.cfg.Crypto.NewDocs(rec, nil, nil)
	if err != nil {
		s.mu.Unlock()
		s.sendAck(sc, c.Seq, relaywire.AckRejected)
		return
	}
	rel.owner, rel.claim, rel.docs = &rec, nil, docs
	rel.regSigned, rel.rulesSigned = nil, nil
	rel.regVersion, rel.rulesVersion = 0, 0
	rel.regFlags = map[[32]byte]uint16{}
	s.setHostKey(sc.key)
	// The owner is on disk, so memory takes it even if the claimer left while it
	// was written; only a claimer that is still here is let into the room.
	here := sc.state.Load() == stClaim
	if here {
		old := s.byKey[sc.key]
		if old != nil && old != sc {
			s.removeLocked(old)
		}
		s.byKey[sc.key] = sc
		s.admitLocked(sc)
	}
	s.mu.Unlock()
	if here {
		s.sendStatus(sc, proto.StatusAdmitted)
		s.sendAck(sc, c.Seq, relaywire.AckOK)
	}
	s.log.Info("relay claimed: owner set")
	s.notify()
	s.kickMaintenance()
}

// -------------------------------------------------------------- invites

func (s *Server) relayRegisterInvite(m relaywire.RegisterInvite) byte {
	rel := s.rel
	_, err := s.invites.Register(m.Secret, time.Duration(m.TTLSeconds)*time.Second, int(m.Uses), rel.cfg.MaxInvites)
	switch {
	case errors.Is(err, invite.ErrExists):
		return relaywire.AckOK
	case errors.Is(err, invite.ErrTooMany):
		return relaywire.AckFull
	case err != nil:
		return relaywire.AckRejected
	}
	rel.invDirty.Store(true)
	if !s.relayFlushInvites() {
		s.invites.Revoke(m.ID)
		return relaywire.AckUnavailable
	}
	s.notify()
	return relaywire.AckOK
}

func (s *Server) relayRevokeInvite(id [8]byte) byte {
	rel := s.rel
	if !s.invites.Revoke(id) {
		return relaywire.AckNotFound
	}
	rel.invDirty.Store(true)
	s.relayFlushInvites()
	// People already waiting on the invite lose their place.
	s.mu.Lock()
	var gone []*sess
	for _, pe := range s.pending {
		if pe.sess.inviteID == id && pe.sess.mode == proto.ModeInvite {
			gone = append(gone, pe.sess)
		}
	}
	s.mu.Unlock()
	for _, sc := range gone {
		s.sendBye(sc, proto.ByeDenied)
	}
	s.mu.Lock()
	for _, sc := range gone {
		s.removeLocked(sc)
	}
	s.mu.Unlock()
	s.notify()
	return relaywire.AckOK
}

// -------------------------------------------------------------- decisions

func (s *Server) relayDecide(m relaywire.Decide) byte {
	rel := s.rel
	defer rel.invDirty.Store(true) // an invite use may have been spent
	if m.Decision == relaywire.DecideDeny {
		return errCode(s.Deny(m.WaitID))
	}
	s.mu.Lock()
	pe := s.pendingByIDLocked(m.WaitID)
	if pe == nil || pe.sess.state.Load() != stWaiting {
		s.mu.Unlock()
		return relaywire.AckNotFound
	}
	sc := pe.sess
	if !s.ownerReachableLocked() {
		s.mu.Unlock()
		return relaywire.AckRejected
	}
	if len(*s.room.Load()) >= s.capLocked() {
		s.mu.Unlock()
		return relaywire.AckFull
	}
	if m.Decision == relaywire.DecideOnce {
		p, err := rel.docs.VerifyPass(m.Pass)
		_, ended := rel.ended[p.ID]
		ended = ended || p.Issue < rel.minPass
		switch {
		case err != nil || p.GuestX25519 != sc.key || ended:
			s.mu.Unlock()
			return relaywire.AckRejected
		case len(rel.passes) >= MaxGuestPasses && rel.passes[sc.key] == nil:
			s.mu.Unlock()
			return relaywire.AckFull
		}
		if old := rel.passes[sc.key]; old != nil && old.id != p.ID {
			rel.markEndedLocked(old.id)
		}
		rel.passes[sc.key] = &passEntry{id: p.ID, issue: p.Issue, signed: bytes.Clone(m.Pass)}
		rel.passDirty.Store(true)
	}
	if m.Decision == relaywire.DecideRemember {
		rel.provisional[sc.key] = struct{}{}
	}
	if sc.reserved {
		sc.reserved = false
		_ = s.invites.Consume(sc.inviteID, sc.key)
	}
	delete(s.pending, sc.key)
	s.admitLocked(sc)
	s.mu.Unlock()
	s.sendStatus(sc, proto.StatusAdmitted)
	s.relayFlush()
	s.notify()
	s.kickMaintenance()
	return relaywire.AckOK
}

// -------------------------------------------------------------- documents

func (s *Server) relayPushDoc(oc *ownerCtl, m relaywire.PushDoc) byte {
	oc.mu.Lock()
	k := xferKey{m.Kind, m.Xfer}
	x := oc.xfers[k]
	if x != nil && x.count != m.Count {
		delete(oc.xfers, k) // a restarted transfer replaces the old one
		x = nil
	}
	if x == nil {
		// A new transfer of a kind replaces an unfinished one of the same kind: the
		// owner sends one document of a kind at a time, so what is left of an earlier
		// one (a crash, a lost chunk) must not keep a slot.
		for other := range oc.xfers {
			if other.kind == m.Kind {
				delete(oc.xfers, other)
			}
		}
		if len(oc.xfers) >= maxRelayXfers {
			oc.mu.Unlock()
			return relaywire.AckFull
		}
		x = &xfer{count: m.Count, parts: make([][]byte, m.Count)}
		oc.xfers[k] = x
	}
	if x.parts[m.Index] == nil {
		x.size += len(m.Chunk)
		if x.size > relaywire.MaxChunk*relaywire.MaxChunks {
			delete(oc.xfers, k)
			oc.mu.Unlock()
			return relaywire.AckRejected
		}
		x.parts[m.Index] = m.Chunk
		x.got++
	}
	if x.got < int(x.count) {
		oc.mu.Unlock()
		return relaywire.AckMore
	}
	doc := make([]byte, 0, x.size)
	for _, p := range x.parts {
		doc = append(doc, p...)
	}
	delete(oc.xfers, k)
	oc.mu.Unlock()
	switch m.Kind {
	case relaywire.DocRegistry:
		return s.relayApplyRegistry(doc)
	default:
		return s.relayApplyRules(doc)
	}
}

func (s *Server) relayApplyRegistry(doc []byte) byte {
	rel := s.rel
	s.mu.RLock()
	docs, cur, curVer := rel.docs, rel.regSigned, rel.regVersion
	s.mu.RUnlock()
	if docs == nil {
		return relaywire.AckRejected
	}
	reg, err := docs.CheckRegistry(doc)
	if err != nil {
		if curVer > 0 && bytes.Equal(doc, cur) {
			return relaywire.AckOK // a retransmission of what is held
		}
		return relaywire.AckRejected // bad signature, other room, or not newer: no rollback
	}
	if err := rel.store.SaveRegistry(doc); err != nil {
		s.log.Error("saving the registry failed", "err", err)
		return relaywire.AckUnavailable
	}
	if err := docs.CommitRegistry(doc); err != nil {
		return relaywire.AckRejected
	}
	s.mu.Lock()
	rel.regSigned = bytes.Clone(doc)
	rel.applyRegistryLocked(reg)
	// Passes below the registry's minimum are dead for good (the owner no longer
	// lists them one by one).
	for k, pe := range rel.passes {
		if pe.issue < rel.minPass {
			s.dropAdmissionLocked(k)
		}
	}
	// Passes the owner ended are ended here too, and the guests that hold them
	// are sent away (below: they are not approved any more).
	for _, id := range reg.Ended {
		for k, pe := range rel.passes {
			if pe.id == id {
				s.dropAdmissionLocked(k)
			}
		}
		rel.markEndedLocked(id)
	}
	rel.passDirty.Store(true)
	// Someone admitted for the run until the registry held them is now admitted
	// by the registry alone (and loses the place when it is removed from it or its
	// switch "can join without me" is off and the owner leaves).
	for k := range s.admittedRun {
		if rel.inRegistryLocked(k) && rel.passes[k] == nil {
			delete(s.admittedRun, k)
			delete(rel.provisional, k)
		}
	}
	var drop []*sess
	for _, sc := range s.sessions {
		if sc.state.Load() == stAdmitted && !s.isHostKey(sc.key) && !s.approvedLocked(sc.key) {
			drop = append(drop, sc)
		}
	}
	s.mu.Unlock()
	// A member the owner removed is disconnected at once (and refused later).
	s.dropAll(drop, proto.ByeKicked)
	s.log.Info("registry accepted", "version", reg.Version, "members", len(reg.Entries))
	s.notify()
	return relaywire.AckOK
}

func (s *Server) relayApplyRules(doc []byte) byte {
	rel := s.rel
	s.mu.RLock()
	docs, cur, curVer := rel.docs, rel.rulesSigned, rel.rulesVersion
	s.mu.RUnlock()
	if docs == nil {
		return relaywire.AckRejected
	}
	r, err := docs.CheckRules(doc)
	if err != nil {
		if curVer > 0 && bytes.Equal(doc, cur) {
			return relaywire.AckOK
		}
		return relaywire.AckRejected
	}
	if err := rel.store.SaveRules(doc); err != nil {
		s.log.Error("saving the rules failed", "err", err)
		return relaywire.AckUnavailable
	}
	if err := docs.CommitRules(doc); err != nil {
		return relaywire.AckRejected
	}
	s.mu.Lock()
	rel.rulesSigned = bytes.Clone(doc)
	rel.rulesVersion = r.Version
	s.mu.Unlock()
	// The relay enforces the rules exactly as the local forwarder does.
	s.SetSharePolicy(SharePolicy(r.Share))
	s.SetMusicPolicy(MusicPolicy(r.Music))
	s.SetShareUploadLimit(int(r.VideoLimitKbps))
	s.SetLocked(r.Locked)
	s.log.Info("rules accepted", "version", r.Version)
	return relaywire.AckOK
}
