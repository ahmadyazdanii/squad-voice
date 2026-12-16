package server

import (
	"squadvoice/internal/proto"
)

// Relaying the music: audio frames through the priority lane of the pacer,
// repairs from a ring, and the track text and picture to everyone.

// musicMeta is the track data of the current stream, kept as ready payloads
// so that a user who joins later gets it.
type musicMeta struct {
	have   bool
	epoch  uint8
	ver    uint8
	chunks uint8
	text   []byte
	art    [proto.MaxMusicArtChunks][]byte
	repeat int64 // when to send it once more to everyone (0: not planned)
	// sentText and sentAll are when the text, or all of it, last went to
	// everyone; they rate-limit the repeats a player's own repeats bring.
	sentText, sentAll int64
	// textKE and artKE are the key epochs the cached copies are sealed with, and
	// textFw and artFw how many copies of that key epoch were passed on. A
	// player seals its repeats with its newest key, which a member who joined
	// since can open, so the first few copies of a new key epoch are passed on
	// at once, whatever the rate limit says.
	textKE uint32
	textFw uint8
	artKE  [proto.MaxMusicArtChunks]uint32
	artFw  [proto.MaxMusicArtChunks]uint8
}

// musicRekeyForwards is how many copies of one track data item per key epoch
// the forwarder passes on without waiting for the rate limit.
const musicRekeyForwards = 3

// key identifies the version of the track data (0: none).
func (m *musicMeta) key() uint32 {
	if !m.have {
		return 0
	}
	return 1<<16 | uint32(m.epoch)<<8 | uint32(m.ver)
}

// payloads returns the cached payloads in the order they should be sent.
func (m *musicMeta) payloads(dst [][]byte) [][]byte {
	if !m.have {
		return dst
	}
	dst = append(dst, m.text)
	for _, c := range m.art[:m.chunks] {
		if c != nil {
			dst = append(dst, c)
		}
	}
	return dst
}

// musicState parses and applies a MusicState datagram.
func (r *reader) musicState(sc *sess, pl []byte, now int64) {
	m, err := proto.ParseMusicStateWire(pl)
	if err != nil || sc.state.Load() != stAdmitted || !sc.msl.allowAt(now, musicStateRate, musicStateBurst) {
		return
	}
	r.s.musicState(sc, m, now)
}

// musicAudio relays one frame of music from the player.
func (r *reader) musicAudio(sc *sess, pl []byte, now int64) {
	if sc.state.Load() != stAdmitted || !sc.musl.allowAt(now, audioRate, audioBurst) {
		return
	}
	w, err := proto.ParseMusicAudioWireC2S(pl)
	if err != nil {
		return
	}
	r.s.relayMusicAudio(sc, w, now)
}

// musicMeta relays the track text or a chunk of the picture.
func (r *reader) musicMeta(sc *sess, pl []byte, now int64) {
	if sc.state.Load() != stAdmitted {
		return
	}
	lim, rate, burst := &sc.mml, musicMetaRate, musicMetaBurst
	if len(pl) > proto.MusicMetaWireC2SHeaderLen && pl[7] == proto.MetaArt {
		lim, rate, burst = &sc.mal, musicArtRate, musicArtBurst
	}
	if !lim.allowAt(now, rate, burst) {
		return
	}
	m, err := proto.ParseMusicMetaWireC2S(pl)
	if err != nil {
		return
	}
	r.s.relayMusicMeta(sc, m, now)
}

// musicNack serves a listener's request for frames.
func (r *reader) musicNack(sc *sess, pl []byte, now int64) {
	if sc.state.Load() != stAdmitted || !sc.mnl.allowAt(now, musicNackRate, musicNackBurst) {
		return
	}
	var seqs [proto.MaxMusicNacks]uint16
	n, err := proto.ParseMusicNack(pl, seqs[:0])
	if err != nil {
		return
	}
	r.s.serveMusicNack(sc, n, now)
}

