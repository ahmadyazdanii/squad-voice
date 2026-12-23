package server

import (
	"bytes"
	"time"

	"squadvoice/internal/proto"
)

// rosterState is the maintenance goroutine's view of what clients last got.
type rosterState struct {
	entries  []proto.RosterEntry
	full     []byte // roster as it would be sent now
	shape    []byte // the same with ping and loss zeroed
	sentFull []byte
	sentShp  []byte
	last     time.Time // when a roster was last sent
	repeatAt time.Time // when to repeat the last one once, in case it was lost
	due      bool      // a forced send is waiting for minRosterGap
}

// maintain runs the periodic work. Rosters go out
//   - at once (within minRosterGap) when the roster changed shape: someone
//     joined, left, changed name, muted, deafened, was server-muted, or the
//     host flag moved, or when something asked for it (kickMaintenance);
//   - once more RosterRepeat later, so one lost datagram does not leave a new
//     user without the list until the next periodic one;
//   - every RosterChangeInterval if only ping or loss values changed;
//   - every RosterInterval if nothing changed.
func (s *Server) maintain() {
	t := time.NewTicker(s.tm.Tick)
	defer t.Stop()
	var lastStatus, lastLink time.Time
	var rs rosterState
	lastTick, skipped := time.Now(), false
	for {
		forced := false
		select {
		case <-s.done:
			return
		case <-t.C:
		case <-s.wake:
			forced = true
		}
		now := time.Now()
		// A tick much later than Tick means this process did not run: the
		// sessions' packets may be waiting unread in the sockets, so their
		// silence is ours. That round expires nothing; the next one does (never
		// two rounds in a row, so a server that is always late still expires).
		if !skipped && now.Sub(lastTick) > 3*s.tm.Tick+100*time.Millisecond {
			skipped = true
		} else {
			skipped = false
			s.expire(now)
		}
		lastTick = now
		if s.rel != nil {
			s.relayTick(now)
		}
		s.sweepShares(now.UnixNano())
		s.sweepMusic(now.UnixNano())
		s.sendRosterIfDue(&rs, now, forced)
		s.syncCaps(now.UnixNano())
		s.syncMusicInfo(now.UnixNano())
		s.syncMusicMeta(now.UnixNano())
		if now.Sub(lastLink) >= s.tm.LinkStatsInterval {
			s.sendLinkStats(now)
			lastLink = now
		}
		if now.Sub(lastStatus) >= s.tm.StatusInterval {
			s.sendWaitingStatus()
			s.lim.prune(now)
			lastStatus = now
		}
	}
}

func (s *Server) sendRosterIfDue(rs *rosterState, now time.Time, forced bool) {
	s.buildRoster(rs)
	since := now.Sub(rs.last)
	shapeChanged := !bytes.Equal(rs.shape, rs.sentShp)
	valuesChanged := !bytes.Equal(rs.full, rs.sentFull)
	rs.due = rs.due || forced || shapeChanged
	send, forcedSend := false, false
	switch {
	case rs.due && since >= minRosterGap:
		// Forced sends are coalesced to one per minRosterGap; the pending
		// flag guarantees the last change is still sent.
		send, forcedSend = true, true
	case !rs.repeatAt.IsZero() && !now.Before(rs.repeatAt) && since >= minRosterGap:
		send = true
	case valuesChanged && since >= s.tm.RosterChangeInterval:
		send = true
	case since >= s.tm.RosterInterval:
		send = true
	}
	if !send {
		return
	}
	s.sendRoster(rs)
	rs.last, rs.due, rs.repeatAt = now, false, time.Time{}
	if forcedSend {
		rs.repeatAt = now.Add(s.tm.RosterRepeat)
	}
}

