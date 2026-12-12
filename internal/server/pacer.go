package server

import (
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/proto"
)

// Video pacer parameters.
const (
	// videoTick is how often the pacer wakes while there is anything to do.
	videoTick = 2 * time.Millisecond
	// minVideoBps is the floor of a queue's drain rate (600 kbit/s).
	minVideoBps = 600_000 / 8
	// maxVideoBps caps a queue's drain rate (7.5 Mbit/s): the sharer paces at
	// 1.5 x its 4 Mbit/s maximum target, so nothing legitimate needs more, and a
	// client bursting beyond that is still spread out in front of voice.
	maxVideoBps = 7_500_000 / 8
	// paceHeadroom is how much faster than the stream's recent peak input rate
	// a queue drains: the relay must never be slower than the sharer's own
	// pacing, or a keyframe would sit in the queue for no reason.
	paceHeadroom = 1.25
	// burstWindow bounds the burst of one drain step.
	burstWindow = 5 * time.Millisecond
	// maxQueueDelay and maxQueuePackets bound a viewer's queue; the byte bound
	// never goes below minQueueBytes, which holds a whole keyframe of any
	// size the encoder produces (1080p worst case is well under 256 KiB), so
	// one normal keyframe can never overflow a queue.
	maxQueueDelay   = 300 * time.Millisecond
	maxQueuePackets = 512
	minQueueBytes   = 256 << 10
	// Rate limits (authenticated flood protection).
	videoRate  = 1500.0 // video packets/s from one sharer
	videoBurst = 600.0
	// audioRate and audioBurst limit the share sound packets of one sharer: 50 per
	// second are sent, twice that is room for catching up after a stall.
	audioRate  = 100.0
	audioBurst = 50.0
	// maxPrioPackets bounds the priority lane of one viewer queue (over a second of sound; more than the sharer burst).
	maxPrioPackets = 64
	feedbackRL     = 50.0 // ViewerFeedback messages/s from one viewer
	feedbackB      = 50.0
	nackRate       = 300.0 // retransmitted packets/s to one viewer
	nackBurst      = 300.0
)

type qkey struct {
	viewer *sess
	st     *stream
}

// vq is the queue of one viewer for one stream.
type vq struct {
	key   qkey
	items [][]byte
	// prio is the priority lane (share sound): it leaves before any video and
	// is not held back by the video rate or the aggregate cap.
	prio   [][]byte
	head   int
	bytes  int
	tokens float64 // bytes that may be sent now (may go negative: debt)
	last   int64
}

func (q *vq) len() int { return len(q.items) - q.head }

func (q *vq) push(p []byte) {
	q.items = append(q.items, p)
	q.bytes += len(p)
}

func (q *vq) pop() []byte {
	p := q.items[q.head]
	q.items[q.head] = nil
	q.head++
	q.bytes -= len(p)
	if q.head == len(q.items) {
		q.items, q.head = q.items[:0], 0
	} else if q.head > 64 && q.head*2 > len(q.items) {
		n := copy(q.items, q.items[q.head:])
		clear(q.items[n:])
		q.items, q.head = q.items[:n], 0
	}
	return p
}

// sendItem is one packet the pacer decided to send.
type sendItem struct {
	to *sess
	p  []byte
}

// videoPacer owns the per-viewer video queues. Relayed packets are queued by
// the receive goroutines and leave at a controlled rate, so a burst of video
// never sits in front of voice at the sender's socket or the viewer's link.
type videoPacer struct {
	mu     sync.Mutex
	queues map[qkey]*vq
	list   []*vq // queues in creation order, for fair draining

	limitBps atomic.Int64 // aggregate cap in bytes/s, 0 = none
	queued   atomic.Int64 // packets waiting
	gTokens  float64
	gLast    int64
	turn     int        // index in list of the queue served next
	out      []sendItem // scratch for drain, used by one goroutine
}

func newVideoPacer() *videoPacer {
	return &videoPacer{queues: map[qkey]*vq{}}
}

// rate is the drain rate of a queue in bytes per second: headroom over the
// stream's peak input rate of the last second, never below the floor. A
// misbehaving client is bounded by its own per-sharer video rate limit.
func (vp *videoPacer) rate(st *stream) float64 {
	return min(max(paceHeadroom*float64(st.peakBps.Load()), minVideoBps), maxVideoBps)
}

// enqueue adds a packet for viewer. It reports whether the queue overflowed
// and its oldest packets were dropped, in which case the caller should ask
// the sharer for a keyframe.
func (vp *videoPacer) enqueue(viewer *sess, st *stream, p []byte) (overflow bool) {
	k := qkey{viewer, st}
	maxBytes := max(int(vp.rate(st)*maxQueueDelay.Seconds()), minQueueBytes)
	vp.mu.Lock()
	q := vp.queues[k]
	if q == nil {
		q = &vq{key: k}
		vp.queues[k] = q
		vp.list = append(vp.list, q)
	}
	for q.len() > 0 && (q.len() >= maxQueuePackets || q.bytes+len(p) > maxBytes) {
		q.pop()
		vp.queued.Add(-1)
		overflow = true
	}
	q.push(p)
	vp.queued.Add(1)
	vp.mu.Unlock()
	return overflow
}

// enqueueAudio adds a share sound packet to the priority lane of the queue of
// viewer. It never waits behind video; when the lane is full the oldest packet
// goes, because stale sound is worth nothing.
func (vp *videoPacer) enqueueAudio(viewer *sess, st *stream, p []byte) {
	k := qkey{viewer, st}
	vp.mu.Lock()
	q := vp.queues[k]
	if q == nil {
		q = &vq{key: k}
		vp.queues[k] = q
		vp.list = append(vp.list, q)
	}
	if len(q.prio) >= maxPrioPackets {
		copy(q.prio, q.prio[1:])
		q.prio[len(q.prio)-1] = nil
		q.prio = q.prio[:len(q.prio)-1]
		vp.queued.Add(-1)
	}
	q.prio = append(q.prio, p)
	vp.queued.Add(1)
	vp.mu.Unlock()
}