// relayMusicAudio checks a frame against the stream of the player, remembers it
// for repairs, and queues it in the priority lane for every listener. Frames of
// anybody but the player, or of another epoch, are dropped.
func (s *Server) relayMusicAudio(sc *sess, w proto.MusicAudioWire, now int64) {
	s.mh.mu.Lock()
	cur := s.mh.cur
	if cur == nil || cur.owner != sc || cur.epoch != w.Epoch || !cur.live(now) || !cur.track(w.Seq, now) {
		s.mh.mu.Unlock()
		return
	}
	p := proto.AppendMusicAudioWireS2C(make([]byte, 0, proto.MusicAudioWireS2CHeaderLen+len(w.Sealed)), sc.uid, w)
	cur.put(w.Seq, p)
	cur.inBytes += len(p)
	cur.rollRate(now)
	cur.rollLoss(now)
	s.mh.lastPkt.Store(now)
	st := cur.stream
	s.mh.mu.Unlock()
	n := 0
	for _, v := range *s.room.Load() {
		if v.hearsMusic(sc.uid) {
			s.vp.enqueueAudio(v, st, p)
			n++
		}
	}
	if n > 0 {
		s.wakeVideo()
	}
}

// serveMusicNack answers a listener's NACK from the ring, to that listener
// only. Frames the server does not have are not answered: the uplink NACK to
// the player brings them, and they are then relayed to everyone.
func (s *Server) serveMusicNack(listener *sess, n proto.MusicNack, now int64) {
	var out [proto.MaxMusicNacks][]byte
	k := 0
	s.mh.mu.Lock()
	cur := s.mh.cur
	if cur == nil || cur.owner == listener || cur.epoch != n.Epoch || !cur.live(now) || !listener.hearsMusic(cur.owner.uid) {
		s.mh.mu.Unlock()
		return
	}
	for _, seq := range n.Seqs {
		if !cur.haveSeq || int16(cur.high-seq) < 0 || int16(cur.high-seq) >= musicRepairWindow {
			continue
		}
		p := cur.get(seq)
		if p == nil {
			continue
		}
		if !listener.mrl.allowAt(now, musicRepRate, musicRepBurst) {
			break
		}
		out[k] = p
		k++
	}
	st := cur.stream
	s.mh.mu.Unlock()
	for _, p := range out[:k] {
		s.vp.enqueueAudio(listener, st, p)
	}
	if k > 0 {
		s.wakeVideo()
	}
}

// relayMusicMeta caches a piece of track data of the player's stream and sends
// it to everyone but the player.
func (s *Server) relayMusicMeta(sc *sess, m proto.MusicMetaWire, now int64) {
	s.mh.mu.Lock()
	cur := s.mh.cur
	if cur == nil || cur.owner != sc || cur.epoch != m.Epoch || !cur.live(now) {
		s.mh.mu.Unlock()
		return
	}
	c := &cur.meta
	p := proto.AppendMusicMetaWireS2C(make([]byte, 0, proto.MusicMetaWireS2CHeaderLen+len(m.Sealed)), sc.uid, m)
	var again [][]byte // what goes to everyone
	fresh := false     // new data (not a repeat): the server repeats it once itself
	switch m.Kind {
	case proto.MetaText:
		if c.have && c.epoch == m.Epoch && int8(m.Version-c.ver) < 0 {
			s.mh.mu.Unlock()
			return // a late datagram of an older track
		}
		if c.have && c.epoch == m.Epoch && c.ver == m.Version {
			// The player repeats the track data as soft state. A repeat
			// tells nothing new to the server, but listeners may have lost
			// the text on the way here: send it on, rarely. The repeat is
			// sealed with the player's newest key, which a member who joined
			// since the first one can open, so it replaces the cached copy;
			// and the first copies of a new key epoch go on at once.
			if m.KeyEpoch < c.textKE {
				s.mh.mu.Unlock()
				return // sealed with an older key than the cached copy
			}
			if m.KeyEpoch > c.textKE {
				c.textKE, c.textFw = m.KeyEpoch, 0
			}
			c.text = p
			if c.textFw < musicRekeyForwards {
				c.textFw++
			} else if now-c.sentText < int64(musicMetaRearm) {
				s.mh.mu.Unlock()
				return
			}
			c.sentText = now
			again = append(again, c.text)
			break
		}
		*c = musicMeta{have: true, epoch: m.Epoch, ver: m.Version, chunks: m.ArtChunks, text: p, sentText: now, sentAll: now, textKE: m.KeyEpoch}
		again, fresh = append(again, p), true
	default:
		if !c.have || c.epoch != m.Epoch || c.ver != m.Version || c.chunks != m.ArtChunks || int(m.ArtIdx) >= len(c.art) {
			s.mh.mu.Unlock()
			return // not of the current track
		}
		if c.art[m.ArtIdx] != nil {
			// A repeat of a chunk we have: a listener may lack one. Send all
			// that is cached, rarely. The repeat replaces the cached copy (see
			// the text above); the first copies of a new key epoch are passed
			// on at once, that chunk only.
			i := m.ArtIdx
			if m.KeyEpoch < c.artKE[i] {
				s.mh.mu.Unlock()
				return
			}
			if m.KeyEpoch > c.artKE[i] {
				c.artKE[i], c.artFw[i] = m.KeyEpoch, 0
			}
			c.art[i] = p
			if c.artFw[i] < musicRekeyForwards {
				c.artFw[i]++
				again = append(again, p)
				break
			}
			if now-c.sentAll < int64(musicMetaRearm) {
				s.mh.mu.Unlock()
				return
			}
			c.sentAll, c.sentText = now, now
			again = c.payloads(again)
			break
		}
		c.artKE[m.ArtIdx], c.artFw[m.ArtIdx] = m.KeyEpoch, 0
		c.art[m.ArtIdx] = p
		c.sentAll = now
		again, fresh = append(again, p), true
	}
	if fresh {
		c.repeat = now + int64(musicMetaRepeat)
	}
	key := c.key()
	owner := cur.owner
	// Who has what is noted before the lock is given up: otherwise syncMusicMeta
	// could run in between, see nobody served, and send the same data again.
	room := *s.room.Load()
	for _, v := range room {
		if v != owner {
			v.metaKey.Store(key)
		}
	}
	s.mh.mu.Unlock()
	for _, v := range room {
		if v == owner {
			continue
		}
		for _, q := range again {
			s.sendPayloadKind(v, q, kindMusic)
		}
	}
}

