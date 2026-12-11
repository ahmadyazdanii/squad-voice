package vstream

import (
	"encoding/binary"
	"testing"
	"time"
)

// FuzzAssembler decodes the input into a stream of arbitrary packets (and
// polls) and checks that the assembler never panics, stays within its
// bounds, and obeys the decoding chain rule for everything it delivers.
func FuzzAssembler(f *testing.F) {
	// Seeds: a clean stream, a stream with a gap, garbage headers.
	var clean []byte
	p := NewPacketizer(1)
	for i := 0; i < 4; i++ {
		pk, _ := p.Packetize(nil, payload(i, 2500), i == 0, uint32(i))
		for _, q := range pk {
			clean = append(clean, encodeFuzz(q, 5)...)
		}
	}
	f.Add(clean)
	f.Add(clean[:len(clean)/2])
	f.Add([]byte{})
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	f.Add(append(encodeFuzz(Packet{Stream: 9, Seq: 65535, Frame: 65535, Frags: 1, Flags: FlagKeyframe, Data: []byte{1}}, 1), clean...))

	f.Fuzz(func(t *testing.T, data []byte) {
		a := NewAssembler()
		now := t0
		var prev uint16
		haveDelivered := false
		for len(data) >= fuzzHeader {
			pk, dt, poll, n := decodeFuzz(data)
			data = data[n:]
			now = now.Add(dt)
			if poll {
				fb := a.Poll(now)
				if len(fb.Nacks) > MaxNacks || len(fb.GaveUp) > 64 {
					t.Fatalf("feedback too large: %d nacks, %d gave up", len(fb.Nacks), len(fb.GaveUp))
				}
				continue
			}
			for _, fr := range a.Push(pk, now) {
				if len(fr.Data) == 0 || len(fr.Data) > MaxFrameBytes {
					t.Fatalf("bad frame size %d", len(fr.Data))
				}
				if haveDelivered && fr.Num != prev+1 && !fr.Key {
					t.Fatalf("delta frame %d after %d", fr.Num, prev)
				}
				if !haveDelivered && !fr.Key {
					t.Fatalf("first delivery %d is not a keyframe", fr.Num)
				}
				prev, haveDelivered = fr.Num, true
			}
			st := a.Stats(now)
			if st.InFlight > MaxFramesInFlight || st.Buffered > MaxBuffered || st.Missing > maxMissing {
				t.Fatalf("bounds exceeded: %+v", st)
			}
		}
	})
}

const fuzzHeader = 16

// encodeFuzz serialises a packet: stream, seq, frame, frag, frags, flags, ts,
// delay in ms, data length (1 byte, so payloads are truncated to 255 bytes).
func encodeFuzz(p Packet, delayMs byte) []byte {
	b := make([]byte, fuzzHeader)
	b[0] = p.Stream
	binary.BigEndian.PutUint16(b[1:], p.Seq)
	binary.BigEndian.PutUint16(b[3:], p.Frame)
	binary.BigEndian.PutUint16(b[5:], p.Frag)
	binary.BigEndian.PutUint16(b[7:], p.Frags)
	b[9] = p.Flags
	b[10] = byte(p.TS)
	b[11] = delayMs
	b[12] = byte(min(len(p.Data), 255))
	b[13] = 0
	return append(b, p.Data[:min(len(p.Data), 255)]...)
}

func decodeFuzz(b []byte) (pk Packet, dt time.Duration, poll bool, n int) {
	pk = Packet{
		Stream: b[0],
		Seq:    binary.BigEndian.Uint16(b[1:]),
		Frame:  binary.BigEndian.Uint16(b[3:]),
		Frag:   binary.BigEndian.Uint16(b[5:]),
		Frags:  binary.BigEndian.Uint16(b[7:]),
		Flags:  b[9],
		TS:     uint32(b[10]),
	}
	dt = time.Duration(b[11]) * time.Millisecond * 4
	poll = b[13]&1 == 1
	n = fuzzHeader
	dl := int(b[12])
	if rest := len(b) - n; dl > rest {
		dl = rest
	}
	pk.Data = b[n : n+dl]
	if dl == 0 && b[12] != 0 {
		pk.Data = nil
	}
	n += dl
	return pk, dt, poll, n
}
