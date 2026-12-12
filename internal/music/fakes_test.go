package music

import (
	"math"
	"sync"
	"time"

	"squadvoice/internal/codec"
	"squadvoice/internal/media"
	"squadvoice/internal/proto"
)

// fakeLink records what a player sends.
type fakeLink struct {
	mu      sync.Mutex
	up      bool
	states  []proto.MusicState
	metas   []proto.MusicMeta
	audio   [][]byte
	dropAll bool
	// hook sees every meta message before it is recorded; false drops it.
	hook func(proto.MusicMeta) bool
}

func newLink() *fakeLink { return &fakeLink{up: true} }

func (l *fakeLink) Connected() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.up }
func (l *fakeLink) setUp(v bool)    { l.mu.Lock(); l.up = v; l.mu.Unlock() }
func (l *fakeLink) SendMusicState(s proto.MusicState) error {
	l.mu.Lock()
	l.states = append(l.states, s)
	l.mu.Unlock()
	return nil
}
func (l *fakeLink) SendMusicMeta(m proto.MusicMeta) error {
	l.mu.Lock()
	m.Data = append([]byte(nil), m.Data...)
	if l.hook != nil && !l.hook(m) {
		l.mu.Unlock()
		return nil
	}
	l.metas = append(l.metas, m)
	l.mu.Unlock()
	return nil
}
func (l *fakeLink) SendMusicAudioPayload(p []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.up {
		return ErrNoCapture
	}
	l.audio = append(l.audio, append([]byte(nil), p...))
	return nil
}
func (l *fakeLink) seqs() []uint16 {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []uint16
	for _, p := range l.audio {
		if h, _, err := proto.ParseMusicAudioC2S(p); err == nil {
			out = append(out, h.Seq)
		}
	}
	return out
}
func (l *fakeLink) counts() (states, metas, audio int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.states), len(l.metas), len(l.audio)
}

// fakeCapture is a source the test drives by hand.
type fakeCapture struct {
	onFrame func(Frame)
	onEnd   func(error)
	stopped bool
	pid     uint32
}

func (c *fakeCapture) Stop() { c.stopped = true }

func fakeStart(c **fakeCapture) StartCapture {
	return func(pid uint32, onFrame func(Frame), onEnd func(error)) (Capture, error) {
		*c = &fakeCapture{onFrame: onFrame, onEnd: onEnd, pid: pid}
		return *c, nil
	}
}

// sine fills a stereo frame with a tone (left and right differ).
func sine(buf []float32, frame int, amp float64) []float32 {
	for j := 0; j < codec.FrameSamples; j++ {
		t := float64(frame*codec.FrameSamples+j) / codec.SampleRate
		buf[2*j] = float32(amp * math.Sin(2*math.Pi*440*t))
		buf[2*j+1] = float32(amp * math.Sin(2*math.Pi*660*t))
	}
	return buf
}

func silence(buf []float32) []float32 { clear(buf); return buf }

func rms(b []float32) float64 {
	var s float64
	for _, v := range b {
		s += float64(v) * float64(v)
	}
	return math.Sqrt(s / float64(max(len(b), 1)))
}

// fakeMedia answers with a settable track.
type fakeMedia struct {
	mu    sync.Mutex
	track media.Track
	err   error
	cmds  []media.Command
	calls int
	arts  int
}

func (m *fakeMedia) Now(exe string, art bool) (media.Track, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	t := m.track
	if art {
		m.arts++
	} else {
		t.Art = nil
	}
	return t, m.err
}
func (m *fakeMedia) Control(exe string, c media.Command) error {
	m.mu.Lock()
	m.cmds = append(m.cmds, c)
	m.mu.Unlock()
	return nil
}
func (m *fakeMedia) Close() {}
func (m *fakeMedia) set(t media.Track, err error) {
	m.mu.Lock()
	m.track, m.err = t, err
	m.mu.Unlock()
}

func waitFor(f func() bool) bool {
	for i := 0; i < 400; i++ {
		if f() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}
