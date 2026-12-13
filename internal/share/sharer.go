package share

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/screen"
	"squadvoice/internal/vcodec"
	"squadvoice/internal/vstream"
)

// Sharer timing and limits.
const (
	// ControlInterval is the rate control period.
	ControlInterval = 500 * time.Millisecond
	// StateInterval is how often the ShareState is repeated.
	StateInterval = time.Second

	idleAfter       = 2 * time.Second        // no viewers for this long: trickle
	idleGap         = 500 * time.Millisecond // frame spacing while nobody watches
	feedbackFresh   = 3 * time.Second
	resizeSpacing   = time.Second // least time between size-change restarts
	maxEncodeErrors = 30          // consecutive failures that end the share
	inactiveSends   = 3
	inactiveSpacing = 15 * time.Millisecond
	// staticRefresh is how often a static source (the capture only repeats the
	// last picture) is encoded anyway: a tiny skip picture that tells viewers
	// the stream is alive. It must stay well below the viewer's poorStall.
	staticRefresh = time.Second
)

// epochs hands out stream epochs: random start, then +1 per share start and
// per encoder restart, so a new stream never reuses the epoch of the last one.
var epochs atomic.Uint32

func init() { epochs.Store(uint32(rand.IntN(256))) }

func nextEpoch() uint8 { return uint8(epochs.Add(1)) }

// SharerConfig configures a Sharer.
type SharerConfig struct {
	Link   Link
	Source Source
	// Quality is the preset: 0 auto, 1 low, 2 medium, 3 high.
	Quality uint8
	Cursor  bool
	// StartPaused starts the share paused: viewers see "paused" and no
	// picture leaves until SetPaused(false).
	StartPaused bool
	Logger      *slog.Logger
	// Audio, if set, adds the sound of Audio.PID (or everything but it, with
	// Exclude) to the share. A sound that cannot be started never stops the
	// video: the share runs without it and Stats says why.
	Audio *AudioRequest
	// StartAudio defaults to DefaultStartAudio (process loopback).
	StartAudio StartAudio
	// NewEncoder defaults to vcodec.NewEncoder.
	NewEncoder NewEncoder
	// Now defaults to time.Now. The rate control, pacer and frame
	// decimation use it, so logic tests can run on a fake clock.
	Now func() time.Time
	// OnEnd is called once, from the sharer's control goroutine and after
	// everything was released, when the share ended by itself (source closed,
	// permission lost, failure). It is not called after Stop. It must not
	// call Stop synchronously (use a goroutine).
	OnEnd func(reason EndReason, err error)
	// OnChange is called (from internal goroutines, never under a lock) when
	// Stats may have changed. It must not block.
	OnChange func()
	// ControlInterval and StateInterval override the defaults (tests).
	ControlInterval, StateInterval time.Duration
}

type feedbackMsg struct {
	proto.SharerFeedback
	nacks []uint16
}

// Sharer captures a source, encodes it and sends it to the server.
//
// Threads: the capture thread runs OnFrame (encode, packetize, queue); one
// goroutine drains the pacer into the link so video never delays voice; one
// control goroutine runs rate control, ShareState, feedback (NACKs, keyframe
// requests) and restarts. Create with StartSharer, end with Stop.
type Sharer struct {
	cfg    SharerConfig
	log    *slog.Logger
	now    func() time.Time
	preset vstream.Preset
	t0     time.Time

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	fbCh chan feedbackMsg
	kick chan struct{} // wakes the sender
	wake chan struct{} // wakes the control goroutine

	// Read by OnFrame without locks.
	running  atomic.Bool // encoder ready, not restarting
	paused   atomic.Bool // paused by the user
	srcPause atomic.Bool // the source is minimized
	keyReq   atomic.Bool
	minGap   atomic.Int64 // ns between encoded pictures
	encErrs  atomic.Int32

	// Requests to the control goroutine.
	announceReq atomic.Bool
	resizeReq   atomic.Bool
	resizeW     atomic.Int32
	resizeH     atomic.Int32
	endMu       sync.Mutex
	endReq      EndReason
	endErr      error

	// Encoder state, guarded by encMu (held while encoding).
	encMu      sync.Mutex
	enc        Encoder
	encW, encH int
	lastEncode time.Time
	pbuf       []vstream.Packet

	// Share sound (nil without it). The sender runs on the capture thread of
	// the sound; aud and audCap are set once in StartSharer.
	aud       *audioSender
	audCap    AudioCapture
	audOn     atomic.Bool // the share announces sound
	audErr    atomic.Pointer[string]
	epochAtom atomic.Uint32

	pktMu sync.Mutex // the packetizer (history is read by NACK handling)
	pk    *vstream.Packetizer

	pacMu sync.Mutex
	pac   *vstream.Pacer

	// Control goroutine state (also read under statMu).
	capture Capture
	rc      *vstream.RateController
	decide  vstream.Decision
	lastRsz time.Time

	fbMu       sync.Mutex
	haveFB     bool
	fbAt       time.Time
	fbLoss     uint8
	fbBudget   int
	fbViewers  int
	zeroSince  time.Time
	idle       bool
	lastKbps   float64
	lastBytes  uint64
	lastTick   time.Time
	epoch      uint8
	encInfo    vcodec.EncoderInfo
	targetKbps int
	w, h, fps  int

	encBytes  atomic.Uint64
	frames    atomic.Uint64
	keyframes atomic.Uint64
	restarts  atomic.Uint64

	cleanOnce sync.Once
	stopOnce  sync.Once
	ended     atomic.Bool
	endReason atomic.Int32
}

