package server

import (
	"bytes"
	"time"

	"squadvoice/internal/proto"
)

func (s *Server) maintain() {
	t := time.NewTicker(s.tm.Tick)
	defer t.Stop()
	var lastRoster, lastStatus time.Time
	rosterDue := false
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
		s.expire(now)
		rosterDue = rosterDue || forced
		since := now.Sub(lastRoster)
		// Forced sends are coalesced to one per minRosterGap; the pending
		// flag guarantees the last change is still sent.
		if (rosterDue && since >= minRosterGap) || since >= s.tm.RosterInterval {
			s.sendRoster()
			lastRoster, rosterDue = now, false
		}
		if now.Sub(lastStatus) >= s.tm.StatusInterval {
			s.sendWaitingStatus()
			s.lim.prune(now)
			lastStatus = now
		}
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
			s.removeLocked(sc)
			changed = true
		case sc.state.Load() == stWaiting && nowNs-sc.waitSince > int64(s.tm.WaitingTimeout):
			timedOut = append(timedOut, sc)
		}
	}
	for _, sc := range timedOut {
		s.removeLocked(sc)
		changed = true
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

// sendRoster sends the full snapshot to every admitted user. The revision
// advances only when the content changes.
func (s *Server) sendRoster() {
	s.rosterSends.Add(1)
	s.mu.Lock()
	room := *s.room.Load()
	entries := make([]proto.RosterEntry, 0, len(room))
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
		entries = append(entries, proto.RosterEntry{
			ID: sc.uid, Flags: f, Ping: uint16(min(sc.rttMs.Load(), 65535)),
			Loss: uint8(min(sc.lossPct.Load(), 100)), Name: sc.name,
		})
	}
	body := proto.AppendRoster(nil, 0, entries)
	if !bytes.Equal(body[5:], s.rosterBody) {
		s.rosterRev++
		s.rosterBody = append(s.rosterBody[:0], body[5:]...)
		s.notify()
	}
	rev := s.rosterRev
	s.mu.Unlock()
	body[1], body[2], body[3], body[4] = byte(rev>>24), byte(rev>>16), byte(rev>>8), byte(rev)
	for _, sc := range room {
		s.sendPayload(sc, body)
	}
}
