package server

import (
	"sort"
	"time"

	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
)

// confirm runs on the first valid Data packet of a session. It reports
// whether the packet should be processed further. Only here can a session
// replace an older one for the same key.
func (s *Server) confirm(sc *sess) bool {
	s.mu.Lock()
	if sc.confirmed.Load() {
		s.mu.Unlock()
		return true
	}
	if sc.state.Load() == stClosed {
		s.mu.Unlock()
		return false
	}
	sc.confirmed.Store(true)
	key := sc.key
	if sc.mode == proto.ModeManage {
		ok := s.confirmManageLocked(sc)
		s.mu.Unlock()
		return ok
	}
	if sc.mode == proto.ModeClaim {
		// A claim session is not part of the room: it may only send the claim.
		if s.rel == nil || sc.reject != 0 {
			s.removeLocked(sc)
			s.mu.Unlock()
			return false
		}
		sc.waitSince = time.Now().UnixNano()
		sc.state.Store(stClaim)
		s.mu.Unlock()
		return true
	}
	// Re-evaluate authorization now: the handshake-time view may be stale
	// (kick or member removal in between). Failures are silent.
	if sc.reject == 0 {
		_, banned := s.banned[key]
		if banned || (!s.approvedLocked(key) && (sc.mode == proto.ModeMember || !sc.reserved)) {
			s.removeLocked(sc)
			s.mu.Unlock()
			return false
		}
	}
	old := s.byKey[key]
	var keepID uint32
	if old != nil && old != sc {
		if pe := s.pending[key]; pe != nil && pe.sess == old {
			keepID = pe.id
		}
		s.removeLocked(old)
	}
	approved := s.approvedLocked(key)
	reject := sc.reject
	if reject == 0 && s.locked && !s.inRunLocked(key) {
		reject = proto.StatusLocked // locked after the handshake
	}
	if reject == 0 && approved && old == nil && len(*s.room.Load()) >= s.capLocked() && !s.isHostKey(key) {
		reject = proto.StatusFull
	}
	if reject == 0 && !approved && keepID == 0 && s.pending[key] == nil && len(s.pending) >= MaxWaiting {
		reject = proto.StatusFull
	}
	if reject != 0 {
		s.mu.Unlock()
		for i := 0; i < 3; i++ {
			s.sendStatus(sc, reject)
		}
		s.mu.Lock()
		s.removeLocked(sc)
		s.mu.Unlock()
		return false
	}
	s.byKey[key] = sc
	var status byte
	if approved {
		s.admitLocked(sc)
		status = proto.StatusAdmitted
	} else {
		id := keepID
		if id == 0 {
			s.nextPendID++
			id = s.nextPendID
		}
		s.pending[key] = &pendingEntry{id: id, sess: sc}
		sc.waitSince = time.Now().UnixNano()
		sc.state.Store(stWaiting)
		status = proto.StatusWaiting
	}
	s.mu.Unlock()
	s.sendStatus(sc, status)
	s.notify()
	s.kickMaintenance()
	return true
}

// admitLocked moves sc into the room.
func (s *Server) admitLocked(sc *sess) {
	if s.rel == nil || s.rel.keepsAdmissionLocked(sc.key) {
		// In relay mode only "allow once" (a guest pass) and a person allowed a
		// moment ago (the owner's registry may not hold them yet) are admitted "for
		// this run"; a remembered member is admitted by the registry alone, so that
		// removing them from it ends their right to be here.
		s.admittedRun[sc.key] = struct{}{}
	}
	delete(s.revoked, sc.key) // an explicit admission lifts a failed removal
	delete(s.departed, sc.key)
	_, muted := s.mutedKeys[sc.key]
	sc.srvMuted.Store(muted)
	sc.state.Store(stAdmitted)
	s.rebuildRoomLocked()
	s.qosNotify(sc)
}

func (s *Server) rebuildRoomLocked() {
	list := make([]*sess, 0, MaxUsers)
	for _, sc := range s.sessions {
		if sc.state.Load() == stAdmitted {
			list = append(list, sc)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].uid < list[j].uid })
	s.room.Store(&list)
}

