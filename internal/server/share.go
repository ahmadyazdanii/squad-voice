package server

import (
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/proto"
)

// SharePolicy says who may start a screen share.
type SharePolicy uint8

// Share policies. The zero value, SharePolicyEveryone, is the default.
const (
	SharePolicyEveryone SharePolicy = iota
	SharePolicyHostOnly
	SharePolicyNobody
)

func (p SharePolicy) String() string {
	switch p {
	case SharePolicyHostOnly:
		return "host"
	case SharePolicyNobody:
		return "nobody"
	}
	return "everyone"
}

// Screen sharing limits.
const (
	// MaxSharers is how many users may share at the same time.
	MaxSharers = 2
	// shareExpiry and watchExpiry are how long a share (watch) lives without
	// being refreshed by its owner.
	shareExpiry = 3 * time.Second
	watchExpiry = 3 * time.Second
)

// shareHub is the screen-sharing state of a server. Lock order is
// Server.mu, then shareHub.mu, then videoPacer.mu; nothing sends on the
// network while holding any of them.
type shareHub struct {
	mu      sync.Mutex
	policy  SharePolicy
	limit   int // aggregate upload cap in kbps, 0 = none
	streams atomic.Int32
}

// SetSharePolicy changes who may share. Sharers who are no longer allowed are
// stopped at once (not sticky: they may share again if the policy allows).
func (s *Server) SetSharePolicy(p SharePolicy) {
	if p > SharePolicyNobody {
		p = SharePolicyEveryone
	}
	s.sh.mu.Lock()
	s.sh.policy = p
	for _, sc := range *s.room.Load() {
		if sc.sh != nil && !s.policyAllowsLocked(sc) {
			s.stopShareLocked(sc)
		}
	}
	s.sh.mu.Unlock()
	s.shareChanged(true)
}

// SharePolicy returns the current policy.
func (s *Server) SharePolicy() SharePolicy {
	s.sh.mu.Lock()
	defer s.sh.mu.Unlock()
	return s.sh.policy
}

// SetShareUploadLimit caps the aggregate bitrate of all relayed video, in
// kbps (0: no cap). The sharers are told their share of it as a budget.
func (s *Server) SetShareUploadLimit(kbps int) {
	kbps = max(kbps, 0)
	s.sh.mu.Lock()
	s.sh.limit = kbps
	s.sh.mu.Unlock()
	if s.vp != nil {
		s.vp.limitBps.Store(int64(kbps) * 125)
	}
	s.notify()
}

// ShareUploadLimit returns the aggregate upload cap in kbps (0: none).
func (s *Server) ShareUploadLimit() int {
	s.sh.mu.Lock()
	defer s.sh.mu.Unlock()
	return s.sh.limit
}

// StopShare ends the screen share of a user and keeps them from starting
// another until they send an inactive ShareState (their client does that when
// it learns the reason, ShareStoppedByHost). Stopping a user who is not
// sharing does nothing.
func (s *Server) StopShare(userID uint8) error {
	var target *sess
	for _, rc := range *s.room.Load() {
		if rc.uid == userID {
			target = rc
			break
		}
	}
	if target == nil {
		return ErrNotFound
	}
	s.sh.mu.Lock()
	stopped := s.stopShareLocked(target)
	if stopped {
		target.shStopped = true
	}
	s.sh.mu.Unlock()
	if stopped {
		s.shareChanged(true)
		s.sendCaps(target)
	}
	return nil
}

// stopShareOf ends o's share (a server-mute does this) and lets the UI and
// roster know.
func (s *Server) stopShareOf(o *sess) {
	s.sh.mu.Lock()
	stopped := s.stopShareLocked(o)
	s.sh.mu.Unlock()
	if stopped {
		s.shareChanged(true)
	}
}

// shareChanged tells the UI and the maintenance loop (roster, Caps) that
// something about sharing changed.
func (s *Server) shareChanged(roster bool) {
	s.notify()
	if roster {
		s.kickMaintenance()
	}
}

func (s *Server) policyAllowsLocked(sc *sess) bool {
	switch s.sh.policy {
	case SharePolicyNobody:
		return false
	case SharePolicyHostOnly:
		return s.isHostKey(sc.key)
	}
	return true
}

