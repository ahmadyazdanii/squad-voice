package client

import (
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/pairframe"
	"squadvoice/internal/proto"
)

// Pairwise channels over the forwarder. A channel is an e2e.PairChannel (Noise
// IK or KK); the forwarder relays its bytes as opaque datagrams, which can be
// lost, duplicated and reordered. This file frames the bytes, splits a sealed
// message into datagrams, and puts them together again.
//
// The layout of the opaque bytes is in internal/pairframe.
const (
	kindHS1   = pairframe.HS1
	kindHS2   = pairframe.HS2
	kindData  = pairframe.Data
	kindHello = pairframe.Hello
)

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
	// The room name over this channel (docs/14, 14.14): the version the repeats
	// are of, the version the peer showed it holds, and when the next answer to
	// a name may go.
	nameOf, nameHave uint32
	name             sched
	nameAck          time.Time
	// Receiving.
	in pairframe.Joiner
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
	out, err := pairframe.Split(ct, p.nextMsg+1)
	if err != nil {
		return nil, err
	}
	p.nextMsg++
	return out, nil
}

// feed takes one kindData payload (after its kind byte) and returns the sealed
// message once all its fragments have arrived.
func (p *pairLink) feed(b []byte, now time.Time) (ct []byte, ok bool) { return p.in.Feed(b, now) }

// framePair prefixes a kind byte to a handshake message.
func framePair(kind byte, body []byte) []byte { return pairframe.Frame(kind, body) }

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
