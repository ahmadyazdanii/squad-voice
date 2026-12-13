package server

import (
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/proto"
)

// The music player: one member at a time plays the sound of one application to
// the room. This file holds the policy, the single stream and the announcements
// (Caps and MusicInfo); music_relay.go relays audio, repairs and track meta.
// See docs/09-music-player.md.

// MusicPolicy says who may play music. It has the values of SharePolicy.
type MusicPolicy = SharePolicy

// Music policies.
const (
	MusicPolicyEveryone = SharePolicyEveryone
	MusicPolicyHostOnly = SharePolicyHostOnly
	MusicPolicyNobody   = SharePolicyNobody
)

// Music limits and timers.
const (
	// MaxMusic is how many users may play music at the same time.
	MaxMusic = 1
	// musicExpiry is how long a stream lives without being refreshed.
	musicExpiry = 3 * time.Second
	// musicInfoEvery is how often MusicInfo is repeated while music plays.
	musicInfoEvery = 2 * time.Second
	// musicInfoStops is how many times the end of the music is announced.
	musicInfoStops = 3
	// musicRepairWindow is how many frames back (2.5 s) a NACK is served.
	musicRepairWindow = 128
	// musicMetaRepeat is when the cached track data is sent once more to all.
	musicMetaRepeat = 3 * time.Second
	// musicMetaRearm is the least time between two sends of the same cached
	// track data that the player's own repeats cause.
	musicMetaRearm = 5 * time.Second
	// musicHot is how long after its last packet a stream keeps the pacer loop
	// awake (for the uplink NACKs).
	musicHot = time.Second

	// Rate limits of the player (authenticated flood protection).
	musicMetaRate   = 2.0 // track text messages per second
	musicMetaBurst  = 4.0
	musicArtRate    = 30.0 // art chunks per second
	musicArtBurst   = 30.0
	musicStateRate  = 10.0 // MusicState messages per second
	musicStateBurst = 10.0
	musicNackRate   = 20.0 // NACK messages per second from one listener
	musicNackBurst  = 20.0
	musicRepRate    = 150.0 // repaired frames per second to one listener
	musicRepBurst   = 100.0
)

// musicStream is the stream of the player. The embedded stream carries the
// epoch, the ring of relayed frames, the uplink tracking and the pacer key.
type musicStream struct {
	*stream
	quality uint8
	// keyEpoch and app are the key epoch and the sealed application name of the
	// player's last MusicState, relayed to listeners in MusicInfo as they are.
	keyEpoch uint32
	app      []byte
	meta     musicMeta
}

// musicHub is the music state of a server. Lock order: Server.mu, shareHub.mu,
// musicHub.mu, videoPacer.mu; nothing sends on the network while holding any
// of them.
type musicHub struct {
	mu     sync.Mutex
	policy MusicPolicy
	cur    *musicStream

	infoKey   uint64 // what the last MusicInfo said (0: nothing yet)
	infoAt    int64
	infoStops int // inactive announcements still to send
	lastPkt   atomic.Int64
}

// SetMusicPolicy changes who may play music. A player who is no longer allowed
// is stopped at once (not sticky: they may play again if the policy allows).
func (s *Server) SetMusicPolicy(p MusicPolicy) {
	if p > SharePolicyNobody {
		p = SharePolicyEveryone
	}
	s.mh.mu.Lock()
	s.mh.policy = p
	stopped := false
	if cur := s.mh.cur; cur != nil && !s.musicAllowsLocked(cur.owner) {
		stopped = s.stopMusicLocked(cur.owner)
	}
	s.mh.mu.Unlock()
	if stopped {
		s.musicChanged()
	}
	s.notify()
}

// MusicPolicy returns the current policy.
func (s *Server) MusicPolicy() MusicPolicy {
	s.mh.mu.Lock()
	defer s.mh.mu.Unlock()
	return s.mh.policy
}