// removeLocked deletes a session and everything that refers to it.
func (s *Server) removeLocked(sc *sess) {
	prev := sc.state.Swap(stClosed)
	if prev == stClosed {
		return
	}
	delete(s.sessions, sc.id)
	s.releaseSessionID(sc.id)
	delete(s.byInit, sc.init)
	if s.rel != nil && s.rel.manage == sc {
		s.rel.manage = nil
	}
	if s.byKey[sc.key] == sc {
		delete(s.byKey, sc.key)
	}
	if pe := s.pending[sc.key]; pe != nil && pe.sess == sc {
		delete(s.pending, sc.key)
	}
	if sc.reserved {
		sc.reserved = false
		shared := false
		for _, o := range s.sessions {
			if o.key == sc.key && o.reserved && o.inviteID == sc.inviteID {
				shared = true
				break
			}
		}
		if !shared {
			s.invites.Release(sc.inviteID, sc.key)
		}
	}
	if prev == stAdmitted {
		s.dropSession(sc) // while sc is still in the room list
		s.rebuildRoomLocked()
		s.qosNotify(sc)
	}
}

// leave handles a client Bye. A leave ends an "allow once" admission: coming
// back needs a new invite and a new approval. A leave for an update restart
// (ByeRestart) is like a network loss: the person may come back within the
// reconnect window.
func (s *Server) leave(sc *sess, reason byte) {
	s.mu.Lock()
	wasAdmitted := sc.state.Load() == stAdmitted
	s.removeLocked(sc)
	if wasAdmitted && !s.isHostKey(sc.key) {
		if reason == proto.ByeRestart {
			s.departed[sc.key] = time.Now()
		} else {
			s.dropAdmissionLocked(sc.key)
			delete(s.departed, sc.key)
		}
	}
	s.mu.Unlock()
	s.notify()
	s.kickMaintenance()
}

// PendingInfo describes a client in the waiting room. The forwarder knows only
// the transport key: Name, SafetyCode and DuplicateName are not known to it and
// stay empty; the app fills them in from the member's join request, which
// reaches the host over the member's pairwise channel.
type PendingInfo struct {
	ID            uint32
	Name          string
	Key           [32]byte
	Fingerprint   string
	SafetyCode    string
	DuplicateName bool // another user or waiting client has the same name
	Since         time.Time
}

