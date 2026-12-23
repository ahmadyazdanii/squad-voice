package server

import (
	"bytes"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/relaywire"
)

// The manage session (docs/14, 14.5): a session of a relay's owner with the key
// of a room. With the first room's key it creates, deletes and lists rooms; with
// the key of any room it approves the people who wait there (relay_approve.go).
// It is not a member: it is not in byKey, the room or the waiting room, takes no
// place, and does not make the owner present. Its user ID is one that waiting
// people alone are told. Nobody but the owner gets an answer to any of it, so
// nobody else learns that there are rooms to manage.

// RoomManager does what the requests on a manage session ask. Manage is called on
// a goroutine of its own, one request at a time, with no lock of the Server held,
// so it may wait for the disk. owner is the key of the session; req is a manage
// request as it arrived. It returns the answer to send, or nil for none.
type RoomManager interface {
	Manage(owner [32]byte, req []byte) []byte
}

const (
	manageRate  = 20.0
	manageBurst = 20.0
	// manageQueueLen bounds the requests that wait for a slow disk. What does not
	// fit is dropped: the client repeats what is not answered.
	manageQueueLen = 16
)

// processManageInit is processInit for ModeManage. Every failure is silent and
// keeps no state: only the owner's own key is answered.
//
// Its timestamps are kept apart from those of the owner's ordinary sessions: one
// device dials both, and neither Init must look like a replay of the other.
func (s *Server) processManageInit(job *initJob, r *proto.Responder, ik initKey) {
	rel := s.rel
	if rel == nil {
		return
	}
	key, ts := r.ClientStatic, r.Payload.TimestampMs
	s.mu.Lock()
	if !s.ownerKeyIs(key) || ts <= rel.manageStamps[key] {
		s.mu.Unlock()
		return
	}
	uid, ok := s.reservedUIDLocked()
	if !ok {
		s.mu.Unlock()
		return
	}
	sid := s.newSessionIDLocked()
	s.mu.Unlock()
	// The Response names no user ID: the client of a manage session needs none.
	resp, ps, err := r.Respond([32]byte{}, sid, 0)
	if err != nil {
		s.releaseSessionID(sid)
		return
	}
	now := time.Now().UnixNano()
	sc := &sess{id: sid, uid: uid, key: key, ps: ps, init: ik, resp: resp, mode: proto.ModeManage, approved: true, created: now}
	sc.lastRecv.Store(now)
	sc.loc.Store(&endpoint{addr: job.from, conn: job.conn})
	sc.tok = newToken()

	s.mu.Lock()
	if !s.ownerKeyIs(key) { // forgotten meanwhile
		s.releaseSessionID(sid)
		s.mu.Unlock()
		return
	}
	s.sessions[sid] = sc
	s.byInit[ik] = sc
	for _, o := range s.sessions {
		if o != sc && o.mode == proto.ModeManage && !o.confirmed.Load() {
			s.removeLocked(o)
		}
	}
	rel.manageStamps[key] = ts
	s.mu.Unlock()
	s.writeTo(job, resp)
}

// confirmManageLocked makes sc the manage session, in place of an older one.
func (s *Server) confirmManageLocked(sc *sess) bool {
	if s.rel == nil || !s.ownerKeyIs(sc.key) {
		s.removeLocked(sc)
		return false
	}
	if old := s.rel.manage; old != nil {
		s.removeLocked(old)
	}
	s.rel.manage = sc
	sc.state.Store(stManage)
	return true
}

// manageMsg takes a payload of a manage session off the wire. What is neither an
// approval message nor, on the first room, a request to manage rooms is dropped.
// The work of the latter goes to manageWorker.
func (r *reader) manageMsg(sc *sess, pl []byte, now int64) {
	s := r.s
	if sc.state.Load() != stManage {
		return
	}
	if !relaywire.IsManageRequest(pl[0]) {
		r.manageApproval(sc, pl, now)
		return
	}
	// Rooms are managed on the first room, the one that has a manager, alone.
	if s.rel.cfg.Manage == nil || !sc.ctll.allowAt(now, manageRate, manageBurst) {
		return
	}
	select {
	case s.rel.manageQ <- ctlMsg{sc: sc, pl: bytes.Clone(pl)}:
	default:
	}
}

// managing reports whether sc is still the manage session of the owner.
func (s *Server) managing(sc *sess) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rel.manage == sc && s.ownerKeyIs(sc.key)
}

// manageWorker is apart from relayWorker on purpose. relayWorker holds the write
// lock while it works, and a reset, which the RoomManager's side starts while it
// holds its own lock, waits for that write lock: a manager called under the write
// lock would deadlock with it.
func (s *Server) manageWorker() {
	for {
		select {
		case <-s.done:
			return
		case m := <-s.rel.manageQ:
			// A request that waited while its session ended is not done.
			if s.stopped.Load() || !s.managing(m.sc) {
				continue
			}
			if answer := s.rel.cfg.Manage.Manage(m.sc.key, m.pl); answer != nil && s.managing(m.sc) {
				s.sendPayload(m.sc, answer)
			}
		}
	}
}
