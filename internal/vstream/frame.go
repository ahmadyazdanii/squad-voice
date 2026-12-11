package vstream

import "time"

// frame is a frame being reassembled. Fragment i is stored at offset
// i*MaxChunk of buf and compacted once all fragments are present.
type frame struct {
	num      int64 // extended frame number
	base     int64 // extended sequence number of fragment 0
	frags    int
	got      int
	key      bool
	ts       uint32
	complete bool
	dead     bool // a packet of this frame was given up
	size     int  // total bytes, valid once complete
	last     time.Time
	have     [MaxFrags / 64]uint64
	lens     [MaxFrags]uint16
	buf      []byte
}

func (f *frame) end() int64 { return f.base + int64(f.frags) - 1 }

func (f *frame) has(i int) bool { return f.have[i>>6]&(1<<(uint(i)&63)) != 0 }

// matches reports whether p is consistent with the frame's first fragment.
func (f *frame) matches(p *Packet, base int64) bool {
	return f.frags == int(p.Frags) && f.key == p.Keyframe() && f.ts == p.TS && f.base == base
}

func (f *frame) add(i int, d []byte) {
	copy(f.buf[i*MaxChunk:], d)
	f.lens[i] = uint16(len(d))
	f.have[i>>6] |= 1 << (uint(i) & 63)
	f.got++
}

// finish compacts the fragments into one contiguous byte range.
func (f *frame) finish() {
	off := 0
	for i := 0; i < f.frags; i++ {
		n := int(f.lens[i])
		if src := i * MaxChunk; src != off {
			copy(f.buf[off:], f.buf[src:src+n])
		}
		off += n
	}
	f.size = off
	f.complete = true
}

// roundedSize is the buffer size reserved for a frame of n fragments,
// rounded up so buffers of similar frames can be reused.
func roundedSize(frags int) int {
	const step = 8 * MaxChunk
	return min((frags*MaxChunk+step-1)/step*step, MaxFrameBytes)
}

func (a *Assembler) getBuf(n int) []byte {
	for i, b := range a.freeBufs {
		if c := cap(b); c >= n && c <= 2*n {
			a.freeBufs = append(a.freeBufs[:i], a.freeBufs[i+1:]...)
			a.freeBytes -= c
			return b[:c]
		}
	}
	return make([]byte, n)
}

func (a *Assembler) putBuf(b []byte) {
	if len(a.freeBufs) >= MaxFramesInFlight || a.freeBytes+cap(b) > MaxBuffered {
		return
	}
	a.freeBufs = append(a.freeBufs, b)
	a.freeBytes += cap(b)
}

func (a *Assembler) newFrame(p *Packet, num, base int64, now time.Time) *frame {
	need := roundedSize(int(p.Frags))
	if len(a.frames) >= MaxFramesInFlight || a.buffered+need > MaxBuffered {
		return nil
	}
	var f *frame
	if n := len(a.freeFrames); n > 0 {
		f = a.freeFrames[n-1]
		a.freeFrames = a.freeFrames[:n-1]
		*f = frame{}
	} else {
		f = new(frame)
	}
	f.buf = a.getBuf(need)
	a.buffered += cap(f.buf)
	f.num, f.base = num, base
	f.frags = int(p.Frags)
	f.key = p.Keyframe()
	f.ts = p.TS
	f.last = now
	pos := len(a.frames)
	for pos > 0 && a.frames[pos-1].num > num {
		pos--
	}
	a.frames = append(a.frames, nil)
	copy(a.frames[pos+1:], a.frames[pos:])
	a.frames[pos] = f
	return f
}

func (a *Assembler) find(num int64) *frame {
	for i := len(a.frames) - 1; i >= 0; i-- {
		switch f := a.frames[i]; {
		case f.num == num:
			return f
		case f.num < num:
			return nil
		}
	}
	return nil
}

// removeAt drops frames[i]. With keepBuf the buffer is handed to the caller
// (a delivered frame); otherwise it returns to the pool.
func (a *Assembler) removeAt(i int, keepBuf bool) {
	f := a.frames[i]
	a.buffered -= cap(f.buf)
	if keepBuf {
		a.release = append(a.release, f.buf)
	} else {
		a.putBuf(f.buf)
	}
	f.buf = nil
	a.frames = append(a.frames[:i], a.frames[i+1:]...)
	if len(a.freeFrames) < MaxFramesInFlight {
		a.freeFrames = append(a.freeFrames, f)
	}
}