// liveSharersLocked counts the users who are sharing now.
func (s *Server) liveSharersLocked(now int64) int {
	n := 0
	for _, sc := range *s.room.Load() {
		if sc.sh != nil && sc.sh.live(now) {
			n++
		}
	}
	return n
}

// denyReasonLocked says why sc may not start (or continue) a share, or
// proto.ShareOK.
func (s *Server) denyReasonLocked(sc *sess, now int64) uint8 {
	switch {
	case sc.srvMuted.Load():
		return proto.ShareServerMuted
	case sc.shStopped:
		return proto.ShareStoppedByHost
	case !s.policyAllowsLocked(sc):
		return proto.ShareNotAllowed
	case sc.sh == nil && s.liveSharersLocked(now) >= MaxSharers:
		return proto.ShareBusy
	}
	return proto.ShareOK
}

// capsFor computes the Caps a user should currently have.
func (s *Server) capsFor(sc *sess, now int64) proto.Caps {
	s.sh.mu.Lock()
	reason := s.denyReasonLocked(sc, now)
	s.sh.mu.Unlock()
	c := proto.Caps{Bits: proto.CapScreenShare, Reason: reason}
	if reason == proto.ShareOK {
		c.Bits |= proto.CapMayShare
	}
	return s.withMusicCaps(c, sc, now)
}

func capsKey(c proto.Caps) uint64 { return 1<<63 | uint64(c.Bits)<<8 | uint64(c.Reason) }

// sendCaps sends the user their current Caps.
func (s *Server) sendCaps(sc *sess) {
	c := s.capsFor(sc, s.nowNs())
	sc.capsSent.Store(capsKey(c))
	var b [proto.CapsLen]byte
	s.sendPayload(sc, proto.AppendCaps(b[:0], c))
}

// syncCaps sends Caps to every user whose permission changed since the last
// one sent to them (a roster send always re-sends them anyway).
func (s *Server) syncCaps(now int64) {
	for _, sc := range *s.room.Load() {
		if capsKey(s.capsFor(sc, now)) != sc.capsSent.Load() {
			s.sendCaps(sc)
		}
	}
}

// shareState handles a ShareState from an admitted user.
func (s *Server) shareState(sc *sess, m proto.ShareState, now int64) {
	changed, deny := false, false
	s.sh.mu.Lock()
	switch {
	case !m.Active():
		sc.shStopped = false
		changed = s.stopShareLocked(sc)
	case !m.Valid():
		// out of bounds: ignored
	default:
		if reason := s.denyReasonLocked(sc, now); reason != proto.ShareOK {
			changed = s.stopShareLocked(sc)
			deny = true
		} else {
			changed = s.applyStateLocked(sc, m, now)
		}
	}
	s.sh.mu.Unlock()
	if deny {
		s.sendCaps(sc)
	}
	if changed {
		s.shareChanged(true)
	}
}

// applyStateLocked records an accepted active ShareState and reports whether
// anything the roster or the UI shows changed.
func (s *Server) applyStateLocked(sc *sess, m proto.ShareState, now int64) (changed bool) {
	st := sc.sh
	switch {
	case st == nil:
		st = newStream(sc, m.Stream, now)
		sc.sh = st
		s.sh.streams.Add(1)
		changed = true
		s.wakeVideo()
	case st.epoch != m.Stream:
		st.restart(m.Stream, now)
		if s.vp != nil {
			s.vp.dropStream(st)
		}
		changed = true
	}
	paused := m.Paused()
	audio := m.Audio()
	if st.audio != audio || st.paused != paused || st.w != m.Width || st.h != m.Height || st.fps != m.FPS || st.quality != m.Quality {
		changed = true
	}
	st.paused, st.audio, st.w, st.h, st.fps, st.quality = paused, audio, m.Width, m.Height, m.FPS, m.Quality
	st.lastNs = now
	return changed
}

// stopShareLocked ends sc's share and everything attached to it (cache,
// subscriptions, queued packets). It reports whether there was one.
func (s *Server) stopShareLocked(sc *sess) bool {
	st := sc.sh
	if st == nil {
		return false
	}
	sc.sh = nil
	st.dead = true
	s.sh.streams.Add(-1)
	if s.vp != nil {
		s.vp.dropStream(st)
	}
	st.release()
	return true
}

