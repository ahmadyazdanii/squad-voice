package server

import (
	"slices"
	"sync/atomic"
	"time"

	"squadvoice/internal/proto"
)

// Per-stream limits and timers.
const (
	// ringSize is how many relayed packets a stream remembers for NACKs.
	ringSize = 1024
	// maxMissing bounds the uplink NACK bookkeeping of one stream.
	maxMissing = 256
	// maxUplinkGap is the largest sequence jump treated as loss; a bigger one
	// is a restart of the sequence and is not repaired.
	maxUplinkGap = ringSize

	reorderGrace     = 5 * time.Millisecond
	minNackRetry     = 40 * time.Millisecond
	missingGiveUp    = 2 * time.Second
	keyframeInterval = time.Second
	feedbackPeriod   = 500 * time.Millisecond
	feedbackMinGap   = 20 * time.Millisecond
	lossWindow       = 2 * time.Second
	lossMinPackets   = 20
	rateWindow       = 250 * time.Millisecond
	peakBuckets      = 10
	peakBucket       = 100 * time.Millisecond
	minPeakSpan      = 25 * time.Millisecond
)

// ringSlot is one remembered VideoS2C payload. Payloads are immutable once
// stored, so the pacer queues of the viewers may share them.
type ringSlot struct {
	seq uint16
	p   []byte
}

// watcher is a viewer's subscription to a stream.
type watcher struct {
	expire int64
	loss   uint8 // last loss the viewer reported (LossUnknown if none)
	lossAt int64
}

// nackState tracks a sequence number the sharer's uplink did not deliver.
type nackState struct {
	since int64 // when the gap was seen
	first int64 // when it was first NACKed (0: not yet)
	tries uint8
}

// stream is the share of one session. All fields except inBps are guarded
// by shareHub.mu.
type stream struct {
	owner  *sess
	epoch  uint8
	paused bool
	dead   bool
	// audio: the share carries sound (the ShareState says so).
	audio bool
	w, h  uint16
	fps   uint8
	// quality is the sharer's preset, informative only.
	quality uint8
	lastNs  int64

	watchers map[*sess]*watcher
	ring     [ringSize]ringSlot

	// Uplink sequence tracking.
	haveSeq  bool
	high     uint16
	missing  map[uint16]*nackState
	expected int
	received int
	winStart int64
	loss     uint8 // uplink loss of the last full window, LossUnknown if none

	// Keyframe requests and feedback pacing.
	kfWanted bool
	lastKf   int64
	lastFb   int64

	// Observed input rate, bytes per second (EWMA over rateWindow).
	inBytes int
	inStart int64
	inBps   atomic.Int64

	// Peak input rate over the last peakBuckets x peakBucket, bytes per second.
	// The pacer drains no slower than this, so a keyframe the sharer paced
	// itself is never delayed by the relay.
	pkBytes [peakBuckets]int
	pkStart int64 // start of the current bucket
	pkIdx   int
	peakBps atomic.Int64
}

func newStream(owner *sess, epoch uint8, now int64) *stream {
	st := &stream{owner: owner, lastNs: now}
	st.watchers = map[*sess]*watcher{}
	st.restart(epoch, now)
	return st
}

// restart resets everything tied to a stream epoch (a new share or an
// encoder restart): cache, uplink tracking, and the picture the viewers have.
func (st *stream) restart(epoch uint8, now int64) {
	st.epoch = epoch
	st.ring = [ringSize]ringSlot{}
	st.missing = map[uint16]*nackState{}
	st.haveSeq = false
	st.expected, st.received = 0, 0
	st.winStart = now
	st.loss = proto.LossUnknown
	st.kfWanted = len(st.watchers) > 0
}

// release drops the memory a dead stream held.
func (st *stream) release() {
	st.ring = [ringSize]ringSlot{}
	st.missing = nil
	st.watchers = nil
}

// live reports whether the share is still being refreshed by its owner.
func (st *stream) live(now int64) bool {
	return !st.dead && now-st.lastNs <= int64(shareExpiry)
}

