package share

import (
	"context"
	"errors"
	"image"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/vcodec"
	"squadvoice/internal/vstream"
)

// Viewer timing and limits.
const (
	// QueueSize is the bound of the handoff queue between the receive
	// goroutine and the viewer goroutine, in packets. When it is full the
	// oldest packets are dropped (about a second of a busy stream).
	QueueSize = 512

	// DefaultViewW and DefaultViewH are the display size bound until the UI
	// sets one.
	DefaultViewW, DefaultViewH = 1280, 720

	pollInterval     = 10 * time.Millisecond
	feedbackInterval = 500 * time.Millisecond
	watchInterval    = time.Second
	nackSpacing      = 20 * time.Millisecond // at most 50 feedbacks per second
	maxPendingNacks  = 256
	idleUIAfter      = 1500 * time.Millisecond
	idleUIPeriod     = 500 * time.Millisecond
	statsInterval    = 250 * time.Millisecond
)

// ViewerConfig configures a Viewer.
type ViewerConfig struct {
	Link   ViewerLink
	Sharer uint8
	// NewDecoder defaults to vcodec.NewDecoder.
	NewDecoder NewDecoder
	// Now defaults to time.Now.
	Now    func() time.Time
	Logger *slog.Logger
	// OnChange is called (from the viewer goroutine, never under a lock) when
	// a new picture or a state change is available. It must not block; the
	// owner coalesces it.
	OnChange func()
	// Intervals override the defaults (tests).
	PollInterval, FeedbackInterval, WatchInterval time.Duration
}

type slot struct {
	h    proto.VideoHeader
	n    int
	at   time.Time
	data [proto.MaxVideoChunk]byte
}

// Viewer watches one sharer: it receives packets (Push), repairs and
// reassembles them, decodes the pictures and keeps the newest one converted
// to RGBA for the UI (Frame). Nothing is decoded before StartViewer, and the
// decoder is closed by Stop.
type Viewer struct {
	cfg ViewerConfig
	log *slog.Logger
	now func() time.Time

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	sig    chan struct{}

	inMu    sync.Mutex
	ring    [QueueSize]slot
	head    int
	count   int
	dropped uint64

	// Owned by the viewer goroutine.
	asm      *vstream.Assembler
	dec      Decoder
	scratch  []byte // last decoded picture, packed NV12
	scW, scH int
	dirty    bool
	decKey   bool // the decoder failed: ask for a keyframe
	lastWatch,
	lastFB, lastSent time.Time
	lastStats time.Time
	nacks     []uint16
	lastConv  time.Time
	frames    uint64
	keyReqs   uint64
	decErrs   uint64
	lastPic   time.Time
	lastState ViewerState

	// Set from outside.
	maxW, maxH atomic.Int32
	ended      atomic.Bool
	paused     atomic.Bool
	resync     atomic.Bool
	keyNow     atomic.Bool  // ask for a keyframe at the next turn
	reconv     atomic.Bool  // the display bound changed: convert the last picture again
	lastCall   atomic.Int64 // unix nanos of the last Frame call

	// Published picture and stats.
	mu    sync.Mutex
	bufs  [3]*image.RGBA
	pix   [3][]byte
	held  int
	late  int // index of the newest picture, -1 none
	gen   uint64
	stats ViewerStats
	picAt time.Time

	// Poor-connection state (guarded by mu); see viewer_poor.go.
	poor      poorTracker
	losses    lossWindow
	keySince  time.Time // since when the assembler waits for a keyframe
	lossBad   bool      // sustained unrepaired loss
	quietFrom time.Time // the stream was paused/resynced until here: no stall before
	prevPause bool
}

// StartViewer opens the decoder and starts watching. It sends the first Watch
// at once.
func StartViewer(cfg ViewerConfig) (*Viewer, error) {
	if cfg.Link == nil {
		return nil, errors.New("share: Link is required")
	}
	if cfg.NewDecoder == nil {
		cfg.NewDecoder = defaultDecoder
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = pollInterval
	}
	if cfg.FeedbackInterval <= 0 {
		cfg.FeedbackInterval = feedbackInterval
	}
	if cfg.WatchInterval <= 0 {
		cfg.WatchInterval = watchInterval
	}
	dec, err := cfg.NewDecoder()
	if err != nil {
		return nil, err
	}
	v := &Viewer{cfg: cfg, log: cfg.Logger, now: cfg.Now, dec: dec, asm: vstream.NewAssembler(),
		sig: make(chan struct{}, 1), held: -1, late: -1}
	v.maxW.Store(DefaultViewW)
	v.maxH.Store(DefaultViewH)
	v.stats.LossPct = -1
	v.ctx, v.cancel = context.WithCancel(context.Background())
	v.lastCall.Store(v.now().UnixNano())
	_ = cfg.Link.SendWatch(cfg.Sharer, true)
	v.lastWatch = v.now()
	v.wg.Add(1)
	go func() { defer v.wg.Done(); v.run() }()
	return v, nil
}