// expire drops unconfirmed sessions after their TTL, silent sessions, and
// clients that waited too long.
func (s *Server) expire(now time.Time) {
	nowNs := now.UnixNano()
	var timedOut []*sess
	changed := false
	s.mu.Lock()
	for _, sc := range s.sessions {
		switch {
		case !sc.confirmed.Load():
			if nowNs-sc.created > int64(s.tm.UnconfirmedTTL) {
				s.removeLocked(sc)
			}
		case nowNs-sc.lastRecv.Load() > int64(s.tm.SilenceTimeout):
			if sc.state.Load() == stAdmitted && !s.isHostKey(sc.key) {
				s.departed[sc.key] = now
			}
			// The room does not change when a manage session ends.
			changed = changed || sc.state.Load() != stManage
			s.removeLocked(sc)
		case (sc.state.Load() == stWaiting || sc.state.Load() == stClaim) && nowNs-sc.waitSince > int64(s.tm.WaitingTimeout):
			timedOut = append(timedOut, sc)
		}
	}
	for _, sc := range timedOut {
		s.removeLocked(sc)
		changed = true
	}
	// An "allow once" admission lapses when the person has been gone for the
	// reconnect window (a reconnect clears the entry, see admitLocked).
	for key, t := range s.departed {
		if now.Sub(t) >= s.tm.ReconnectWindow {
			delete(s.departed, key)
			s.dropAdmissionLocked(key)
		}
	}
	s.mu.Unlock()
	for _, sc := range timedOut {
		s.sendBye(sc, proto.ByeDenied)
	}
	if changed {
		s.notify()
		s.kickMaintenance()
	}
}

func (s *Server) sendWaitingStatus() {
	s.mu.RLock()
	var list []*sess
	for _, pe := range s.pending {
		list = append(list, pe.sess)
	}
	s.mu.RUnlock()
	for _, sc := range list {
		s.sendStatus(sc, proto.StatusWaiting)
	}
}

// buildRoster renders the current roster into rs.full, and the same without
// the ping and loss values into rs.shape.
func (s *Server) buildRoster(rs *rosterState) {
	s.mu.RLock()
	room := *s.room.Load()
	rs.entries = rs.entries[:0]
	now := time.Now()
	for _, sc := range room {
		var f byte
		if sc.muted.Load() {
			f |= proto.FlagMuted
		}
		if sc.deaf.Load() {
			f |= proto.FlagDeafened
		}
		if sc.srvMuted.Load() {
			f |= proto.FlagServerMuted
		}
		if s.isHostKey(sc.key) {
			f |= proto.FlagHost
		}
		rs.entries = append(rs.entries, proto.RosterEntry{
			ID: sc.uid, Flags: f, Ping: uint16(min(sc.rttMs.Load(), 65535)),
			Loss: uint8(sc.linkLoss(now)),
		})
	}
	s.addRosterFlags(room, rs.entries, now.UnixNano())
	s.mu.RUnlock()
	rs.full = proto.AppendRoster(rs.full[:0], 0, rs.entries)
	for i := range rs.entries {
		rs.entries[i].Ping, rs.entries[i].Loss = 0, 0
	}
	rs.shape = proto.AppendRoster(rs.shape[:0], 0, rs.entries)
}

// sendRoster sends the snapshot built by buildRoster to every admitted user.
// The revision advances only when the content differs from the last one sent.
func (s *Server) sendRoster(rs *rosterState) {
	s.rosterSends.Add(1)
	if !bytes.Equal(rs.full, rs.sentFull) {
		s.rosterRev++
		s.notify()
	}
	rs.sentFull = append(rs.sentFull[:0], rs.full...)
	rs.sentShp = append(rs.sentShp[:0], rs.shape...)
	rev := s.rosterRev
	body := append([]byte(nil), rs.full...)
	body[1], body[2], body[3], body[4] = byte(rev>>24), byte(rev>>16), byte(rev>>8), byte(rev)
	for _, sc := range *s.room.Load() {
		s.sendStatus(sc, proto.StatusAdmitted) // repeats the host's user ID, which can change when the host reconnects
		s.sendPayload(sc, body)
		s.sendCaps(sc) // right after the roster: a lost Caps is repaired by the next roster
	}
}