// liveViewers counts the watchers whose subscription has not expired.
func (st *stream) liveViewers(now int64) int {
	n := 0
	for _, w := range st.watchers {
		if w.expire > now {
			n++
		}
	}
	return n
}

// track records an arriving sequence number. It reports false for a
// duplicate, which must not be forwarded again.
func (st *stream) track(seq uint16, now int64) bool {
	st.rollLoss(now)
	if !st.haveSeq {
		st.haveSeq, st.high = true, seq
		st.expected++
		st.received++
		return true
	}
	d := int(int16(seq - st.high))
	switch {
	case d > 0:
		if d > maxUplinkGap {
			clear(st.missing) // the sequence restarted: nothing to repair
			st.expected++
		} else {
			st.expected += d
			for q := st.high + 1; q != seq && len(st.missing) < maxMissing; q++ {
				st.missing[q] = &nackState{since: now}
			}
		}
		st.received++
		st.high = seq
		return true
	case d == 0:
		return false
	}
	// Older than the newest: a repair of a hole, or a duplicate.
	if _, ok := st.missing[seq]; ok {
		delete(st.missing, seq)
		return true
	}
	return st.ring[seq%ringSize].seq != seq || st.ring[seq%ringSize].p == nil
}

// rollLoss closes the loss window when it is over.
func (st *stream) rollLoss(now int64) {
	if now-st.winStart < int64(lossWindow) {
		return
	}
	if st.expected >= lossMinPackets {
		st.loss = uint8(min(100, max(0, (st.expected-st.received)*100/st.expected)))
	} else {
		st.loss = proto.LossUnknown
	}
	st.expected, st.received = 0, 0
	st.winStart = now
}

// rollRate folds the bytes seen since the last call into the input rate.
func (st *stream) rollRate(now int64) {
	dt := now - st.inStart
	if dt < int64(rateWindow) {
		return
	}
	if st.inStart != 0 {
		cur := float64(st.inBytes) * 1e9 / float64(dt)
		old := float64(st.inBps.Load())
		st.inBps.Store(int64((old + cur) / 2))
	}
	st.inBytes, st.inStart = 0, now
}

// addPeak counts n bytes arriving at now and refreshes the peak input rate:
// the highest rate of any 100 ms bucket of the last second. The newest,
// partial bucket is measured over its elapsed time (at least minPeakSpan) so
// a burst is seen at once. Callers hold shareHub.mu.
func (st *stream) addPeak(now int64, n int) {
	if st.pkStart == 0 || now-st.pkStart >= int64(peakBuckets*peakBucket) {
		st.pkBytes = [peakBuckets]int{}
		st.pkStart, st.pkIdx = now, 0
	}
	for now-st.pkStart >= int64(peakBucket) {
		st.pkStart += int64(peakBucket)
		st.pkIdx = (st.pkIdx + 1) % peakBuckets
		st.pkBytes[st.pkIdx] = 0
	}
	st.pkBytes[st.pkIdx] += n
	var peak float64
	for i, b := range st.pkBytes {
		span := peakBucket
		if i == st.pkIdx {
			span = max(time.Duration(now-st.pkStart), minPeakSpan)
		}
		peak = max(peak, float64(b)/span.Seconds())
	}
	st.peakBps.Store(int64(peak))
}

// put remembers a relayed payload. A late repair never overwrites a newer
// packet that maps to the same slot.
func (st *stream) put(seq uint16, p []byte) {
	slot := &st.ring[seq%ringSize]
	if slot.p != nil && int16(slot.seq-seq) > 0 {
		return
	}
	slot.seq, slot.p = seq, p
}

// get returns the remembered payload of seq.
func (st *stream) get(seq uint16) []byte {
	slot := &st.ring[seq%ringSize]
	if slot.p != nil && slot.seq == seq {
		return slot.p
	}
	return nil
}