// syncMusicMeta sends the cached track data to the users who do not have this
// version yet (they joined later), and once more to everyone shortly after it
// changed, in case a packet of it was lost.
func (s *Server) syncMusicMeta(now int64) {
	s.mh.mu.Lock()
	cur := s.mh.cur
	if cur == nil || !cur.live(now) || !cur.meta.have {
		s.mh.mu.Unlock()
		return
	}
	key := cur.meta.key()
	again := cur.meta.repeat != 0 && now >= cur.meta.repeat
	if again {
		cur.meta.repeat = 0
	}
	var buf [2 + proto.MaxMusicArtChunks][]byte
	pls := cur.meta.payloads(buf[:0])
	var to []*sess
	for _, v := range *s.room.Load() {
		if v == cur.owner || v.state.Load() != stAdmitted || (!again && v.metaKey.Load() == key) {
			continue
		}
		v.metaKey.Store(key)
		to = append(to, v)
	}
	s.mh.mu.Unlock()
	for _, v := range to {
		for _, p := range pls {
			s.sendPayloadKind(v, p, kindMusic)
		}
	}
}

// musicFeedback asks the player for frames the uplink lost (once or twice
// each, see commitNacks); the player's client keeps a ring for it.
func (s *Server) musicFeedback(now int64) {
	var buf [proto.MaxNacks]uint16
	s.mh.mu.Lock()
	cur := s.mh.cur
	if cur == nil || !cur.live(now) || len(cur.missing) == 0 {
		s.mh.mu.Unlock()
		return
	}
	n := cur.dueNacks(now, cur.owner.rttMs.Load(), buf[:0])
	n = min(n, proto.MaxMusicNacks)
	cur.commitNacks(buf[:n], now)
	owner, epoch := cur.owner, cur.epoch
	s.mh.mu.Unlock()
	if n == 0 {
		return
	}
	var pl [3 + 2*proto.MaxMusicNacks]byte
	s.sendPayloadKind(owner, proto.AppendMusicNack(pl[:0], proto.MusicNack{Epoch: epoch, Seqs: buf[:n]}), kindMusic)
}

// musicHotNow reports whether music frames arrived recently, which keeps the
// pacer loop awake.
func (s *Server) musicHotNow(now int64) bool {
	last := s.mh.lastPkt.Load()
	return last != 0 && now-last < int64(musicHot)
}
