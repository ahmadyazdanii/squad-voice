package vstream

import (
	"bytes"
	"errors"
)

// Errors returned by Packetizer.Packetize.
var (
	// ErrEmptyFrame is returned for a zero length access unit.
	ErrEmptyFrame = errors.New("vstream: empty frame")
	// ErrFrameTooLarge is returned for an access unit above MaxFrameBytes.
	ErrFrameTooLarge = errors.New("vstream: frame too large")
)

type historySlot struct {
	pkt  Packet // pkt.Data aliases buf
	buf  []byte
	used bool
}

// Packetizer splits encoded access units into packets and remembers the last
// HistorySize packets so they can be retransmitted on request.
type Packetizer struct {
	stream uint8
	seq    uint16
	frame  uint16
	hist   [HistorySize]historySlot
}

// NewPacketizer returns a packetizer for the given stream epoch.
func NewPacketizer(stream uint8) *Packetizer {
	return &Packetizer{stream: stream}
}

// Stream returns the current stream epoch.
func (p *Packetizer) Stream() uint8 { return p.stream }

// Restart switches to a new stream epoch (for example after an encoder
// restart). Sequence and frame counters continue; the retransmission history
// is cleared because old packets belong to the previous epoch.
func (p *Packetizer) Restart(stream uint8) {
	p.stream = stream
	for i := range p.hist {
		p.hist[i].used = false
	}
}

// Packetize splits au into packets and appends them to dst. The Data of the
// returned packets aliases au (no copy), so au must stay unchanged until the
// packets have been sent. Copies are kept internally for retransmission.
func (p *Packetizer) Packetize(dst []Packet, au []byte, key bool, ts uint32) ([]Packet, error) {
	if len(au) == 0 {
		return dst, ErrEmptyFrame
	}
	if len(au) > MaxFrameBytes {
		return dst, ErrFrameTooLarge
	}
	frags := (len(au) + MaxChunk - 1) / MaxChunk
	var flags uint8
	if key {
		flags = FlagKeyframe
	}
	for i := 0; i < frags; i++ {
		lo := i * MaxChunk
		hi := min(lo+MaxChunk, len(au))
		pkt := Packet{
			Stream: p.stream,
			Seq:    p.seq,
			Frame:  p.frame,
			Frag:   uint16(i),
			Frags:  uint16(frags),
			Flags:  flags,
			TS:     ts,
			Data:   au[lo:hi:hi],
		}
		p.remember(pkt)
		dst = append(dst, pkt)
		p.seq++
	}
	p.frame++
	return dst, nil
}

func (p *Packetizer) remember(pkt Packet) {
	s := &p.hist[int(pkt.Seq)%HistorySize]
	s.buf = append(s.buf[:0], pkt.Data...)
	s.pkt = pkt
	s.pkt.Data = s.buf
	s.used = true
}

// Retransmit appends copies of the stored packets for seqs to dst, flagged
// FlagRetransmit. Unknown or already overwritten sequence numbers are
// ignored. The returned packets own their data.
func (p *Packetizer) Retransmit(dst []Packet, seqs []uint16) []Packet {
	for _, seq := range seqs {
		s := &p.hist[int(seq)%HistorySize]
		if !s.used || s.pkt.Seq != seq {
			continue
		}
		pkt := s.pkt
		pkt.Flags |= FlagRetransmit
		pkt.Data = bytes.Clone(s.buf)
		dst = append(dst, pkt)
	}
	return dst
}