// worstLoss is the loss figure reported to the sharer: the worse of the
// uplink loss measured here and what the viewers reported recently.
func (st *stream) worstLoss(now int64) uint8 {
	worst := st.loss
	for _, w := range st.watchers {
		if w.loss != proto.LossUnknown && now-w.lossAt < int64(2*lossWindow) {
			if worst == proto.LossUnknown || w.loss > worst {
				worst = w.loss
			}
		}
	}
	return worst
}

// fbOut is a SharerFeedback ready to send.
type fbOut struct {
	to  *sess
	buf [proto.FeedbackHeaderLen + 2*proto.MaxNacks]byte
	n   int
}

// collectFeedback decides, for every live stream, whether its sharer gets a
// SharerFeedback now and renders it into out. Callers hold shareHub.mu.
func (s *Server) collectFeedback(now int64, out *[MaxSharers]fbOut) int {
	n := 0
	for _, sc := range *s.room.Load() {
		st := sc.sh
		if st == nil || !st.live(now) || n == len(out) {
			continue
		}
		st.rollRate(now)
		st.rollLoss(now)
		if !st.feedbackDue(now, sc.rttMs.Load(), &out[n], s.sh.limit) {
			continue
		}
		out[n].to = sc
		n++
	}
	return n
}

// feedbackDue renders the sharer's feedback into o if one is due: at once
// when there are NACKs or an allowed keyframe request (at most every
// feedbackMinGap), otherwise every feedbackPeriod.
func (st *stream) feedbackDue(now int64, rttMs uint32, o *fbOut, limitKbps int) bool {
	sinceFb := now - st.lastFb
	if sinceFb < int64(feedbackMinGap) {
		return false
	}
	var nacks [proto.MaxNacks]uint16
	nn := st.dueNacks(now, rttMs, nacks[:0])
	key := st.kfWanted && now-st.lastKf >= int64(keyframeInterval)
	if nn == 0 && !key && sinceFb < int64(feedbackPeriod) {
		return false
	}
	var flags uint8
	if key {
		flags = proto.FeedbackKeyframe
		st.kfWanted, st.lastKf = false, now
	}
	st.commitNacks(nacks[:nn], now)
	viewers := st.liveViewers(now)
	var budget uint16
	if limitKbps > 0 && viewers > 0 {
		budget = uint16(min(limitKbps/viewers, 65535))
	}
	o.n = len(proto.AppendSharerFeedback(o.buf[:0], proto.SharerFeedback{
		Stream: st.epoch, Flags: flags, Viewers: uint8(min(viewers, 255)),
		WorstLoss: st.worstLoss(now), BudgetKbps: budget, Nacks: nacks[:nn],
	}))
	st.lastFb = now
	return true
}

// dueNacks appends (sorted, at most MaxNacks) the missing sequence numbers
// that should be NACKed now: a first time after a short reorder grace, a
// second time after max(1.5 x RTT, 40 ms).
func (st *stream) dueNacks(now int64, rttMs uint32, dst []uint16) int {
	retry := max(int64(minNackRetry), int64(rttMs)*3/2*int64(time.Millisecond))
	for q, m := range st.missing {
		due := false
		switch m.tries {
		case 0:
			due = now-m.since >= int64(reorderGrace)
		case 1:
			due = now-m.first >= retry
		}
		if due && len(dst) < proto.MaxNacks {
			dst = append(dst, q)
		}
	}
	slices.Sort(dst)
	return len(dst)
}

// commitNacks counts the NACKs just sent and forgets what is hopeless: a
// sequence number is asked for twice, then given up on.
func (st *stream) commitNacks(sent []uint16, now int64) {
	for _, q := range sent {
		m := st.missing[q]
		if m == nil {
			continue
		}
		m.tries++
		if m.first == 0 {
			m.first = now
		}
		if m.tries >= 2 {
			delete(st.missing, q)
		}
	}
	for q, m := range st.missing {
		if now-m.since > int64(missingGiveUp) {
			delete(st.missing, q)
		}
	}
}