// StartSharer starts capturing and sending. It returns once the capture and
// the encoder are running, or with the error that prevented that. The caller
// must have checked that the server allows sharing.
func StartSharer(cfg SharerConfig) (*Sharer, error) {
	if cfg.Link == nil || cfg.Source == nil {
		return nil, errors.New("share: Link and Source are required")
	}
	if cfg.NewEncoder == nil {
		cfg.NewEncoder = defaultEncoder
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.ControlInterval <= 0 {
		cfg.ControlInterval = ControlInterval
	}
	if cfg.StateInterval <= 0 {
		cfg.StateInterval = StateInterval
	}
	s := &Sharer{
		cfg: cfg, log: cfg.Logger, now: cfg.Now, preset: vstream.PresetFromQuality(cfg.Quality),
		fbCh: make(chan feedbackMsg, 8), kick: make(chan struct{}, 1), wake: make(chan struct{}, 1),
	}
	s.t0 = s.now()
	s.paused.Store(cfg.StartPaused)
	s.ctx, s.cancel = context.WithCancel(context.Background())

	sw, sh := cfg.Source.Size()
	s.rc = vstream.New(s.preset, sw, sh)
	s.decide = s.rc.Current()
	if err := s.open(s.decide); err != nil {
		s.cancel()
		return nil, err
	}
	s.epoch = nextEpoch()
	s.pk = vstream.NewPacketizer(s.epoch)
	s.pac = vstream.NewPacer(s.decide.TargetKbps)
	s.epochAtom.Store(uint32(s.epoch))
	s.setGap(s.decide.FPS)
	s.running.Store(true)
	s.keyReq.Store(true)
	s.startAudio()
	s.announce()

	s.wg.Add(2)
	go func() { defer s.wg.Done(); s.sendLoop() }()
	go func() { defer s.wg.Done(); s.control() }()
	return s, nil
}

// captureFPS is the polling rate of the capture: the highest rate of the
// preset's ladder. The encoder decimates down from it.
func (s *Sharer) captureFPS() int {
	if s.preset == vstream.PresetLow {
		return 15
	}
	return 30
}

// open starts the capture for decision d and creates the encoder at the size
// the capture really delivers (rounding can differ by a pixel pair from d).
func (s *Sharer) open(d vstream.Decision) error {
	c, err := s.cfg.Source.Start(CaptureOptions{
		MaxW: d.Width, MaxH: d.Height, FPS: s.captureFPS(), Cursor: s.cfg.Cursor,
	}, CaptureHandler{OnFrame: s.onFrame, OnState: s.onState})
	if err != nil {
		return err
	}
	w, h := c.Size()
	enc, err := s.cfg.NewEncoder(vcodec.EncoderConfig{
		Width: w, Height: h, FPS: d.FPS, Bitrate: d.TargetKbps * 1000, Device: c.Device(),
	})
	if err != nil {
		c.Stop()
		return err
	}
	s.encMu.Lock()
	old := s.enc
	s.enc, s.encW, s.encH = enc, w, h
	s.lastEncode = time.Time{}
	s.encMu.Unlock()
	if old != nil {
		old.Close()
	}
	s.capture = c
	s.fbMu.Lock()
	s.encInfo = enc.Info()
	s.w, s.h, s.fps, s.targetKbps = w, h, d.FPS, d.TargetKbps
	s.fbMu.Unlock()
	return nil
}

func (s *Sharer) setGap(fps int) {
	s.minGap.Store(int64(time.Second / time.Duration(max(fps, 1))))
}

// SetPaused pauses or resumes sending pictures. A paused share stays announced
// (viewers see "paused") and resumes with a keyframe.
func (s *Sharer) SetPaused(p bool) {
	if s.paused.Swap(p) == p {
		return
	}
	if !p {
		s.keyReq.Store(true)
	}
	s.requestAnnounce()
}

// Paused reports the user's pause.
func (s *Sharer) Paused() bool { return s.paused.Load() }

// Resync announces the share again and forces a keyframe, for use after the
// session reconnected (the server lost our state, viewers lost the chain).
func (s *Sharer) Resync() {
	s.keyReq.Store(true)
	s.requestAnnounce()
}

// ForceKeyframe makes the next picture a keyframe, for when the share key
// changed hands: a new watcher or a replaced key starts a chain it can read.
func (s *Sharer) ForceKeyframe() {
	s.keyReq.Store(true)
	s.poke()
}

// Abort ends the share from outside with a reason (for example when the
// server withdrew the permission). Like a self-ended share it releases
// everything and then calls OnEnd.
func (s *Sharer) Abort(r EndReason) { s.requestEnd(r, nil) }

// Feedback hands the server's SharerFeedback to the sharer. It copies what it
// needs and never blocks (the caller is the client's receive goroutine).
func (s *Sharer) Feedback(f proto.SharerFeedback) {
	m := feedbackMsg{SharerFeedback: f, nacks: append([]uint16(nil), f.Nacks...)}
	select {
	case s.fbCh <- m:
	default: // the control goroutine is busy restarting; the next one follows
	}
}

func (s *Sharer) requestAnnounce() {
	s.announceReq.Store(true)
	s.poke()
}

func (s *Sharer) requestEnd(r EndReason, err error) {
	s.endMu.Lock()
	if s.endReq == EndNone {
		s.endReq, s.endErr = r, err
	}
	s.endMu.Unlock()
	s.poke()
}

func (s *Sharer) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Sharer) changed() {
	if f := s.cfg.OnChange; f != nil {
		f()
	}
}