// dropSession removes everything a leaving session owns or subscribed to.
// Called with Server.mu held.
func (s *Server) dropSession(sc *sess) {
	s.stopMusicOf(sc)
	s.sh.mu.Lock()
	s.stopShareLocked(sc)
	for _, o := range *s.room.Load() {
		if st := o.sh; st != nil {
			delete(st.watchers, sc)
		}
	}
	s.sh.mu.Unlock()
	if s.vp != nil {
		s.vp.dropViewer(sc)
	}
}

// sweepShares expires shares and watches nobody refreshed.
func (s *Server) sweepShares(now int64) {
	changed := false
	s.sh.mu.Lock()
	for _, sc := range *s.room.Load() {
		st := sc.sh
		if st == nil {
			continue
		}
		if !st.live(now) {
			s.stopShareLocked(sc)
			changed = true
			continue
		}
		for v, w := range st.watchers {
			if w.expire <= now {
				delete(st.watchers, v)
				if s.vp != nil {
					s.vp.dropKey(v, st)
				}
			}
		}
	}
	s.sh.mu.Unlock()
	if changed {
		s.shareChanged(true)
	}
}

// watch handles a Watch from an admitted user.
func (s *Server) watch(viewer *sess, w proto.Watch, now int64) {
	var target *sess
	for _, rc := range *s.room.Load() {
		if rc.uid == w.Sharer {
			target = rc
			break
		}
	}
	if target == nil || target == viewer {
		return
	}
	changed := false
	s.sh.mu.Lock()
	if st := target.sh; st != nil && st.live(now) {
		cur, had := st.watchers[viewer]
		switch {
		case w.On && had && cur.expire > now:
			cur.expire = now + int64(watchExpiry)
		case w.On:
			st.watchers[viewer] = &watcher{expire: now + int64(watchExpiry), loss: proto.LossUnknown}
			st.kfWanted = true // a new viewer needs a picture it can start from
			changed = true
		case had:
			delete(st.watchers, viewer)
			if s.vp != nil {
				s.vp.dropKey(viewer, st)
			}
			changed = true
		}
	}
	s.sh.mu.Unlock()
	if changed {
		s.shareChanged(true)
	}
}

// requestKeyframe asks for a keyframe on st; it is sent at most once a second.
func (s *Server) requestKeyframe(st *stream) {
	s.sh.mu.Lock()
	if !st.dead {
		st.kfWanted = true
	}
	s.sh.mu.Unlock()
}

// addRosterFlags sets the sharing/paused/watching bits of the roster entries,
// which are parallel to room.
func (s *Server) addRosterFlags(room []*sess, entries []proto.RosterEntry, now int64) {
	s.sh.mu.Lock()
	defer s.sh.mu.Unlock()
	for i, sc := range room {
		if st := sc.sh; st != nil && st.live(now) {
			entries[i].Flags |= proto.FlagSharing
			if st.paused {
				entries[i].Flags |= proto.FlagSharePaused
			}
			if st.audio {
				entries[i].Flags |= proto.FlagShareAudio
			}
		}
		for _, o := range room {
			if st := o.sh; st != nil && st.live(now) {
				if w := st.watchers[sc]; w != nil && w.expire > now {
					entries[i].Flags |= proto.FlagWatching
					break
				}
			}
		}
	}
}

// shareInfo fills the share fields of a User.
func (s *Server) shareInfo(u *User, sc *sess, now int64) {
	s.sh.mu.Lock()
	defer s.sh.mu.Unlock()
	if st := sc.sh; st != nil && st.live(now) {
		u.Sharing, u.SharePaused, u.ShareAudio = true, st.paused, st.audio
		u.ShareWidth, u.ShareHeight, u.ShareFPS = int(st.w), int(st.h), int(st.fps)
		u.ShareViewers = st.liveViewers(now)
	}
	for _, o := range *s.room.Load() {
		if st := o.sh; st != nil && st.live(now) {
			if w := st.watchers[sc]; w != nil && w.expire > now {
				u.Watching = true
				break
			}
		}
	}
}