// Pending lists clients waiting for a decision, oldest first.
func (s *Server) Pending() []PendingInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]PendingInfo, 0, len(s.pending))
	for _, pe := range s.pending {
		sc := pe.sess
		out = append(out, PendingInfo{
			ID: pe.id, Key: sc.key, Fingerprint: proto.Fingerprint(sc.key),
			Since: time.Unix(0, sc.waitSince),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Server) pendingByIDLocked(id uint32) *pendingEntry {
	for _, pe := range s.pending {
		if pe.id == id {
			return pe
		}
	}
	return nil
}

// Allow admits a waiting client. With remember it is stored in members.json;
// otherwise it is admitted until the server stops.
func (s *Server) Allow(id uint32, remember bool) error {
	s.mu.Lock()
	pe := s.pendingByIDLocked(id)
	if pe == nil {
		s.mu.Unlock()
		return ErrNotFound
	}
	sc := pe.sess
	if len(*s.room.Load()) >= s.capLocked() {
		s.mu.Unlock()
		return ErrRoomFull
	}
	wasMember := s.members.Has(sc.key)
	s.mu.Unlock()

	added := false
	if remember && !wasMember {
		// Disk I/O happens outside s.mu so voice forwarding never waits on it.
		if err := s.members.Add(sc.key, "", s.cfg.Clock()); err != nil {
			return err
		}
		added = true
	}

	s.mu.Lock()
	if cur := s.pending[sc.key]; cur != pe || pe.sess != sc || sc.state.Load() != stWaiting {
		s.mu.Unlock()
		if added {
			_, _ = s.members.Remove(sc.key) // the client vanished meanwhile: undo
		}
		return ErrNotFound
	}
	if len(*s.room.Load()) >= s.capLocked() {
		s.mu.Unlock()
		if added {
			_, _ = s.members.Remove(sc.key)
		}
		return ErrRoomFull
	}
	if sc.reserved {
		sc.reserved = false
		_ = s.invites.Consume(sc.inviteID, sc.key)
	}
	delete(s.pending, sc.key)
	s.admitLocked(sc)
	s.mu.Unlock()
	s.sendStatus(sc, proto.StatusAdmitted)
	s.notify()
	s.kickMaintenance()
	return nil
}

// Deny rejects a waiting client. The invite use it held is spent.
func (s *Server) Deny(id uint32) error {
	s.mu.Lock()
	pe := s.pendingByIDLocked(id)
	if pe == nil {
		s.mu.Unlock()
		return ErrNotFound
	}
	sc := pe.sess
	if sc.reserved {
		sc.reserved = false
		_ = s.invites.Consume(sc.inviteID, sc.key)
	}
	s.mu.Unlock()
	s.sendBye(sc, proto.ByeDenied)
	s.mu.Lock()
	s.removeLocked(sc)
	s.mu.Unlock()
	s.notify()
	return nil
}

// disconnectKeyLocked removes every session of key and returns them so the
// caller can notify the clients after unlocking.
func (s *Server) disconnectKeyLocked(key [32]byte) []*sess {
	var gone []*sess
	for _, sc := range s.sessions {
		if sc.key == key {
			gone = append(gone, sc)
		}
	}
	return gone
}

func (s *Server) dropAll(list []*sess, reason byte) {
	for _, sc := range list {
		if sc.confirmed.Load() {
			s.sendBye(sc, reason)
		}
	}
	s.mu.Lock()
	for _, sc := range list {
		s.removeLocked(sc)
	}
	s.mu.Unlock()
	s.notify()
	s.kickMaintenance()
}

// Kick disconnects a user and bans their key until the server restarts. A
// remembered device is forgotten.
func (s *Server) Kick(userID uint8) error {
	s.mu.Lock()
	var target *sess
	for _, rc := range *s.room.Load() {
		if rc.uid == userID {
			target = rc
			break
		}
	}
	if target == nil {
		s.mu.Unlock()
		return ErrNotFound
	}
	if s.isHostKey(target.key) {
		s.mu.Unlock()
		return ErrIsHost
	}
	key := target.key
	s.banned[key] = struct{}{} // ban first: every later check sees it
	s.dropAdmissionLocked(key)
	list := s.disconnectKeyLocked(key)
	s.mu.Unlock()
	_, err := s.members.Remove(key) // disk I/O outside the lock
	s.dropAll(list, proto.ByeKicked)
	if err != nil {
		// Disconnected and banned for this run regardless, but the saved
		// list still has the key and it would be a member again after a restart.
		return ErrNotPersisted
	}
	return nil
}

// RemoveMember forgets a remembered device and disconnects it. It is not
// banned: a fresh invite lets it join again.
func (s *Server) RemoveMember(key [32]byte) error {
	if s.isHostKey(key) {
		return ErrIsHost
	}
	// Unapprove for this run first, so a failed disk write cannot leave a
	// window (or a lasting state) in which the key is still approved.
	s.mu.Lock()
	s.revoked[key] = struct{}{}
	delete(s.admittedRun, key)
	s.mu.Unlock()
	_, err := s.members.Remove(key)
	s.mu.Lock()
	delete(s.admittedRun, key) // anything admitted during the write
	if err == nil {
		delete(s.revoked, key)
	}
	list := s.disconnectKeyLocked(key)
	s.mu.Unlock()
	s.dropAll(list, proto.ByeKicked)
	if err != nil {
		return ErrNotPersisted
	}
	return nil
}

// SetServerMuted mutes or unmutes a user for everyone. The mute is kept by
// key for the whole server run, so reconnecting does not lift it.
func (s *Server) SetServerMuted(userID uint8, muted bool) error {
	s.mu.Lock()
	for _, rc := range *s.room.Load() {
		if rc.uid == userID {
			if muted {
				s.mutedKeys[rc.key] = struct{}{}
			} else {
				delete(s.mutedKeys, rc.key)
			}
			rc.srvMuted.Store(muted)
			for _, o := range s.sessions {
				if o.key == rc.key {
					o.srvMuted.Store(muted)
					if muted {
						s.stopShareOf(o)
						s.stopMusicOf(o)
					}
				}
			}
			s.mu.Unlock()
			s.notify()
			s.kickMaintenance()
			return nil
		}
	}
	s.mu.Unlock()
	return ErrNotFound
}

// SetLocked locks or unlocks the room. While locked only clients already
// admitted in this run may reconnect.
func (s *Server) SetLocked(locked bool) {
	s.mu.Lock()
	s.locked = locked
	s.mu.Unlock()
	s.notify()
}

// Locked reports the lock state.
func (s *Server) Locked() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.locked
}

// User is a connected, admitted user.
type User struct {
	ID          uint8
	Key         [32]byte
	Fingerprint string
	Host        bool
	Muted       bool
	Deafened    bool
	ServerMuted bool
	PingMs      int
	LossPct     int

	// Screen sharing: whether the user shares (paused or not), watches a
	// share, and the size, frame rate and watcher count of their share.
	Sharing     bool
	SharePaused bool
	// ShareAudio: the share carries sound.
	ShareAudio   bool
	Watching     bool
	ShareWidth   int
	ShareHeight  int
	ShareFPS     int
	ShareViewers int
}

// Users lists the admitted users.
func (s *Server) Users() []User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	room := *s.room.Load()
	now := time.Now()
	out := make([]User, 0, len(room))
	for _, sc := range room {
		u := User{
			ID: sc.uid, Key: sc.key, Fingerprint: proto.Fingerprint(sc.key),
			Host: s.isHostKey(sc.key), Muted: sc.muted.Load(), Deafened: sc.deaf.Load(),
			ServerMuted: sc.srvMuted.Load(), PingMs: int(sc.rttMs.Load()), LossPct: sc.linkLoss(now),
		}
		s.shareInfo(&u, sc, now.UnixNano())
		out = append(out, u)
	}
	return out
}

