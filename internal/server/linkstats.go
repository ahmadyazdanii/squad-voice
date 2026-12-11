package server

import (
	"math"
	"sync"
	"time"

	"squadvoice/internal/proto"
)

// jitterEst is the RFC 3550 interarrival jitter of one client's voice uplink.
// Voice frames are 20 ms apart while someone talks, so the deviation of the
// arrival spacing from 20 ms per sequence step is the jitter. Spacing across
// a talkspurt boundary is skipped because silence legitimately delays it.
// It never allocates; the mutex is only contended if a client's voice arrives
// on two sockets at once.
type jitterEst struct {
	mu      sync.Mutex
	prevSeq uint16
	prevAt  int64
	valid   bool
	jit     float64 // ms
}

const frameNs = 20 * int64(time.Millisecond)

func (j *jitterEst) observe(seq uint16, last bool, nowNs int64) {
	j.mu.Lock()
	if j.valid {
		if d := int64(int16(seq - j.prevSeq)); d > 0 {
			dev := math.Abs(float64(nowNs-j.prevAt-d*frameNs)) / 1e6
			if dev < 300 {
				j.jit += (dev - j.jit) / 16
			}
			j.prevSeq, j.prevAt = seq, nowNs
		}
		// d <= 0: reordered or duplicate, keep the newest as the reference
	} else {
		j.prevSeq, j.prevAt = seq, nowNs
	}
	j.valid = !last
	j.mu.Unlock()
}

func (j *jitterEst) ms() uint16 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return uint16(min(math.Round(j.jit), 65535))
}

// sendLinkStats tells every admitted user how its uplink looks from here.
func (s *Server) sendLinkStats(now time.Time) {
	var buf [proto.LinkStatsLen]byte
	for _, sc := range *s.room.Load() {
		ls := proto.LinkStats{LossPercent: proto.LinkLossUnknown, JitterMs: sc.upJit.ms()}
		if pct, ok := sc.uplinkLoss(now); ok {
			ls.LossPercent = uint8(min(pct, 100))
		}
		s.sendPayload(sc, proto.AppendLinkStats(buf[:0], ls))
	}
}
