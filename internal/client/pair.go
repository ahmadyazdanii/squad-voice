package client

import (
	"encoding/binary"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/proto"
)

// Pairwise channels over the forwarder. A channel is an e2e.PairChannel (Noise
// IK or KK); the forwarder relays its bytes as opaque datagrams, which can be
// lost, duplicated and reordered. This file frames the bytes, splits a sealed
// message into datagrams, and puts them together again.
//
// opaque layout (what proto.MsgPairC2S carries):
//
//	kindHS1   | noise message 1
//	kindHS2   | noise message 2
//	kindData  | msgNo(2 BE) | index(1) | count(1) | chunk       one fragment of a sealed message
//	kindHello                                                     "start a new handshake with me"
const (
	kindHS1   byte = 1
	kindHS2   byte = 2
	kindData  byte = 3
	kindHello byte = 4

	// fragChunk is the most sealed bytes in one fragment; it keeps every
	// datagram well inside proto.MaxPairOpaque.
	fragChunk = 1000
	// maxFrags bounds the fragments of one message (e2e.MaxPairPlain plus the
	// counter and tag, in fragChunk pieces).
	maxFrags = (e2e.MaxPairPlain+24+fragChunk-1)/fragChunk + 1
	// maxPartial is how many incomplete messages one channel keeps.
	maxPartial = 4
	// partialTTL is how long an incomplete message is kept.
	partialTTL = 5 * time.Second
)

// partial is a message being put together.
type partial struct {
	msgNo uint16
	count int
	got   int
	parts [maxFrags][]byte
	at    time.Time
}

// pairLink is one end of one pairwise channel with its fragment state.
type pairLink struct {
	ch        *e2e.PairChannel
	initiator bool
	kind      e2e.PairKind

	// Handshake bookkeeping. For an initiator hs1 is its first message, kept
	// for retransmission; for a responder hs1 is the message it answered and
	// hs2 the answer, kept to repeat it for a retransmitted first message.
	hs1, hs2 []byte
	tries    int
	at       time.Time

	// Sending.
	nextMsg uint16
	// boot marks the host's end of a bootstrap channel (see onHS1Locked).
	boot bool
	// Receiving.
	parts []*partial
}

func newPairLink(ch *e2e.PairChannel, kind e2e.PairKind, initiator bool) *pairLink {
	return &pairLink{ch: ch, kind: kind, initiator: initiator}
}

// fragments seals plain and splits the result into datagram payloads.
func (p *pairLink) fragments(plain []byte) ([][]byte, error) {
	ct, err := p.ch.Seal(plain)
	if err != nil {
		return nil, err
	}
	count := (len(ct) + fragChunk - 1) / fragChunk
	if count == 0 || count > maxFrags || count > 255 {
		return nil, e2e.ErrTooLarge
	}
	p.nextMsg++
	out := make([][]byte, 0, count)
	for i := 0; i < count; i++ {
		lo, hi := i*fragChunk, min((i+1)*fragChunk, len(ct))
		f := make([]byte, 0, 5+hi-lo)
		f = append(f, kindData)
		f = binary.BigEndian.AppendUint16(f, p.nextMsg)
		f = append(f, byte(i), byte(count))
		out = append(out, append(f, ct[lo:hi]...))
	}
	return out, nil
}

// feed takes one kindData payload (after its kind byte) and returns the sealed
// message once all its fragments have arrived.
func (p *pairLink) feed(b []byte, now time.Time) (ct []byte, ok bool) {
	if len(b) < 4 || len(b) > 4+fragChunk {
		return nil, false
	}
	msgNo, idx, count := binary.BigEndian.Uint16(b), int(b[2]), int(b[3])
	if count == 0 || count > maxFrags || idx >= count || len(b) == 4 {
		return nil, false
	}
	if count == 1 {
		return b[4:], true
	}
	// Drop what is too old, then find or start this message.
	live := p.parts[:0]
	for _, pt := range p.parts {
		if now.Sub(pt.at) < partialTTL {
			live = append(live, pt)
		}
	}
	p.parts = live
	var pt *partial
	for _, c := range p.parts {
		if c.msgNo == msgNo {
			pt = c
		}
	}
	if pt == nil {
		if len(p.parts) >= maxPartial {
			p.parts = p.parts[1:]
		}
		pt = &partial{msgNo: msgNo, count: count, at: now}
		p.parts = append(p.parts, pt)
	}
	if pt.count != count || pt.parts[idx] != nil {
		return nil, false
	}
	pt.parts[idx] = append([]byte(nil), b[4:]...)
	pt.got++
	if pt.got < count {
		return nil, false
	}
	var ct2 []byte
	for i := 0; i < count; i++ {
		ct2 = append(ct2, pt.parts[i]...)
	}
	for i, c := range p.parts {
		if c == pt {
			p.parts = append(p.parts[:i], p.parts[i+1:]...)
			break
		}
	}
	return ct2, true
}

// framePair prefixes a kind byte to a handshake message.
func framePair(kind byte, body []byte) []byte {
	return append([]byte{kind}, body...)
}

// checkOpaque is the size check every incoming opaque message passes first.
func checkOpaque(op []byte) bool { return len(op) >= 1 && len(op) <= proto.MaxPairOpaque }

// sched spaces the repeats of one soft-state item (a handshake, a key, a
// member list): soon at first, then slowly, forever, because the datagrams that
// carry it can be lost and there are no acknowledgements.
type sched struct {
	n    int
	next time.Time
}

var repeatDelays = [...]time.Duration{
	300 * time.Millisecond, 700 * time.Millisecond, 1500 * time.Millisecond,
	3 * time.Second, 5 * time.Second,
}

const repeatSteady = 10 * time.Second

// due reports whether the item should be sent now.
func (c *sched) due(now time.Time) bool { return !now.Before(c.next) }

// sent records a send at now and plans the next one.
func (c *sched) sent(now time.Time) {
	d := repeatSteady
	if c.n < len(repeatDelays) {
		d = repeatDelays[c.n]
	}
	c.n++
	c.next = now.Add(d)
}

// reset makes the item due at once, starting from the short delays again.
func (c *sched) reset() { *c = sched{} }

// bucket is a token bucket for outgoing pairwise datagrams.
type bucket struct {
	tokens float64
	last   time.Time
}

const (
	pairOutRate  = 80.0
	pairOutBurst = 40.0
	// hsRate and hsBurst bound the first handshake messages processed per peer:
	// each costs public-key work.
	hsRate  = 5.0
	hsBurst = 8.0
)

func (b *bucket) take(now time.Time, rate, burst float64) bool {
	if b.last.IsZero() {
		b.tokens, b.last = burst, now
	}
	b.tokens = min(burst, b.tokens+now.Sub(b.last).Seconds()*rate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