// MemberInfo is a remembered device.
type MemberInfo struct {
	Key         [32]byte
	Fingerprint string
	Name        string
	Added       time.Time
	Online      bool
	// CanJoinWithoutOwner: the member may join a relay room while the owner is
	// away (the registry flag; on by default).
	CanJoinWithoutOwner bool
}

// Members lists remembered devices.
func (s *Server) Members() []MemberInfo {
	list := s.members.List()
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]MemberInfo, 0, len(list))
	for _, m := range list {
		_, on := s.byKey[m.Key]
		out = append(out, MemberInfo{Key: m.Key, Fingerprint: proto.Fingerprint(m.Key), Name: m.Name, Added: m.Added, Online: on, CanJoinWithoutOwner: !m.NeedsOwner})
	}
	return out
}

// CreateInvite makes an invite for the current candidate addresses and
// returns its text code.
func (s *Server) CreateInvite(o invite.Options) (string, invite.Info, error) {
	cands := s.Status().Candidates
	if len(cands) == 0 {
		return "", invite.Info{}, ErrNoAddress
	}
	hostDev := s.cfg.HostDevice
	if hostDev == ([32]byte{}) {
		hostDev = s.cfg.Identity.Public
	}
	base := invite.Invite{Mode: invite.ModeLocal, HostKey: s.cfg.Identity.Public, HostDevice: hostDev, Room: s.cfg.Room}
	copy(base.HostSign[:], s.cfg.HostSign)
	code, info, err := s.invites.Create(base, cands, o)
	if err == nil {
		s.notify()
	}
	return code, info, err
}

// Invites lists active invites.
func (s *Server) Invites() []invite.Info { return s.invites.List() }

// InviteCode returns the text of an active invite (for copying).
func (s *Server) InviteCode(id [8]byte) (string, bool) { return s.invites.Code(id) }

// RevokeInvite deletes an invite.
func (s *Server) RevokeInvite(id [8]byte) bool {
	ok := s.invites.Revoke(id)
	if ok {
		s.notify()
	}
	return ok
}
