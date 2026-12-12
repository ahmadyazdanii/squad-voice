package share

import (
	"image"
	"sync"
	"time"

	"squadvoice/internal/screen"
)

// ScreenBackend lists and captures real windows and displays with
// Windows.Graphics.Capture. On other platforms, and on Windows versions
// without capture support, Sources is empty and Open fails.
type ScreenBackend struct{}

// listed remembers the last Sources result, so that previews of a source can
// find its window or monitor handle without listing everything again.
var listed struct {
	sync.Mutex
	byID map[string]screen.Source
}

func remember(list []screen.Source) {
	m := make(map[string]screen.Source, len(list))
	for _, s := range list {
		m[s.ID] = s
	}
	listed.Lock()
	listed.byID = m
	listed.Unlock()
}

func lookup(id string) (screen.Source, bool) {
	listed.Lock()
	s, ok := listed.byID[id]
	listed.Unlock()
	if ok {
		return s, true
	}
	list, err := screen.Sources()
	if err != nil {
		return screen.Source{}, false
	}
	remember(list)
	for _, s := range list {
		if s.ID == id {
			return s, true
		}
	}
	return screen.Source{}, false
}

// Thumbnail is a small picture of a source for the picker (see
// screen.Thumbnail).
func (ScreenBackend) Thumbnail(id string, maxW, maxH int) (*image.RGBA, error) {
	s, ok := lookup(id)
	if !ok {
		return nil, ErrNoSource
	}
	return screen.Thumbnail(s, maxW, maxH)
}

// Icon is the program icon of a window source.
func (ScreenBackend) Icon(id string, size int) (*image.RGBA, error) {
	s, ok := lookup(id)
	if !ok {
		return nil, ErrNoSource
	}
	return screen.Icon(s, size)
}

// Sources lists the windows and displays that can be shared.
func (ScreenBackend) Sources() ([]SourceInfo, error) {
	list, err := screen.Sources()
	if err != nil {
		return nil, err
	}
	remember(list)
	out := make([]SourceInfo, 0, len(list))
	for _, s := range list {
		out = append(out, infoOf(s))
	}
	return out, nil
}

// Open returns the source with this id.
func (ScreenBackend) Open(id string) (Source, error) {
	list, err := screen.Sources()
	if err != nil {
		return nil, err
	}
	for _, s := range list {
		if s.ID == id {
			return &screenSource{src: s}, nil
		}
	}
	return nil, ErrNoSource
}

func infoOf(s screen.Source) SourceInfo {
	k := KindWindow
	if s.Kind == screen.KindMonitor {
		k = KindScreen
	}
	return SourceInfo{ID: s.ID, Kind: k, Name: s.Name, Exe: s.Exe, PID: s.PID, Primary: s.Primary, W: s.Width, H: s.Height}
}

type screenSource struct{ src screen.Source }

func (s *screenSource) Info() SourceInfo { return infoOf(s.src) }

// Size looks the source up again: a window can be resized while shared.
func (s *screenSource) Size() (int, int) {
	if list, err := screen.Sources(); err == nil {
		for _, c := range list {
			if c.ID == s.src.ID && c.Width > 0 && c.Height > 0 {
				s.src.Width, s.src.Height = c.Width, c.Height
				break
			}
		}
	}
	return s.src.Width, s.src.Height
}

func (s *screenSource) Start(o CaptureOptions, h CaptureHandler) (Capture, error) {
	c, err := screen.Start(s.src, screen.Options{MaxW: o.MaxW, MaxH: o.MaxH, FPS: o.FPS, Cursor: o.Cursor},
		screen.Handler{
			OnFrame: func(f *screen.Frame) {
				h.OnFrame(&Frame{W: f.Width, H: f.Height, Repeat: f.Repeat, Captured: f.Captured, GPU: f})
			},
			OnState: h.OnState,
		})
	if err != nil {
		return nil, err
	}
	return screenCapture{c}, nil
}

type screenCapture struct{ *screen.Capturer }

func (c screenCapture) Size() (int, int)       { return c.OutputSize() }
func (c screenCapture) Device() *screen.Device { return c.Capturer.Device() }

// SyntheticBackend offers generated pictures instead of a real screen, for
// tests and benchmarks. The encoder gets CPU frames, so with no GPU device it
// always uses the software encoder.
type SyntheticBackend struct {
	// Sources are the sources to offer; empty gives one 1280x720 source.
	Infos []SourceInfo
	// Hook, if set, sees each opened source (tests drive it).
	Hook func(*SyntheticSource)
}