// drain returns the packets that may be sent at time now (unix nanos). The
// slice is valid until the next call. Each queue is limited to its own rate
// and, if set, all queues together to the aggregate cap; queues take turns
// one packet at a time so none starves another.
func (vp *videoPacer) drain(now int64) []sendItem {
	vp.mu.Lock()
	defer vp.mu.Unlock()
	vp.out = vp.out[:0]
	if len(vp.list) == 0 {
		return vp.out
	}
	limit := float64(vp.limitBps.Load())
	var gDt float64
	if limit > 0 {
		gDt = float64(now-vp.gLast) / 1e9
		if vp.gLast == 0 || gDt > 1 {
			gDt = 0
		}
		vp.gTokens = min(vp.gTokens+gDt*limit, limit*max(burstWindow.Seconds(), gDt)+proto.MaxDatagram)
	}
	vp.gLast = now
	for _, q := range vp.list {
		rate := vp.rate(q.key.st)
		dt := float64(now-q.last) / 1e9
		if q.last == 0 || dt > 1 {
			dt = 0
		}
		q.last = now
		q.tokens = min(q.tokens+dt*rate, rate*max(burstWindow.Seconds(), dt)+proto.MaxDatagram)
	}
	// The priority lane goes first and out of turn. Its bytes still count against
	// the queue and the aggregate budgets, so video pays for it.
	for _, q := range vp.list {
		for i, p := range q.prio {
			vp.queued.Add(-1)
			q.tokens -= float64(len(p))
			if limit > 0 {
				vp.gTokens -= float64(len(p))
			}
			vp.out = append(vp.out, sendItem{to: q.key.viewer, p: p})
			q.prio[i] = nil
		}
		q.prio = q.prio[:0]
	}
	// Queues take turns; the turn carries over between calls so that under a
	// tight aggregate cap the queue listed first does not always win.
	n := len(vp.list)
	for sent := true; sent; {
		sent = false
		for i := 0; i < n; i++ {
			idx := (vp.turn + i) % n
			q := vp.list[idx]
			if q.len() == 0 || q.tokens <= 0 || (limit > 0 && vp.gTokens <= 0) {
				continue
			}
			p := q.pop()
			vp.queued.Add(-1)
			q.tokens -= float64(len(p))
			vp.gTokens -= float64(len(p))
			vp.out = append(vp.out, sendItem{to: q.key.viewer, p: p})
			vp.turn = (idx + 1) % n
			sent = true
		}
	}
	return vp.out
}

// remove deletes the queues selected by match.
func (vp *videoPacer) remove(match func(qkey) bool) {
	vp.mu.Lock()
	defer vp.mu.Unlock()
	kept := vp.list[:0]
	for _, q := range vp.list {
		if match(q.key) {
			vp.queued.Add(-int64(q.len() + len(q.prio)))
			delete(vp.queues, q.key)
			continue
		}
		kept = append(kept, q)
	}
	clear(vp.list[len(kept):])
	vp.list = kept
	vp.turn = 0
}

func (vp *videoPacer) dropViewer(v *sess)    { vp.remove(func(k qkey) bool { return k.viewer == v }) }
func (vp *videoPacer) dropStream(st *stream) { vp.remove(func(k qkey) bool { return k.st == st }) }
func (vp *videoPacer) dropKey(v *sess, st *stream) {
	vp.remove(func(k qkey) bool { return k.viewer == v && k.st == st })
}

// wakeVideo makes sure the video loop is running.
func (s *Server) wakeVideo() {
	select {
	case s.vwake <- struct{}{}:
	default:
	}
}

// videoBusy reports whether the video loop has anything to do.
func (s *Server) videoBusy() bool {
	return s.sh.streams.Load() > 0 || s.vp.queued.Load() > 0 || s.musicHotNow(s.nowNs())
}

// videoLoop drives the pacer and the sharers' feedback. It sleeps while no
// one shares and ticks every videoTick otherwise.
func (s *Server) videoLoop() {
	t := time.NewTicker(videoTick)
	t.Stop()
	running := false
	for {
		var tick <-chan time.Time
		if running {
			tick = t.C
		}
		select {
		case <-s.done:
			t.Stop()
			return
		case <-s.vwake:
			if !running {
				t.Reset(videoTick)
				running = true
			}
		case now := <-tick:
			s.videoTick(now.UnixNano())
			if !s.videoBusy() {
				t.Stop()
				running = false
			}
		}
	}
}

// videoTick sends what the pacer releases and the feedback that is due.
func (s *Server) videoTick(now int64) {
	items := s.vp.drain(now)
	for i := range items {
		s.sendVideo(items[i].to, items[i].p)
		items[i] = sendItem{}
	}
	var fb [MaxSharers]fbOut
	s.sh.mu.Lock()
	n := s.collectFeedback(now, &fb)
	s.sh.mu.Unlock()
	for i := 0; i < n; i++ {
		s.sendPayload(fb[i].to, fb[i].buf[:fb[i].n])
	}
	s.musicFeedback(now)
}

// sendVideo seals and sends one video payload to a viewer. Sealing happens
// here, at send time, so the counter order is the send order.
func (s *Server) sendVideo(to *sess, p []byte) {
	if to.state.Load() != stAdmitted {
		return
	}
	kind := kindVideo
	if p[0] == proto.MsgMusicAudioS2C {
		kind = kindMusic
	}
	s.sendPayloadKind(to, p, kind)
}
