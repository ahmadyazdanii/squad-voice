package share

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/screen"
	"squadvoice/internal/vcodec"
)

// fakeClock runs with real time and can be pushed forward: tests jump over
// seconds of capture time while the pacer still drains in real time.
type fakeClock struct {
	start time.Time
	off   atomic.Int64
}

func newClock() *fakeClock { return &fakeClock{start: time.Now()} }

func (c *fakeClock) Now() time.Time {
	return c.start.Add(time.Since(c.start) + time.Duration(c.off.Load()))
}
func (c *fakeClock) Advance(d time.Duration) { c.off.Add(int64(d)) }

// fakeLink records what the sharer and viewer send.
type fakeLink struct {
	mu        sync.Mutex
	states    []proto.ShareState
	payloads  [][]byte
	audio     [][]byte
	watches   []bool
	feedbacks []proto.ViewerFeedback
	rtt       time.Duration
	down      atomic.Bool // not connected
}

func (l *fakeLink) SendShareState(s proto.ShareState) error {
	if l.down.Load() {
		return errors.New("down")
	}
	l.mu.Lock()
	l.states = append(l.states, s)
	l.mu.Unlock()
	return nil
}

func (l *fakeLink) SendVideoPayload(p []byte) error {
	if l.down.Load() {
		return errors.New("down")
	}
	l.mu.Lock()
	l.payloads = append(l.payloads, p)
	l.mu.Unlock()
	return nil
}

func (l *fakeLink) SendWatch(_ uint8, on bool) error {
	l.mu.Lock()
	l.watches = append(l.watches, on)
	l.mu.Unlock()
	return nil
}

func (l *fakeLink) SendViewerFeedback(f proto.ViewerFeedback) error {
	f.Nacks = append([]uint16(nil), f.Nacks...)
	l.mu.Lock()
	l.feedbacks = append(l.feedbacks, f)
	l.mu.Unlock()
	return nil
}

func (l *fakeLink) RTT() time.Duration { return l.rtt }
func (l *fakeLink) Connected() bool    { return !l.down.Load() }

func (l *fakeLink) lastState() (proto.ShareState, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.states) == 0 {
		return proto.ShareState{}, false
	}
	return l.states[len(l.states)-1], true
}

func (l *fakeLink) videos() (hs []proto.VideoHeader) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, p := range l.payloads {
		h, _, err := proto.ParseVideoC2S(p)
		if err == nil {
			hs = append(hs, h)
		}
	}
	return hs
}

// fakeEncoder returns an access unit of auBytes per picture. The first byte
// of an AU is 0x65 for a keyframe and 0x41 otherwise.
type fakeEncoder struct {
	mu          sync.Mutex
	w, h        int
	auBytes     int
	keyPending  bool
	pics        int
	keys        int
	bitrates    []int
	closed      bool
	sawKeyReqs  int
	failEncodes atomic.Bool
}

func (e *fakeEncoder) Info() vcodec.EncoderInfo { return vcodec.EncoderInfo{Name: "fake"} }
func (e *fakeEncoder) RequestKeyframe() {
	e.mu.Lock()
	e.keyPending = true
	e.sawKeyReqs++
	e.mu.Unlock()
}
func (e *fakeEncoder) SetBitrate(bps int) error {
	e.mu.Lock()
	e.bitrates = append(e.bitrates, bps)
	e.mu.Unlock()
	return nil
}
func (e *fakeEncoder) Close() { e.mu.Lock(); e.closed = true; e.mu.Unlock() }
func (e *fakeEncoder) EncodeNV12(nv12 []byte, ts time.Duration) ([]vcodec.Packet, error) {
	if e.failEncodes.Load() {
		return nil, errors.New("encode failed")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	key := e.keyPending || e.pics == 0
	e.keyPending = false
	e.pics++
	au := make([]byte, e.auBytes)
	au[0] = 0x41
	if key {
		au[0] = 0x65
		e.keys++
	}
	return []vcodec.Packet{{Data: au, Keyframe: key, Timestamp: ts}}, nil
}
func (e *fakeEncoder) EncodeFrame(*screen.Frame, time.Duration) ([]vcodec.Packet, error) {
	return nil, errors.New("no gpu frames in tests")
}
func (e *fakeEncoder) counts() (pics, keys int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.pics, e.keys
}

type encoders struct {
	mu   sync.Mutex
	list []*fakeEncoder
	size int
}

func (es *encoders) factory(c vcodec.EncoderConfig) (Encoder, error) {
	e := &fakeEncoder{w: c.Width, h: c.Height, auBytes: es.size}
	es.mu.Lock()
	es.list = append(es.list, e)
	es.mu.Unlock()
	return e, nil
}

func (es *encoders) last() *fakeEncoder {
	es.mu.Lock()
	defer es.mu.Unlock()
	return es.list[len(es.list)-1]
}

func (es *encoders) count() int {
	es.mu.Lock()
	defer es.mu.Unlock()
	return len(es.list)
}

// fakeSource is a source whose frames the test delivers by hand, standing in
// for the capture thread.
type fakeSource struct {
	mu      sync.Mutex
	w, h    int
	h_      CaptureHandler
	starts  []CaptureOptions
	stops   int
	failing bool
}

func (s *fakeSource) Info() SourceInfo {
	return SourceInfo{ID: "fake", Name: "Fake window", W: s.w, H: s.h}
}
func (s *fakeSource) Size() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w, s.h
}
func (s *fakeSource) resize(w, h int) { s.mu.Lock(); s.w, s.h = w, h; s.mu.Unlock() }

func (s *fakeSource) Start(o CaptureOptions, h CaptureHandler) (Capture, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failing {
		return nil, errors.New("capture failed")
	}
	s.starts = append(s.starts, o)
	s.h_ = h
	w, hh := screen.FitSize(s.w, s.h, o.MaxW, o.MaxH)
	return &fakeCapture{src: s, w: w, h: hh}, nil
}

type fakeCapture struct {
	src  *fakeSource
	w, h int
}

func (c *fakeCapture) Stop()                  { c.src.mu.Lock(); c.src.stops++; c.src.mu.Unlock() }
func (c *fakeCapture) Size() (int, int)       { return c.w, c.h }
func (c *fakeCapture) Device() *screen.Device { return nil }

func (s *fakeSource) handler() CaptureHandler {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.h_
}

func (s *fakeSource) startCount() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.starts) }

// frame delivers one NV12 picture of the size the capture reports.
func (s *fakeSource) frame(w, h int, repeat bool) {
	s.handler().OnFrame(&Frame{W: w, H: h, Repeat: repeat, NV12: make([]byte, w*h*3/2), Captured: time.Now()})
}

func waitUntil(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func (l *fakeLink) SendShareAudioPayload(p []byte) error {
	if l.down.Load() {
		return errors.New("down")
	}
	l.mu.Lock()
	l.audio = append(l.audio, append([]byte(nil), p...))
	l.mu.Unlock()
	return nil
}

// audioPackets parses the share sound sent so far.
func (l *fakeLink) audioPackets() (hs []proto.ShareAudioHeader, opus [][]byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, p := range l.audio {
		if h, o, err := proto.ParseShareAudioC2S(p); err == nil {
			hs = append(hs, h)
			opus = append(opus, o)
		}
	}
	return hs, opus
}