// Sources lists the synthetic sources.
func (b SyntheticBackend) Sources() ([]SourceInfo, error) {
	if len(b.Infos) == 0 {
		return []SourceInfo{{ID: "synthetic:1", Kind: KindScreen, Name: "Test pattern", W: 1280, H: 720}}, nil
	}
	return b.Infos, nil
}

// Open opens a synthetic source.
func (b SyntheticBackend) Open(id string) (Source, error) {
	list, _ := b.Sources()
	for _, in := range list {
		if in.ID == id {
			s := NewSyntheticSource(in)
			if b.Hook != nil {
				b.Hook(s)
			}
			return s, nil
		}
	}
	return nil, ErrNoSource
}

// SyntheticSource generates test pictures on a timer.
type SyntheticSource struct {
	info SourceInfo

	mu     sync.Mutex
	w, h   int
	static bool
	ender  func()
}

// NewSyntheticSource returns a source of the given size.
func NewSyntheticSource(info SourceInfo) *SyntheticSource {
	if info.W <= 0 || info.H <= 0 {
		info.W, info.H = 1280, 720
	}
	return &SyntheticSource{info: info, w: info.W &^ 1, h: info.H &^ 1}
}

// Info describes the source.
func (s *SyntheticSource) Info() SourceInfo { return s.info }

// Size is the current picture size.
func (s *SyntheticSource) Size() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w, s.h
}

// SetSize resizes the source like a user resizing a shared window: a running
// capture then delivers pictures of the new size.
func (s *SyntheticSource) SetSize(w, h int) {
	s.mu.Lock()
	s.w, s.h = w&^1, h&^1
	s.mu.Unlock()
}

// SetStatic freezes the picture; the capture then marks every frame after the
// first as a repeat, like a static desktop.
func (s *SyntheticSource) SetStatic(on bool) {
	s.mu.Lock()
	s.static = on
	s.mu.Unlock()
}

// End makes a running capture report that the source ended (a closed window).
func (s *SyntheticSource) End() {
	s.mu.Lock()
	f := s.ender
	s.mu.Unlock()
	if f != nil {
		f()
	}
}

// Start begins generating frames at o.FPS; Cursor is ignored.
func (s *SyntheticSource) Start(o CaptureOptions, h CaptureHandler) (Capture, error) {
	sw, sh := s.Size()
	w, hh := screen.FitSize(sw, sh, o.MaxW, o.MaxH)
	c := &syntheticCapture{src: s, opts: o, w: w, h: hh, stop: make(chan struct{}), done: make(chan struct{})}
	s.mu.Lock()
	s.ender = func() {
		if h.OnState != nil {
			h.OnState(screen.StateEnded, nil)
		}
	}
	s.mu.Unlock()
	go c.run(min(max(o.FPS, 1), 60), h)
	return c, nil
}

type syntheticCapture struct {
	src        *SyntheticSource
	opts       CaptureOptions
	mu         sync.Mutex
	w, h       int
	stop, done chan struct{}
}

func (c *syntheticCapture) Size() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.w, c.h
}

func (c *syntheticCapture) Device() *screen.Device { return nil }

func (c *syntheticCapture) Stop() {
	select {
	case <-c.stop:
	default:
		close(c.stop)
	}
	<-c.done
}

func (c *syntheticCapture) run(fps int, h CaptureHandler) {
	defer close(c.done)
	tk := time.NewTicker(time.Second / time.Duration(fps))
	defer tk.Stop()
	g := screen.NewSyntheticSource(c.w, c.h)
	var buf []byte
	for n := 0; ; n++ {
		select {
		case <-c.stop:
			return
		case <-tk.C:
		}
		sw, sh := c.src.Size()
		if w, hh := screen.FitSize(sw, sh, c.opts.MaxW, c.opts.MaxH); w != g.W || hh != g.H {
			g = screen.NewSyntheticSource(w, hh)
			c.mu.Lock()
			c.w, c.h = w, hh
			c.mu.Unlock()
		}
		c.src.mu.Lock()
		g.Static = c.src.static
		c.src.mu.Unlock()
		buf = g.Fill(buf, n)
		h.OnFrame(&Frame{W: g.W, H: g.H, Captured: time.Now(), NV12: buf, Repeat: g.Static && n > 0})
	}
}