// Stop ends the share: capture and encoder are released, the server is told
// three times that the share ended, and all goroutines have exited when it
// returns. It is safe to call more than once and after the share ended by
// itself, but not from OnFrame-driven callbacks or OnEnd.
func (s *Sharer) Stop() {
	s.stopOnce.Do(func() {
		s.endReason.CompareAndSwap(int32(EndNone), int32(EndUser))
		s.running.Store(false)
		s.cancel()
		s.wg.Wait()
		s.cleanup()
	})
}

// cleanup releases the capture and the encoder and announces the end. It runs
// once, from Stop or from the control goroutine when the share ends by itself.
func (s *Sharer) cleanup() {
	s.cleanOnce.Do(func() {
		s.ended.Store(true) // closes the audio gate first
		if s.audCap != nil {
			s.audCap.Stop()
		}
		s.running.Store(false)
		if s.capture != nil {
			s.capture.Stop()
		}
		s.encMu.Lock()
		if s.enc != nil {
			s.enc.Close()
			s.enc = nil
		}
		s.encMu.Unlock()
		s.ended.Store(true)
		for i := 0; i < inactiveSends; i++ {
			_ = s.cfg.Link.SendShareState(proto.ShareState{Stream: s.epoch})
			if i < inactiveSends-1 {
				time.Sleep(inactiveSpacing)
			}
		}
		s.changed()
	})
}

// onState runs on the capture thread.
func (s *Sharer) onState(st screen.State, err error) {
	switch st {
	case screen.StateEnded:
		s.requestEnd(EndSourceClosed, err)
	case screen.StatePaused:
		if !s.srcPause.Swap(true) {
			s.requestAnnounce()
		}
	case screen.StateRunning:
		if s.srcPause.Swap(false) {
			s.keyReq.Store(true)
			s.requestAnnounce()
		}
	}
}

