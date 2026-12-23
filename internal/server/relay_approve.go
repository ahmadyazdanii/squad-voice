package server

import (
	"bytes"
	"slices"
	"sort"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/relaywire"
)

// Approving people while the owner is not in the room (docs/14, 14.5). The
// owner's manage session of a room stands in for the owner towards the people
// who wait there, and towards nobody else: it has a user ID that no member ever
// sees, waiting people are told that this is the owner, and the pairwise
// messages between it and them are carried as between them and the owner. It
// decides and pushes signed documents exactly as the owner's session does. While
// the owner's ordinary session is in the room, that one is the owner and the
// manage session reaches nobody.

const (
	approveRate  = 100.0
	approveBurst = 100.0
)

// ownerReachableLocked reports whether somebody of the owner's can answer a
// person who waits: the owner in the room, or a manage session. s.mu held.
func (s *Server) ownerReachableLocked() bool {
	return s.ownerHereLocked() || (s.rel != nil && s.rel.manage != nil)
}

// reservedUIDLocked picks the user ID of a manage session: the one the current
// manage session holds, else the highest free one, so that members are given the
// same IDs whether or not there is a manage session.
func (s *Server) reservedUIDLocked() (uint8, bool) {
	if m := s.rel.manage; m != nil {
		return m.uid, true
	}
	var used [256]bool
	for _, sc := range s.sessions {
		used[sc.uid] = true
	}
	for i := 255; i > 0; i-- {
		if !used[i] {
			return uint8(i), true
		}
	}
	return 0, false
}

// statusHostUID is the owner's user ID as a Status with this code names it. Only
// a waiting person is ever told of the manage session.
func (s *Server) statusHostUID(status byte) uint8 {
	uid := s.hostUID()
	if uid != 0 || status != proto.StatusWaiting || s.rel == nil {
		return uid
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if m := s.rel.manage; m != nil {
		return m.uid
	}
	return 0
}

// managePairTargetLocked is the manage session when uid is its user ID and it
// may talk to waiting people now.
func (s *Server) managePairTargetLocked(uid uint8) *sess {
	if s.rel == nil || s.rel.manage == nil || s.rel.manage.uid != uid || s.ownerHereLocked() {
		return nil
	}
	return s.rel.manage
}

// managePair relays a pairwise message of the manage session to a waiting
// person. A member of the room cannot be reached.
func (r *reader) managePair(sc *sess, pl []byte, now int64) {
	to, opaque, err := proto.ParsePairC2S(pl)
	if err != nil || !sc.pairl.allowAt(now, pairRate, pairBurst) {
		return
	}
	s := r.s
	var dst *sess
	s.mu.RLock()
	if s.rel.manage == sc && !s.ownerHereLocked() {
		for _, pe := range s.pending {
			if pe.sess.uid == to && pe.sess.state.Load() == stWaiting {
				dst = pe.sess
				break
			}
		}
	}
	s.mu.RUnlock()
	if dst != nil {
		var buf [2 + proto.MaxPairOpaque]byte
		s.sendPayload(dst, proto.AppendPairS2C(buf[:0], sc.uid, opaque))
	}
}

// manageMay reports whether a manage session may send this owner message: the
// ones that decide about waiting people, the signed documents and the invites.
// Those that act on people in the room are for the owner in the room.
func manageMay(typ byte) bool {
	switch typ {
	case relaywire.MsgDecide, relaywire.MsgPushDoc, relaywire.MsgRegisterInvite, relaywire.MsgRevokeInvite:
		return true
	}
	return false
}

// manageApproval takes the approval messages of a manage session off the wire.
func (r *reader) manageApproval(sc *sess, pl []byte, now int64) {
	s := r.s
	switch pl[0] {
	case proto.MsgPairC2S:
		r.managePair(sc, pl, now)
	case relaywire.MsgListWaiting:
		req, err := relaywire.ParseListWaiting(pl)
		if err != nil || !sc.apprl.allowAt(now, approveRate, approveBurst) {
			return
		}
		s.mu.Lock()
		list := s.waitingListLocked(time.Unix(0, now))
		s.mu.Unlock()
		list.Request = req
		s.sendPayload(sc, relaywire.AppendWaitingList(nil, list))
	default:
		if !manageMay(pl[0]) || !sc.apprl.allowAt(now, approveRate, approveBurst) {
			return
		}
		select {
		case s.rel.ctlQ <- ctlMsg{sc: sc, pl: bytes.Clone(pl)}:
		default: // the disk is far behind: the client repeats what is not answered
		}
	case relaywire.MsgManageClose:
		if len(pl) != 1 {
			return
		}
		s.mu.Lock()
		s.removeLocked(sc)
		s.mu.Unlock()
		s.kickMaintenance() // who waited for it is told now
	}
}

// waitingListLocked is the waiting room as the manage session is told of it. The
// revision goes up when who waits, or whether the owner is here, has changed
// since the last list that was made. s.mu must be held for writing.
func (s *Server) waitingListLocked(now time.Time) relaywire.WaitingList {
	rel := s.rel
	var m relaywire.WaitingList
	for _, pe := range s.pending {
		if pe.sess.state.Load() != stWaiting {
			continue
		}
		age := max(now.UnixNano()-pe.sess.waitSince, 0) / int64(time.Second)
		m.Waiting = append(m.Waiting, relaywire.WaitingEntry{ID: pe.id, UID: pe.sess.uid, Key: pe.sess.key, AgeSec: uint16(min(age, 65535))})
	}
	sort.Slice(m.Waiting, func(i, j int) bool { return m.Waiting[i].ID < m.Waiting[j].ID })
	if len(m.Waiting) > 0 && s.ownerHereLocked() {
		m.Flags = relaywire.WaitingOwnerHere
	}
	same := func(a, b relaywire.WaitingEntry) bool { return a.ID == b.ID && a.UID == b.UID && a.Key == b.Key }
	if m.Flags != rel.waitFlags || !slices.EqualFunc(m.Waiting, rel.waitLast, same) {
		rel.waitRev++
		rel.waitFlags, rel.waitLast = m.Flags, m.Waiting
	}
	m.Revision = rel.waitRev
	return m
}

// approvalsTick runs on the maintenance goroutine. It sends away who waits when
// nobody is left who could answer, and tells the manage session when the waiting
// list changed (once: a lost notice is made up for by ListWaiting).
func (s *Server) approvalsTick(now time.Time) {
	rel := s.rel
	var orphans []*sess
	var notice []byte
	s.mu.Lock()
	m := rel.manage
	switch {
	case m != nil:
		list := s.waitingListLocked(now)
		if rel.toldTo != m {
			// A new session knows of nobody.
			rel.toldTo, rel.toldRev, rel.toldSome = m, list.Revision, false
		}
		if len(list.Waiting) > 0 && !rel.toldSome || list.Revision != rel.toldRev {
			rel.toldRev, rel.toldSome = list.Revision, len(list.Waiting) > 0
			notice = relaywire.AppendWaitingList(nil, list)
		}
	case !s.ownerHereLocked():
		rel.toldTo = nil
		for _, pe := range s.pending {
			if pe.sess.state.Load() == stWaiting {
				orphans = append(orphans, pe.sess)
			}
		}
	}
	s.mu.Unlock()
	if notice != nil {
		s.sendPayload(m, notice)
	}
	if len(orphans) > 0 {
		s.dropAll(orphans, proto.ByeHostClosed)
	}
}
