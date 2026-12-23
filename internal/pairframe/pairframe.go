// Package pairframe is how a pairwise channel's bytes travel in the opaque
// datagrams a forwarder carries (proto.MsgPairC2S): a kind byte in front, and
// sealed messages cut into fragments and put together again (docs/02 2.12.3).
// The member client and the owner's manage session use it.
//
//	HS1   | noise message 1
//	HS2   | noise message 2
//	Data  | msgNo(2 BE) | index(1) | count(1) | chunk       one fragment of a sealed message
//	Hello                                                     "start a new handshake with me"
package pairframe

import (
	"encoding/binary"
	"time"

	"squadvoice/internal/e2e"
)

// Kinds of an opaque pairwise message.
const (
	HS1   byte = 1
	HS2   byte = 2
	Data  byte = 3
	Hello byte = 4
)

const (
	// FragChunk is the most sealed bytes in one fragment; it keeps every
	// datagram well inside proto.MaxPairOpaque.
	FragChunk = 1000
	// MaxFrags bounds the fragments of one message (e2e.MaxPairPlain plus the
	// counter and tag, in FragChunk pieces).
	MaxFrags = (e2e.MaxPairPlain+24+FragChunk-1)/FragChunk + 1
	// maxPartial is how many incomplete messages one channel keeps.
	maxPartial = 4
	// partialTTL is how long an incomplete message is kept.
	partialTTL = 5 * time.Second
)

// Frame puts a kind byte in front of a message.
func Frame(kind byte, body []byte) []byte {
	return append([]byte{kind}, body...)
}

// Split cuts a sealed message into datagram payloads of kind Data. msgNo tells
// the fragments of one message from those of another.
func Split(ct []byte, msgNo uint16) ([][]byte, error) {
	count := (len(ct) + FragChunk - 1) / FragChunk
	if count == 0 || count > MaxFrags || count > 255 {
		return nil, e2e.ErrTooLarge
	}
	out := make([][]byte, 0, count)
	for i := 0; i < count; i++ {
		lo, hi := i*FragChunk, min((i+1)*FragChunk, len(ct))
		f := make([]byte, 0, 5+hi-lo)
		f = append(f, Data)
		f = binary.BigEndian.AppendUint16(f, msgNo)
		f = append(f, byte(i), byte(count))
		out = append(out, append(f, ct[lo:hi]...))
	}
	return out, nil
}

// partial is a message being put together.
type partial struct {
	msgNo uint16
	count int
	got   int
	parts [MaxFrags][]byte
	at    time.Time
}

// Joiner puts the fragments of one channel together. The zero value is ready.
// It is not safe for concurrent use.
type Joiner struct{ parts []*partial }

// Feed takes one Data payload (after its kind byte) and returns the sealed
// message once all its fragments have arrived.
func (p *Joiner) Feed(b []byte, now time.Time) (ct []byte, ok bool) {
	if len(b) < 4 || len(b) > 4+FragChunk {
		return nil, false
	}
	msgNo, idx, count := binary.BigEndian.Uint16(b), int(b[2]), int(b[3])
	if count == 0 || count > MaxFrags || idx >= count || len(b) == 4 {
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
