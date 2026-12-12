package music

import (
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/codec"
	"squadvoice/internal/jitter"
	"squadvoice/internal/proto"
)

// Listener plays the music of the room: it decodes the frames, smooths their
// timing in a jitter buffer that prefers smoothness over delay (250 to 400 ms)
// and conceals what could not be repaired. Lost frames are first asked for
// again (DueNacks); the codec has no in-band FEC at music rates, so what stays
// missing is concealed (PLC). Push and DueNacks are called from the network
// goroutine, Pop from the render thread.
type Listener struct {
	dec *codec.MusicDecoder
	buf *jitter.Buffer
	now func() time.Time

	decReset atomic.Bool // the render thread resets the decoder before its next Pop
	epoch    atomic.Int32
	rx       atomic.Uint64
	lastRx   atomic.Int64 // unix nanos of the last frame
	ended    atomic.Bool  // the last frame ended its run (DTX)

	mu   sync.Mutex // the gap tracker
	gaps gaps
	nack uint64 // frames asked for
}

// Jitter buffer bounds of the music, in 20 ms frames.
const (
	MinTargetFrames = 13 // 260 ms
	MaxTargetFrames = 20 // 400 ms
	// flowWindow: music counts as flowing for this long after its last frame.
	flowWindow = 400 * time.Millisecond
)

// NewListener returns a listener; now defaults to time.Now.
func NewListener(now func() time.Time) (*Listener, error) {
	dec, err := codec.NewMusicDecoder()
	if err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	l := &Listener{dec: dec, now: now}
	l.buf = jitter.NewWith(dec, jitter.Config{
		FrameLen: codec.MusicFrameValues, MaxPacket: codec.MaxMusicPacketBytes,
		MinTarget: MinTargetFrames, MaxTarget: MaxTargetFrames, BaseMs: 250,
	})
	l.epoch.Store(-1)
	return l, nil
}

// Reset drops everything (the music ended or the session did).
func (l *Listener) Reset() {
	l.epoch.Store(-1)
	l.buf.Reset()
	l.decReset.Store(true)
	l.ended.Store(true)
	l.mu.Lock()
	l.gaps.reset()
	l.mu.Unlock()
}

// Push hands a received frame to the listener. A frame of another stream epoch
// than the current one starts over (new music, or a restart of the encoder).
func (l *Listener) Push(h proto.MusicAudioHeader, opus []byte) {
	at := l.now()
	if int32(h.Epoch) != l.epoch.Load() {
		l.epoch.Store(int32(h.Epoch))
		l.buf.Reset()
		l.decReset.Store(true)
		l.mu.Lock()
		l.gaps.reset()
		l.mu.Unlock()
	}
	l.rx.Add(1)
	l.lastRx.Store(at.UnixNano())
	l.ended.Store(h.DTX())
	l.mu.Lock()
	l.gaps.see(h.Seq, at.UnixNano())
	l.mu.Unlock()
	var flags byte
	if h.DTX() {
		flags = jitter.FlagLast
	}
	l.buf.Push(h.Seq, flags, opus, at)
}

// DueNacks appends to dst (up to its capacity) the sequence numbers that
// should be asked for now, and returns the epoch they belong to. It does not
// allocate when dst has room.
func (l *Listener) DueNacks(dst []uint16) (epoch uint8, out []uint16) {
	l.mu.Lock()
	out = l.gaps.due(dst, l.now().UnixNano())
	l.nack += uint64(len(out) - len(dst))
	l.mu.Unlock()
	return uint8(l.epoch.Load()), out
}

// Pop fills out (codec.MusicFrameValues interleaved stereo samples) with the
// next 20 ms and reports whether there is sound in it. Without sound out is
// zeroed. It does not allocate.
func (l *Listener) Pop(out []float32) bool {
	if l.decReset.Swap(false) {
		l.dec.Reset()
	}
	return l.buf.Pop(out).Active()
}

// Flowing reports whether music frames are arriving (the last run did not end
// and a frame came within 400 ms).
func (l *Listener) Flowing() bool {
	return !l.ended.Load() && l.now().UnixNano()-l.lastRx.Load() < int64(flowWindow)
}

// Stats is a snapshot of a listener.
type Stats struct {
	Frames uint64
	Jitter jitter.Stats
	// Asked is how many frames were asked for again, Missing how many are
	// still missing.
	Asked   uint64
	Missing int
	Flowing bool
}

// Stats returns a snapshot.
func (l *Listener) Stats() Stats {
	l.mu.Lock()
	asked, missing := l.nack, l.gaps.pending()
	l.mu.Unlock()
	return Stats{Frames: l.rx.Load(), Jitter: l.buf.Stats(), Asked: asked, Missing: missing, Flowing: l.Flowing()}
}