// onFrame runs on the capture thread. It encodes synchronously (the GPU
// texture is only valid during the call), packetizes and queues the packets.
func (s *Sharer) onFrame(f *Frame) {
	if !s.running.Load() || s.paused.Load() || s.srcPause.Load() {
		return
	}
	if !s.cfg.Link.Connected() {
		s.keyReq.Store(true) // viewers lose the chain while we are away
		return
	}
	key := s.keyReq.Load()
	now := s.now()
	s.encMu.Lock()
	defer s.encMu.Unlock()
	if s.enc == nil {
		return
	}
	if f.Repeat && !key && (s.lastEncode.IsZero() || now.Sub(s.lastEncode) < staticRefresh) {
		return
	}
	if f.W != s.encW || f.H != s.encH {
		s.resizeW.Store(int32(f.W))
		s.resizeH.Store(int32(f.H))
		if !s.resizeReq.Swap(true) {
			s.poke()
		}
		return
	}
	if !key && !s.lastEncode.IsZero() && now.Sub(s.lastEncode) < time.Duration(s.minGap.Load())*9/10 {
		return
	}
	if s.keyReq.Swap(false) {
		s.enc.RequestKeyframe()
	}
	var pkts []vcodec.Packet
	var err error
	ts := now.Sub(s.t0)
	if f.GPU != nil {
		pkts, err = s.enc.EncodeFrame(f.GPU, ts)
	} else {
		pkts, err = s.enc.EncodeNV12(f.NV12, ts)
	}
	if err != nil {
		if s.encErrs.Add(1) >= maxEncodeErrors {
			s.requestEnd(EndError, err)
		}
		return
	}
	s.encErrs.Store(0)
	s.lastEncode = now
	for i := range pkts {
		s.emit(pkts[i].Data, pkts[i].Keyframe, uint32(ts.Milliseconds()), now)
	}
}

// emit packetizes one access unit and queues its packets for sending.
func (s *Sharer) emit(au []byte, key bool, ts uint32, now time.Time) {
	s.pktMu.Lock()
	pkts, err := s.pk.Packetize(s.pbuf[:0], au, key, ts)
	s.pktMu.Unlock()
	s.pbuf = pkts[:0]
	if err != nil {
		s.keyReq.Store(true)
		return
	}
	s.encBytes.Add(uint64(len(au)))
	s.frames.Add(1)
	if key {
		s.keyframes.Add(1)
	}
	s.queue(pkts, now)
}