// Push hands a received video fragment to the viewer. It copies the data (so
// it may be called with the receive buffer), never blocks, and drops the
// oldest queued packet when the queue is full. Packets of other sharers must
// be filtered by the caller.
func (v *Viewer) Push(h proto.VideoHeader, data []byte) {
	if len(data) == 0 || len(data) > proto.MaxVideoChunk {
		return
	}
	at := v.now()
	v.inMu.Lock()
	if v.count == QueueSize {
		v.head = (v.head + 1) % QueueSize
		v.count--
		v.dropped++
	}
	sl := &v.ring[(v.head+v.count)%QueueSize]
	sl.h, sl.n, sl.at = h, copy(sl.data[:], data), at
	v.count++
	v.inMu.Unlock()
	select {
	case v.sig <- struct{}{}:
	default:
	}
}

// SetSize sets the largest size the converted picture may have: the picture
// keeps its aspect ratio, fits inside w x h and is never scaled up. The UI
// calls it when its window changes size.
func (v *Viewer) SetSize(w, h int) {
	v.maxW.Store(int32(min(max(w, 16), 4096)))
	v.maxH.Store(int32(min(max(h, 16), 4096)))
	v.reconv.Store(true)
	v.poke()
}

// SetSharerState tells the viewer what the roster says about the sharer:
// whether it still shares and whether it is paused.
func (v *Viewer) SetSharerState(sharing, paused bool) {
	v.ended.Store(!sharing)
	v.paused.Store(paused)
	v.mu.Lock()
	if sharing && !paused {
		if v.prevPause {
			v.quietFrom = v.now() // a stall is measured from the resume
		}
	} else {
		v.poor.reset()
		v.losses.reset()
		v.lossBad = false
	}
	v.prevPause = paused || !sharing
	v.mu.Unlock()
	v.poke()
}

// Resync starts over after a reconnect: the assembler forgets its state, the
// decoder is reset, Watch is sent again and a keyframe is requested.
func (v *Viewer) Resync() {
	v.resync.Store(true)
	v.mu.Lock()
	v.quietFrom = v.now()
	v.mu.Unlock()
	v.poke()
}

// RequestKeyframe asks the sharer for a keyframe without resetting the decoder
// (the share key arrived, or changed).
func (v *Viewer) RequestKeyframe() {
	v.keyNow.Store(true)
	v.poke()
}

func (v *Viewer) poke() {
	select {
	case v.sig <- struct{}{}:
	default:
	}
}

// Frame returns the newest picture (nil before the first one), the stats, and
// a generation number that changes whenever the picture or the state did. The
// picture is not modified until the next Frame call. Call it from the thread
// that draws, once per redraw.
func (v *Viewer) Frame() (*image.RGBA, ViewerStats, uint64) {
	v.lastCall.Store(v.now().UnixNano())
	v.mu.Lock()
	defer v.mu.Unlock()
	var img *image.RGBA
	if v.late >= 0 {
		v.held = v.late
		img = v.bufs[v.late]
	}
	st := v.stats
	st.State = v.stateLocked(v.now())
	return img, st, v.gen
}

// Stats returns the current stats without touching the picture.
func (v *Viewer) Stats() ViewerStats {
	v.mu.Lock()
	defer v.mu.Unlock()
	st := v.stats
	st.State = v.stateLocked(v.now())
	return st
}

// Dropped returns how many packets the handoff queue dropped.
func (v *Viewer) Dropped() uint64 {
	v.inMu.Lock()
	defer v.inMu.Unlock()
	return v.dropped
}

func (v *Viewer) stateLocked(now time.Time) ViewerState {
	switch {
	case v.ended.Load():
		return ViewerEnded
	case v.paused.Load():
		return ViewerPaused
	case v.late < 0:
		return ViewerWaiting
	}
	// Poor: the picture stalls, a keyframe is awaited for long, or loss that
	// the repair could not fix goes on; entered and left with hysteresis.
	stallFrom := v.picAt
	if v.quietFrom.After(stallFrom) {
		stallFrom = v.quietFrom
	}
	stall := now.Sub(stallFrom) > poorStall
	cond, since := stall, stallFrom.Add(poorStall)
	if !v.keySince.IsZero() && now.Sub(v.keySince) > poorKeyWait {
		cond = true
		if ks := v.keySince.Add(poorKeyWait); !stall || ks.Before(since) {
			since = ks
		}
	}
	if v.lossBad {
		cond = true
		since = time.Time{}
	}
	if v.poor.update(now, cond, since) {
		return ViewerPoor
	}
	return ViewerLive
}