// StopMusic ends the music of a user and keeps them from starting it again
// until they send an inactive MusicState (their client does that when it learns
// the reason, MusicStoppedByHost). Stopping a user who plays nothing does
// nothing.
func (s *Server) StopMusic(userID uint8) error {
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
	s.mh.mu.Lock()
	stopped := s.stopMusicLocked(target)
	if stopped {
		target.musicStopped = true
	}
	s.mh.mu.Unlock()
	if stopped {
		s.musicChanged()
		s.sendCaps(target)
	}
	return nil
}

// MusicStatus describes the music of the room.
type MusicStatus struct {
	Active  bool
	Player  uint8
	Quality uint8
	// Listeners counts the users who are sent the audio now.
	Listeners int
}

// MusicStatus returns what plays now.
func (s *Server) MusicStatus() MusicStatus {
	now := s.nowNs()
	s.mh.mu.Lock()
	cur := s.mh.cur
	var st MusicStatus
	if cur != nil && cur.live(now) {
		st = MusicStatus{Active: true, Player: cur.owner.uid, Quality: cur.quality}
	}
	s.mh.mu.Unlock()
	if st.Active {
		for _, sc := range *s.room.Load() {
			if sc.hearsMusic(st.Player) {
				st.Listeners++
			}
		}
	}
	return st
}

// hearsMusic reports whether the session is sent the music of player.
func (sc *sess) hearsMusic(player uint8) bool {
	return sc.uid != player && sc.musicListen.Load() && !sc.deaf.Load() && sc.state.Load() == stAdmitted
}

// musicChanged tells the UI and the maintenance loop that the music started,
// stopped or changed.
func (s *Server) musicChanged() {
	s.notify()
	s.kickMaintenance()
}

// musicAllowsLocked applies the policy to sc.
func (s *Server) musicAllowsLocked(sc *sess) bool {
	switch s.mh.policy {
	case MusicPolicyNobody:
		return false
	case MusicPolicyHostOnly:
		return s.isHostKey(sc.key)
	}
	return true
}

// musicDenyLocked says why sc may not start (or continue) playing music, or
// proto.MusicOK.
func (s *Server) musicDenyLocked(sc *sess, now int64) uint8 {
	switch {
	case sc.srvMuted.Load():
		return proto.MusicServerMuted
	case sc.musicStopped:
		return proto.MusicStoppedByHost
	case !s.musicAllowsLocked(sc):
		return proto.MusicNotAllowed
	case s.mh.cur != nil && s.mh.cur.owner != sc && s.mh.cur.live(now):
		return proto.MusicBusy
	}
	return proto.MusicOK
}

// withMusicCaps adds the music part to the Caps of sc.
func (s *Server) withMusicCaps(c proto.Caps, sc *sess, now int64) proto.Caps {
	s.mh.mu.Lock()
	reason := s.musicDenyLocked(sc, now)
	s.mh.mu.Unlock()
	return c.WithMusic(reason == proto.MusicOK, reason)
}

// musicState handles a MusicState from an admitted user.
func (s *Server) musicState(sc *sess, m proto.MusicStateWire, now int64) {
	changed, deny := false, false
	s.mh.mu.Lock()
	switch {
	case !m.Active():
		sc.musicStopped = false
		changed = s.stopMusicIfOwnerLocked(sc)
	case s.musicDenyLocked(sc, now) != proto.MusicOK:
		changed = s.stopMusicIfOwnerLocked(sc)
		deny = true
	default:
		changed = s.applyMusicStateLocked(sc, m, now)
	}
	s.mh.mu.Unlock()
	if deny {
		s.sendCaps(sc)
	}
	if changed {
		s.musicChanged()
	}
}

