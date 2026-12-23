package server

import (
	"crypto/subtle"
	"time"

	"squadvoice/internal/proto"
)

func (s *Server) handshakeWorker() {
	for {
		select {
		case <-s.done:
			return
		case job := <-s.hsQ:
			s.processInit(&job)
		}
	}
}

func (s *Server) writeTo(job *initJob, b []byte) {
	if _, err := job.conn.WriteToUDPAddrPort(b, job.from); err == nil {
		s.meter.Sent(job.from.Addr(), len(b))
	}
}

// approvedLocked reports whether key may join without the waiting room.
func (s *Server) approvedLocked(key [32]byte) bool {
	if s.isHostKey(key) {
		return true
	}
	if _, ok := s.admittedRun[key]; ok {
		return true
	}
	if _, ok := s.revoked[key]; ok {
		return false
	}
	if s.rel != nil {
		return s.rel.registryAllowsLocked(key, s.ownerHereLocked())
	}
	return s.members.Has(key)
}

func (s *Server) isHostKey(key [32]byte) bool {
	hk := s.hostKeyV()
	return hk != ([32]byte{}) && subtle.ConstantTimeCompare(key[:], hk[:]) == 1
}

// processInit runs on the handshake goroutine. Every failure is silent.
func (s *Server) processInit(job *initJob) {
	// Byte-identical retransmit (mac2 aside): replay the cached Response
	// without any curve work.
	s.mu.RLock()
	ik := initKeyOf(&job.d)
	old := s.byInit[ik]
	s.mu.RUnlock()
	if old != nil {
		// Only while the session is unconfirmed: the sender has the Response by the
		// time it sends Data, and an Init seen on the wire (by anyone) must not get
		// the Response of a live session sent again to whoever replays it.
		if !old.confirmed.Load() {
			s.writeTo(job, old.resp)
		}
		return
	}

	r, err := proto.NewResponder(s.cfg.Identity, job.d[:])
	if err != nil {
		return
	}
	key, pl := r.ClientStatic, r.Payload
	if pl.Mode == proto.ModeManage {
		s.processManageInit(job, r, ik)
		return
	}

	s.mu.Lock()
	if _, banned := s.banned[key]; banned {
		s.mu.Unlock()
		return
	}
	approved := s.approvedLocked(key)
	var psk, claimTag [32]byte
	reservedNow, claiming := false, false
	switch pl.Mode {
	case proto.ModeMember:
		if !approved {
			s.mu.Unlock()
			return
		}
	case proto.ModeInvite:
		// A relay needs its owner to approve anyone who comes with an invite: in the
		// room, or on a manage session of it.
		if s.rel != nil && !s.ownerReachableLocked() {
			s.mu.Unlock()
			return
		}
		secret, ok := s.invites.Peek(pl.InviteID)
		if !ok {
			s.mu.Unlock()
			return
		}
		psk = secret
	case proto.ModeClaim:
		// Only a relay with a valid unused claim code answers, and only to a proof
		// of that code.
		if s.rel == nil {
			s.mu.Unlock()
			return
		}
		cpsk, tag, ok := s.rel.claimCheckLocked(pl.Claim, time.Now())
		if !ok {
			s.mu.Unlock()
			return
		}
		psk, claimTag, claiming = cpsk, tag, true
	default:
		s.mu.Unlock()
		return
	}
	// Timestamp check applies only to authorized Inits, which keeps the table
	// bounded by the number of keys that hold a valid invite or membership.
	if st, ok := s.stamps[key]; ok && pl.TimestampMs <= st.ts {
		s.mu.Unlock()
		return
	}

	existing := s.byKey[key]
	var reject byte
	switch {
	case claiming:
	case s.isHostKey(key):
	case s.locked && !s.inRunLocked(key):
		reject = proto.StatusLocked
	case existing == nil && len(*s.room.Load()) >= s.capLocked() && approved:
		reject = proto.StatusFull
	case !approved && s.pending[key] == nil && len(s.pending) >= MaxWaiting:
		reject = proto.StatusFull
	}
	// A person who is turned away (the room is locked, or full) holds a slot until its
	// Init expires. One invite is one place, so it gets one such slot at a time: the
	// holder of an invite cannot fill the table of unconfirmed sessions with fresh
	// keys that are all going to be rejected.
	if reject != 0 && pl.Mode == proto.ModeInvite && s.rejectedByInviteLocked(pl.InviteID, key) {
		s.mu.Unlock()
		return
	}
	if reject == 0 && !approved && !claiming {
		if _, err := s.invites.Reserve(pl.InviteID, key); err != nil {
			s.mu.Unlock()
			return
		}
		reservedNow = true
	}
	release := func() {
		if reservedNow {
			s.invites.Release(pl.InviteID, key)
		}
	}
	// The limit protects the table from people nobody approved. An approved key (the
	// host's, a remembered member, someone allowed once) is bounded by its own
	// single unconfirmed session, so strangers who fill the table cannot keep it
	// out.
	if !approved && s.unconfirmedLocked(key) >= MaxUnconfirmed {
		release()
		s.mu.Unlock()
		return
	}

	sid := s.newSessionIDLocked()
	uid, ok := s.allocUIDLocked(key, existing)
	if !ok {
		s.releaseSessionID(sid)
		release()
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	// Handshake crypto runs without the lock so voice lookups never wait for it.
	// Only this goroutine creates sessions, so sid and uid stay free meanwhile.
	resp, ps, err := r.Respond(psk, sid, uid)
	if err != nil {
		s.releaseSessionID(sid)
		s.mu.Lock()
		release()
		s.mu.Unlock()
		return
	}
	now := time.Now().UnixNano()
	sc := &sess{
		id: sid, uid: uid, key: key, ps: ps, init: ik, resp: resp,
		mode: pl.Mode, inviteID: pl.InviteID, reserved: reservedNow, approved: approved,
		reject: reject, created: now, claimTag: claimTag,
	}
	sc.lastRecv.Store(now)
	sc.loc.Store(&endpoint{addr: job.from, conn: job.conn})
	sc.tok = newToken()

	s.mu.Lock()
	if _, banned := s.banned[key]; banned {
		s.releaseSessionID(sid)
		release()
		s.mu.Unlock()
		return
	}
	s.sessions[sid] = sc
	s.byInit[ik] = sc
	for _, o := range s.sessions {
		if o != sc && o.key == key && !o.confirmed.Load() && o.mode != proto.ModeManage {
			s.removeLocked(o) // at most one unconfirmed session per key (and one to manage)
		}
	}
	s.stampLocked(key, pl.TimestampMs, now)
	s.mu.Unlock()
	if s.rel != nil && s.rel.cfg.LogIPs {
		// Only with --log-ips, and then only the source address: no key, no name.
		s.log.Info("handshake accepted", "from", job.from.Addr().String())
	}

	s.writeTo(job, resp)
}

// newSessionIDLocked picks a random session ID that no session has, neither here
// nor, for a relay with several rooms, in another room.
func (s *Server) newSessionIDLocked() uint32 {
	for {
		sid := randUint32()
		if _, taken := s.sessions[sid]; sid == 0 || taken {
			continue
		}
		if s.rel != nil && s.rel.cfg.SessionIDs != nil && !s.rel.cfg.SessionIDs.Claim(sid) {
			continue
		}
		return sid
	}
}

func (s *Server) releaseSessionID(sid uint32) {
	if s.rel != nil && s.rel.cfg.SessionIDs != nil {
		s.rel.cfg.SessionIDs.Release(sid)
	}
}

// inRunLocked reports whether key was already admitted in this run (host key
// included), the condition for reconnecting while the room is locked.
func (s *Server) inRunLocked(key [32]byte) bool {
	if s.isHostKey(key) {
		return true
	}
	if _, ok := s.admittedRun[key]; ok {
		return true
	}
	// In relay mode a remembered member is not a new person.
	return s.rel != nil && s.rel.inRegistryLocked(key)
}

// unconfirmedLocked counts the unconfirmed sessions of people who are not
// approved, other than key's own: a key's own older unconfirmed session is
// replaced by a newer Init, so it takes no slot.
func (s *Server) unconfirmedLocked(key [32]byte) int {
	n := 0
	for _, sc := range s.sessions {
		if !sc.confirmed.Load() && !sc.approved && sc.key != key {
			n++
		}
	}
	return n
}

// rejectedByInviteLocked reports whether another key already holds an unconfirmed
// session of this invite that is going to be rejected.
func (s *Server) rejectedByInviteLocked(id [8]byte, key [32]byte) bool {
	for _, sc := range s.sessions {
		if !sc.confirmed.Load() && sc.reject != 0 && sc.mode == proto.ModeInvite && sc.inviteID == id && sc.key != key {
			return true
		}
	}
	return false
}

// allocUIDLocked picks a user ID: the same one a reconnecting key already
// has, otherwise the lowest free one.
func (s *Server) allocUIDLocked(key [32]byte, existing *sess) (uint8, bool) {
	if existing != nil {
		return existing.uid, true
	}
	var used [256]bool
	for _, sc := range s.sessions {
		used[sc.uid] = true
	}
	for i := 1; i < 256; i++ {
		if !used[i] {
			return uint8(i), true
		}
	}
	return 0, false
}

func (s *Server) stampLocked(key [32]byte, ts uint64, now int64) {
	if _, ok := s.stamps[key]; !ok && len(s.stamps) >= maxTimestampTable {
		var oldest [32]byte
		var oldestSeen int64 = 1<<63 - 1
		for k, e := range s.stamps {
			if _, live := s.byKey[k]; live {
				continue
			}
			if e.seen < oldestSeen {
				oldest, oldestSeen = k, e.seen
			}
		}
		if oldestSeen == 1<<63-1 {
			return
		}
		delete(s.stamps, oldest)
	}
	s.stamps[key] = tsEntry{ts: ts, seen: now}
}