// Stop ends the viewer: it tells the server, stops its goroutine and closes
// the decoder. It is safe to call more than once.
func (v *Viewer) Stop() {
	if v.ctx.Err() != nil {
		v.wg.Wait()
		return
	}
	v.cancel()
	v.wg.Wait()
	_ = v.cfg.Link.SendWatch(v.cfg.Sharer, false)
	_ = v.cfg.Link.SendWatch(v.cfg.Sharer, false)
	v.dec.Close()
}

func (v *Viewer) run() {
	tk := time.NewTicker(v.cfg.PollInterval)
	defer tk.Stop()
	v.lastFB = v.now()
	for {
		select {
		case <-v.ctx.Done():
			return
		case <-v.sig:
		case <-tk.C:
		}
		now := v.now()
		if v.resync.Swap(false) {
			v.asm.Reset()
			_ = v.dec.Reset()
			v.decKey = true
			_ = v.cfg.Link.SendWatch(v.cfg.Sharer, true)
			v.lastWatch = now
		}
		if v.keyNow.Swap(false) {
			v.decKey = true
		}
		if v.reconv.Swap(false) && len(v.scratch) > 0 {
			v.dirty, v.lastConv = true, time.Time{}
		}
		v.drain()
		now = v.now()
		fb := v.asm.Poll(now)
		v.feedback(now, fb)
		if now.Sub(v.lastWatch) >= v.cfg.WatchInterval {
			v.lastWatch = now
			_ = v.cfg.Link.SendWatch(v.cfg.Sharer, true)
		}
		v.convert(now)
		v.refresh(now)
	}
}

// drain feeds every queued packet to the assembler and decodes the frames
// that complete. Pictures are only copied out; the conversion to RGBA happens
// once afterwards, for the newest.
func (v *Viewer) drain() {
	var sl slot
	for {
		v.inMu.Lock()
		if v.count == 0 {
			v.inMu.Unlock()
			return
		}
		sl = v.ring[v.head]
		v.head = (v.head + 1) % QueueSize
		v.count--
		v.inMu.Unlock()
		if v.ctx.Err() != nil {
			return
		}
		frames := v.asm.Push(vstream.Packet{
			Stream: sl.h.Stream, Seq: sl.h.Seq, Frame: sl.h.Frame, Frag: sl.h.Frag, Frags: sl.h.Frags,
			Flags: sl.h.Flags, TS: sl.h.TS, Data: sl.data[:sl.n],
		}, sl.at)
		for i := range frames {
			v.decode(frames[i].Data)
		}
	}
}

func (v *Viewer) decode(au []byte) {
	err := v.dec.Decode(au, func(f *vcodec.Frame) { v.keep(f) })
	if err != nil {
		v.decErrs++
		// A refused stream was either never given to the decoder or made it rebuild
		// itself; resetting here would rebuild it a second time.
		if !errors.Is(err, vcodec.ErrClosed) {
			if !errors.Is(err, vcodec.ErrBadStream) {
				_ = v.dec.Reset()
			}
			v.decKey = true
		}
	}
}

// keep copies a decoded picture into the scratch buffer (packed NV12).
func (v *Viewer) keep(f *vcodec.Frame) {
	w, h := f.Width&^1, f.Height&^1
	if w < 2 || h < 2 {
		return
	}
	n := w * h * 3 / 2
	if cap(v.scratch) < n {
		v.scratch = make([]byte, n)
	}
	v.scratch = v.scratch[:n]
	for y := 0; y < h; y++ {
		copy(v.scratch[y*w:(y+1)*w], f.Y[y*f.YStride:y*f.YStride+w])
	}
	uv := v.scratch[w*h:]
	for y := 0; y < h/2; y++ {
		copy(uv[y*w:(y+1)*w], f.UV[y*f.UVStride:y*f.UVStride+w])
	}
	v.scW, v.scH = w, h
	v.dirty = true
	v.frames++
	v.lastPic = v.now()
}

// outSize is the size of the converted picture: the source fitted into the
// display bound, never larger than the source.
func outSize(w, h, maxW, maxH int) (int, int) {
	scale := min(1, float64(maxW)/float64(w), float64(maxH)/float64(h))
	return max(int(float64(w)*scale+0.5), 2), max(int(float64(h)*scale+0.5), 2)
}