// applyMusicStateLocked records an accepted active MusicState and reports
// whether anything the room shows changed.
func (s *Server) applyMusicStateLocked(sc *sess, m proto.MusicStateWire, now int64) (changed bool) {
	cur := s.mh.cur
	if cur != nil && (cur.dead || !cur.live(now)) {
		s.stopMusicLocked(cur.owner) // an expired stream makes room
		cur = nil
	}
	switch {
	case cur == nil:
		cur = &musicStream{stream: newStream(sc, m.Epoch, now)}
		s.mh.cur = cur
		changed = true
	case cur.owner != sc:
		return false // somebody else plays (denied above, but the state may have changed)
	case cur.epoch != m.Epoch:
		cur.restart(m.Epoch, now)
		cur.meta = musicMeta{}
		s.vp.dropStream(cur.stream)
		changed = true
	}
	quality := min(m.Quality, proto.MusicHigh)
	if cur.quality != quality {
		changed = true
	}
	// The sealed name changes with every message (a new counter), so it is not
	// a change; the latest one is announced with the next MusicInfo.
	cur.quality = quality
	cur.keyEpoch = m.KeyEpoch
	cur.app = append(cur.app[:0], m.Sealed...)
	cur.lastNs = now
	return changed
}

func (s *Server) stopMusicIfOwnerLocked(sc *sess) bool {
	if cur := s.mh.cur; cur != nil && cur.owner == sc {
		return s.stopMusicLocked(sc)
	}
	return false
}

// stopMusicLocked ends the music of sc, with everything attached to it (ring,
// cache, queued packets). It reports whether sc played.
func (s *Server) stopMusicLocked(sc *sess) bool {
	cur := s.mh.cur
	if cur == nil || cur.owner != sc {
		return false
	}
	s.mh.cur = nil
	cur.dead = true
	s.vp.dropStream(cur.stream)
	cur.release()
	cur.meta = musicMeta{}
	s.mh.infoStops = musicInfoStops
	return true
}

// stopMusicOf ends sc's music (a server-mute or a leaving session does this).
func (s *Server) stopMusicOf(sc *sess) {
	s.mh.mu.Lock()
	stopped := s.stopMusicLocked(sc)
	s.mh.mu.Unlock()
	if stopped {
		s.musicChanged()
	}
}

// sweepMusic expires a stream its player did not refresh.
func (s *Server) sweepMusic(now int64) {
	s.mh.mu.Lock()
	stopped := false
	if cur := s.mh.cur; cur != nil && !cur.live(now) {
		stopped = s.stopMusicLocked(cur.owner)
	}
	s.mh.mu.Unlock()
	if stopped {
		s.musicChanged()
	}
}

// musicInfoNow builds the MusicInfo of the room (Flags 0 without music) and a
// key that changes whenever its content does.
func (s *Server) musicInfoNow(now int64) (proto.MusicInfoWire, uint64) {
	s.mh.mu.Lock()
	defer s.mh.mu.Unlock()
	cur := s.mh.cur
	if cur == nil || !cur.live(now) {
		return proto.MusicInfoWire{}, 0
	}
	info := proto.MusicInfoWire{
		Flags: proto.MusicActive, Player: cur.owner.uid, Epoch: cur.epoch, Quality: cur.quality,
		KeyEpoch: cur.keyEpoch, Sealed: append([]byte(nil), cur.app...),
	}
	// What listeners must learn at once: who plays, the stream epoch and the
	// quality. The sealed name is refreshed with the periodic repeat.
	key := 1<<40 | uint64(info.Player)<<24 | uint64(info.Epoch)<<16 | uint64(info.Quality)<<8
	return info, key
}

// syncMusicInfo announces the music to every admitted user when it changed,
// every musicInfoEvery while it plays, and a few times after it stopped.
func (s *Server) syncMusicInfo(now int64) {
	info, key := s.musicInfoNow(now)
	s.mh.mu.Lock()
	send := false
	switch {
	case key != 0 && (key != s.mh.infoKey || now-s.mh.infoAt >= int64(musicInfoEvery)):
		send = true
	case key == 0 && s.mh.infoStops > 0:
		s.mh.infoStops--
		send = true
	}
	if send {
		s.mh.infoKey, s.mh.infoAt = key, now
		if key != 0 {
			s.mh.infoStops = 0
		}
	}
	s.mh.mu.Unlock()
	if !send {
		return
	}
	var b [proto.MusicInfoWireLen + proto.SealedOverhead + proto.MaxMusicApp]byte
	pl := proto.AppendMusicInfoWire(b[:0], info)
	for _, sc := range *s.room.Load() {
		s.sendPayloadKind(sc, pl, kindMusic)
	}
}