// queue builds the wire payloads of pkts and hands them to the pacer.
func (s *Sharer) queue(pkts []vstream.Packet, now time.Time) {
	if len(pkts) == 0 {
		return
	}
	total := 0
	for i := range pkts {
		total += proto.VideoC2SHeaderLen + len(pkts[i].Data)
	}
	back := make([]byte, 0, total)
	out := make([][]byte, 0, len(pkts))
	for i := range pkts {
		p := &pkts[i]
		start := len(back)
		back = proto.AppendVideoC2S(back, proto.VideoHeader{
			Stream: p.Stream, Seq: p.Seq, Frame: p.Frame, Frag: p.Frag, Frags: p.Frags, Flags: p.Flags, TS: p.TS,
		}, p.Data)
		out = append(out, back[start:len(back):len(back)])
	}
	s.pacMu.Lock()
	s.pac.Push(now, out...)
	if s.pac.TakeNeedKeyframe() {
		s.keyReq.Store(true)
	}
	s.pacMu.Unlock()
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// sendLoop drains the pacer into the link. It is the only place video is
// written to the network, on its own goroutine, so voice and pings never wait
// behind a queue of video.
func (s *Sharer) sendLoop() {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	var out [][]byte
	for {
		now := s.now()
		s.pacMu.Lock()
		var next time.Time
		out, next = s.pac.Next(now, out[:0])
		s.pacMu.Unlock()
		for _, pl := range out {
			_ = s.cfg.Link.SendVideoPayload(pl)
		}
		clear(out)
		var wait <-chan time.Time
		if !next.IsZero() {
			d := max(next.Sub(now), 200*time.Microsecond)
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(d)
			wait = timer.C
		}
		select {
		case <-s.ctx.Done():
			return
		case <-s.kick:
		case <-wait:
		}
	}
}

// control is the sharer's single control goroutine.
func (s *Sharer) control() {
	rate := time.NewTicker(s.cfg.ControlInterval)
	defer rate.Stop()
	state := time.NewTicker(s.cfg.StateInterval)
	defer state.Stop()
	s.lastTick = s.now()
	for {
		select {
		case <-s.ctx.Done():
			return
		case m := <-s.fbCh:
			s.handleFeedback(m)
		case <-s.wake:
			if r, err := s.takeEnd(); r != EndNone {
				s.finish(r, err)
				return
			}
			if s.resizeReq.Load() {
				s.handleResize()
			}
			if s.announceReq.Swap(false) {
				s.announce()
			}
		case <-rate.C:
			s.rateTick()
		case <-state.C:
			s.announce()
		}
		if s.ctx.Err() != nil {
			return
		}
	}
}

func (s *Sharer) takeEnd() (EndReason, error) {
	s.endMu.Lock()
	defer s.endMu.Unlock()
	return s.endReq, s.endErr
}

// finish ends the share on its own: release everything, then tell the owner.
func (s *Sharer) finish(r EndReason, err error) {
	s.endReason.CompareAndSwap(int32(EndNone), int32(r))
	s.endMu.Lock()
	s.endErr = err
	s.endMu.Unlock()
	s.cleanup()
	s.cancel()
	if f := s.cfg.OnEnd; f != nil {
		f(r, err)
	}
}

// announce sends the current ShareState.
func (s *Sharer) announce() {
	if s.ended.Load() {
		return
	}
	s.fbMu.Lock()
	w, h, fps, epoch := s.w, s.h, s.fps, s.epoch
	s.fbMu.Unlock()
	flags := byte(proto.ShareActive)
	if s.paused.Load() || s.srcPause.Load() {
		flags |= proto.SharePaused
	}
	if s.audOn.Load() {
		flags |= proto.ShareAudio
	}
	st := proto.ShareState{
		Flags: flags, Stream: epoch, Width: uint16(w), Height: uint16(h),
		FPS: uint8(min(max(fps, 1), proto.MaxShareFPS)), Quality: uint8(s.preset),
	}
	if st.Valid() {
		_ = s.cfg.Link.SendShareState(st)
	}
}

func (s *Sharer) handleFeedback(m feedbackMsg) {
	s.fbMu.Lock()
	epoch := s.epoch
	s.fbMu.Unlock()
	if m.Stream != epoch {
		return // feedback about a stream we already replaced
	}
	now := s.now()
	s.fbMu.Lock()
	s.haveFB, s.fbAt = true, now
	s.fbLoss, s.fbBudget, s.fbViewers = m.WorstLoss, int(m.BudgetKbps), int(m.Viewers)
	if m.Viewers == 0 {
		if s.zeroSince.IsZero() {
			s.zeroSince = now
		}
	} else {
		s.zeroSince = time.Time{}
		if s.idle {
			s.idle = false
			s.setGap(s.decide.FPS)
		}
	}
	s.fbMu.Unlock()
	if m.Flags&proto.FeedbackKeyframe != 0 {
		s.keyReq.Store(true)
	}
	if len(m.nacks) > 0 {
		s.pktMu.Lock()
		pkts := s.pk.Retransmit(nil, m.nacks)
		s.pktMu.Unlock()
		s.queue(pkts, now)
	}
}

// rateTick runs the rate controller and applies its decision.
func (s *Sharer) rateTick() {
	now := s.now()
	if s.resizeReq.Load() {
		s.handleResize() // a resize that had to wait for the spacing
		if s.ctx.Err() != nil {
			return
		}
	}
	s.fbMu.Lock()
	fresh := s.haveFB && now.Sub(s.fbAt) < feedbackFresh
	loss := uint8(proto.LossUnknown)
	budget := 0
	if fresh {
		loss, budget = s.fbLoss, s.fbBudget
	}
	idle := fresh && s.fbViewers == 0 && !s.zeroSince.IsZero() && now.Sub(s.zeroSince) >= idleAfter
	s.fbMu.Unlock()

	s.pacMu.Lock()
	q := s.pac.QueueDelayMs(now)
	s.pacMu.Unlock()
	if ak := s.audioTick(s.decide.TargetKbps, loss); budget > 0 {
		// The sound shares the host's budget: the video gets what is left.
		budget = max(budget-ak, vstream.MinKbps)
	}
	in := vstream.Input{LossPct: loss, RTTMs: int(s.cfg.Link.RTT() / time.Millisecond), BudgetKbps: budget, QueueMs: q}
	d := s.rc.Update(in, now)
	s.applyDecision(d, in, now, idle)

	// Measured bitrate.
	bytes := s.encBytes.Load()
	if dt := now.Sub(s.lastTick).Seconds(); dt > 0 {
		kbps := float64(bytes-s.lastBytes) * 8 / 1000 / dt
		s.fbMu.Lock()
		s.lastKbps = 0.5*s.lastKbps + 0.5*kbps
		s.fbMu.Unlock()
	}
	s.lastBytes, s.lastTick = bytes, now
	s.changed()
}

func (s *Sharer) applyDecision(d vstream.Decision, in vstream.Input, now time.Time, idle bool) {
	if d.Restart {
		s.restart(d, now)
		return
	}
	s.fbMu.Lock()
	oldTarget, oldFPS, wasIdle := s.targetKbps, s.fps, s.idle
	s.targetKbps, s.fps, s.idle = d.TargetKbps, d.FPS, idle
	s.decide = d
	s.fbMu.Unlock()
	if idle {
		s.minGap.Store(int64(idleGap))
	} else {
		s.setGap(d.FPS)
	}
	if abs(d.TargetKbps-oldTarget)*20 >= max(oldTarget, 1) { // 5% or more
		s.encMu.Lock()
		enc := s.enc
		s.encMu.Unlock()
		if enc != nil {
			if err := enc.SetBitrate(d.TargetKbps * 1000); err != nil {
				s.log.Debug("set bitrate", "err", err)
			}
		}
	}
	s.pacMu.Lock()
	s.pac.SetTarget(d.TargetKbps, now)
	s.pacMu.Unlock()
	if d.FPS != oldFPS || idle != wasIdle {
		s.requestAnnounce()
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// handleResize reacts to frames whose size is not the encoder's: the source
// changed size. It restarts at the size the rate controller picks for it.
func (s *Sharer) handleResize() {
	now := s.now()
	if !s.lastRsz.IsZero() && now.Sub(s.lastRsz) < resizeSpacing {
		return // frames keep coming; the next wake retries
	}
	s.resizeReq.Store(false)
	sw, sh := s.cfg.Source.Size()
	if sw <= 0 || sh <= 0 {
		sw, sh = int(s.resizeW.Load()), int(s.resizeH.Load())
	}
	s.rc.SetSource(sw, sh)
	d := s.rc.Update(vstream.Input{LossPct: proto.LossUnknown, RTTMs: int(s.cfg.Link.RTT() / time.Millisecond)}, now)
	s.restart(d, now)
}

// restart replaces capture and encoder for decision d (a new size), starts a
// new stream epoch and asks for a keyframe.
func (s *Sharer) restart(d vstream.Decision, now time.Time) {
	s.running.Store(false)
	if s.capture != nil {
		s.capture.Stop()
		s.capture = nil
	}
	if s.ctx.Err() != nil {
		return
	}
	if err := s.open(d); err != nil {
		s.log.Warn("restarting the share failed", "err", err)
		s.requestEnd(EndError, err)
		return
	}
	s.lastRsz = now
	epoch := nextEpoch()
	s.pktMu.Lock()
	s.pk.Restart(epoch)
	s.pktMu.Unlock()
	s.pacMu.Lock()
	s.pac = vstream.NewPacer(d.TargetKbps)
	s.pacMu.Unlock()
	s.epochAtom.Store(uint32(epoch))
	s.fbMu.Lock()
	s.epoch = epoch
	s.decide = d
	s.fbMu.Unlock()
	s.setGap(d.FPS)
	s.restarts.Add(1)
	s.keyReq.Store(true)
	s.running.Store(true)
	s.announce()
}

// Stats returns a snapshot.
func (s *Sharer) Stats() SharerStats {
	s.fbMu.Lock()
	st := SharerStats{
		Active: !s.ended.Load(), Source: s.cfg.Source.Info(),
		W: s.w, H: s.h, FPS: s.fps, Kbps: int(s.lastKbps + 0.5), TargetKbps: s.targetKbps,
		Viewers: s.fbViewers, LossPct: -1, Encoder: s.encInfo, Quality: uint8(s.preset), Idle: s.idle,
	}
	if s.haveFB && s.fbLoss != proto.LossUnknown {
		st.LossPct = int(s.fbLoss)
	}
	s.fbMu.Unlock()
	st.Paused = s.paused.Load()
	st.Audio = s.audOn.Load()
	if st.Audio && s.aud != nil {
		st.AudioKbps = s.aud.bitrateKbps()
	}
	if e := s.audErr.Load(); e != nil {
		st.AudioErr = *e
	}
	st.Frames, st.Keyframes, st.Restarts = s.frames.Load(), s.keyframes.Load(), s.restarts.Load()
	s.pacMu.Lock()
	st.QueueMs = s.pac.QueueDelayMs(s.now())
	s.pacMu.Unlock()
	st.End = EndReason(s.endReason.Load())
	s.endMu.Lock()
	st.Err = s.endErr
	s.endMu.Unlock()
	return st
}
