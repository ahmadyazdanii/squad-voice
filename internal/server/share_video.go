package server

import (
	"squadvoice/internal/proto"
)

// shareState parses and applies a ShareState datagram.
func (r *reader) shareState(sc *sess, pl []byte, now int64) {
	m, err := proto.ParseShareState(pl)
	if err != nil || sc.state.Load() != stAdmitted {
		return
	}
	r.s.shareState(sc, m, now)
}

// watch parses and applies a Watch datagram.
func (r *reader) watch(sc *sess, pl []byte, now int64) {
	w, err := proto.ParseWatch(pl)
	if err != nil || sc.state.Load() != stAdmitted {
		return
	}
	r.s.watch(sc, w, now)
}

// video relays one video fragment from a sharer to its watchers.
func (r *reader) video(sc *sess, pl []byte, now int64) {
	if sc.state.Load() != stAdmitted || !sc.vidl.allowAt(now, videoRate, videoBurst) {
		return
	}
	h, data, err := proto.ParseVideoC2S(pl)
	if err != nil {
		return
	}
	r.s.relayVideo(sc, h, data, now)
}

// viewerFeedback handles a viewer's loss report, keyframe request and NACKs.
func (r *reader) viewerFeedback(sc *sess, pl []byte, now int64) {
	if sc.state.Load() != stAdmitted || !sc.fbl.allowAt(now, feedbackRL, feedbackB) {
		return
	}
	var nacks [proto.MaxNacks]uint16
	f, err := proto.ParseViewerFeedback(pl, nacks[:])
	if err != nil {
		return
	}
	r.s.viewerFeedback(sc, f, now)
}

// relayVideo checks a fragment against the sharer's stream, remembers it for
// repairs, and queues it for every current watcher (never the sharer itself).
func (s *Server) relayVideo(sc *sess, h proto.VideoHeader, data []byte, now int64) {
	var targets [MaxUsers]*sess
	n := 0
	s.sh.mu.Lock()
	st := sc.sh
	if st == nil || st.epoch != h.Stream || !st.live(now) || !st.track(h.Seq, now) {
		s.sh.mu.Unlock()
		return
	}
	p := proto.AppendVideoS2C(make([]byte, 0, proto.VideoS2CHeaderLen+len(data)), sc.uid, h, data)
	st.put(h.Seq, p)
	st.inBytes += len(p)
	st.rollRate(now)
	st.addPeak(now, len(p))
	for v, w := range st.watchers {
		if w.expire > now && n < len(targets) {
			targets[n] = v
			n++
		}
	}
	s.sh.mu.Unlock()
	for _, v := range targets[:n] {
		if s.vp.enqueue(v, st, p) {
			s.requestKeyframe(st)
		}
	}
	if n > 0 {
		s.wakeVideo()
	}
}

// viewerFeedback applies a viewer's report and serves its NACKs from the
// stream's cache, to that viewer only.
func (s *Server) viewerFeedback(viewer *sess, f proto.ViewerFeedback, now int64) {
	var target *sess
	for _, rc := range *s.room.Load() {
		if rc.uid == f.Sharer {
			target = rc
			break
		}
	}
	if target == nil || target == viewer {
		return
	}
	var repairs [proto.MaxNacks][]byte
	nr := 0
	s.sh.mu.Lock()
	st := target.sh
	var w *watcher
	if st != nil && st.live(now) && st.epoch == f.Stream {
		w = st.watchers[viewer]
	}
	if w == nil || w.expire <= now {
		s.sh.mu.Unlock()
		return
	}
	w.loss, w.lossAt = f.Loss, now
	if f.Flags&proto.FeedbackKeyframe != 0 {
		st.kfWanted = true
	}
	for _, seq := range f.Nacks {
		p := st.get(seq)
		if p == nil {
			continue // the uplink NACK will bring it, and it is forwarded to everyone
		}
		if !viewer.nackl.allowAt(now, nackRate, nackBurst) {
			break
		}
		cp := append([]byte(nil), p...)
		cp[proto.VideoS2CFlagsOffset] |= proto.VideoRetransmit
		repairs[nr] = cp
		nr++
	}
	s.sh.mu.Unlock()
	for _, cp := range repairs[:nr] {
		s.vp.enqueue(viewer, st, cp)
	}
	if nr > 0 {
		s.wakeVideo()
	}
}

// shareAudio relays one frame of share sound from a sharer to its watchers.
func (r *reader) shareAudio(sc *sess, pl []byte, now int64) {
	if sc.state.Load() != stAdmitted || !sc.audl.allowAt(now, audioRate, audioBurst) {
		return
	}
	h, opus, err := proto.ParseShareAudioC2S(pl)
	if err != nil {
		return
	}
	r.s.relayShareAudio(sc, h, opus, now)
}

// relayShareAudio checks a sound frame against the sharer's stream and queues
// it, in the priority lane, for every current watcher. The sound is dropped
// when the sharer does not share, the share is paused or did not announce
// sound, or the stream epoch is not the current one. Nothing is remembered:
// sound is not repaired.
func (s *Server) relayShareAudio(sc *sess, h proto.ShareAudioHeader, opus []byte, now int64) {
	var targets [MaxUsers]*sess
	n := 0
	s.sh.mu.Lock()
	st := sc.sh
	if st == nil || !st.live(now) || !st.audio || st.paused || st.epoch != h.Stream {
		s.sh.mu.Unlock()
		return
	}
	for v, w := range st.watchers {
		if w.expire > now && n < len(targets) {
			targets[n] = v
			n++
		}
	}
	s.sh.mu.Unlock()
	if n == 0 {
		return
	}
	p := proto.AppendShareAudioS2C(make([]byte, 0, proto.ShareAudioS2CHeaderLen+len(opus)), sc.uid, h, opus)
	for _, v := range targets[:n] {
		s.vp.enqueueAudio(v, st, p)
	}
	s.wakeVideo()
}