// convert turns the newest decoded picture into RGBA and publishes it. While
// the UI does not ask for pictures (a minimized window) it converts only twice
// a second.
func (v *Viewer) convert(now time.Time) {
	if !v.dirty {
		return
	}
	if now.UnixNano()-v.lastCall.Load() > int64(idleUIAfter) && now.Sub(v.lastConv) < idleUIPeriod {
		return
	}
	w, h := v.scW, v.scH
	ow, oh := outSize(w, h, int(v.maxW.Load()), int(v.maxH.Load()))

	v.mu.Lock()
	idx := 0
	for idx == v.held || idx == v.late {
		idx++
	}
	v.mu.Unlock()
	// The chosen slot is neither held by the UI nor the newest picture, so it
	// can be written without the lock.
	need := ow * oh * 4
	if cap(v.pix[idx]) < need {
		v.pix[idx] = make([]byte, need)
	}
	img := &image.RGBA{Pix: v.pix[idx][:need], Stride: ow * 4, Rect: image.Rect(0, 0, ow, oh)}
	vcodec.NV12ToRGBA(img, vcodec.Frame{
		Width: w, Height: h, Y: v.scratch[:w*h], YStride: w, UV: v.scratch[w*h:], UVStride: w,
	})
	v.dirty = false
	v.lastConv = now

	v.mu.Lock()
	v.bufs[idx] = img
	v.late = idx
	v.gen++
	v.picAt = v.lastPic
	v.stats.W, v.stats.H = w, h
	v.mu.Unlock()
	v.changed()
}

func (v *Viewer) changed() {
	if f := v.cfg.OnChange; f != nil {
		f()
	}
}

// feedback sends NACKs and keyframe requests at once and the periodic report
// every FeedbackInterval.
func (v *Viewer) feedback(now time.Time, fb vstream.Feedback) {
	v.nacks = append(v.nacks, fb.Nacks...)
	if len(v.nacks) > maxPendingNacks {
		v.nacks = v.nacks[len(v.nacks)-maxPendingNacks:]
	}
	key := fb.KeyframeRequest
	if v.decKey {
		key = true
		v.decKey = false
	}
	due := now.Sub(v.lastFB) >= v.cfg.FeedbackInterval
	urgent := len(v.nacks) > 0 || key
	if !due && !(urgent && now.Sub(v.lastSent) >= nackSpacing) {
		if key {
			v.decKey = true // keep asking until it can be sent
		}
		return
	}
	if rtt := v.cfg.Link.RTT(); rtt > 0 {
		v.asm.SetRTT(rtt)
	}
	st := v.asm.Stats(now)
	n := min(len(v.nacks), proto.MaxNacks)
	f := proto.ViewerFeedback{
		Sharer: v.cfg.Sharer, Stream: v.asm.Epoch(), Loss: st.LossPct,
		RecvKbps: uint16(min(st.RecvKbps, 65535)), Nacks: v.nacks[:n],
	}
	if key {
		f.Flags |= proto.FeedbackKeyframe
		v.keyReqs++
	}
	_ = v.cfg.Link.SendViewerFeedback(f)
	v.nacks = v.nacks[:copy(v.nacks, v.nacks[n:])]
	v.lastSent = now
	if due {
		v.lastFB = now
	}
}

// refresh updates the published stats and bumps the generation when the state
// changed.
func (v *Viewer) refresh(now time.Time) {
	if now.Sub(v.lastStats) < statsInterval {
		return
	}
	v.lastStats = now
	st := v.asm.Stats(now)
	v.mu.Lock()
	v.stats.FPS, v.stats.Kbps, v.stats.LatencyMs = st.FPS, st.RecvKbps, st.LatencyMs
	v.stats.LossPct = -1
	if st.LossPct != vstream.LossUnknown {
		v.stats.LossPct = int(st.LossPct)
	}
	v.stats.Frames, v.stats.KeyframeRequests, v.stats.DecodeErrors = v.frames, v.keyReqs, v.decErrs
	v.stats.Repaired, v.stats.PacketsLost = st.Repaired, st.PacketsLost
	if st.WaitingForKey {
		if v.keySince.IsZero() {
			v.keySince = now
		}
	} else {
		v.keySince = time.Time{}
	}
	v.losses.add(lossSample{at: now, packets: st.Packets, lost: st.PacketsLost,
		frames: st.FramesOut, fLost: st.FramesLost})
	v.lossBad = v.losses.bad()
	state := v.stateLocked(now)
	changed := state != v.lastState
	if changed {
		v.lastState = state
		v.gen++
	}
	v.mu.Unlock()
	if changed {
		v.changed()
	}
}
