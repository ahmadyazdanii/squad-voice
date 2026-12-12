package share

import (
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/appaudio"
	"squadvoice/internal/codec"
	"squadvoice/internal/jitter"
	"squadvoice/internal/proto"
)

// Share sound, sender side: the sound of the shared window (or of the whole
// system without SquadVoice) is captured in 20 ms stereo frames, encoded with
// the music codec and sent next to the video on its own packets. See
// docs/08-screen-share.md.

// AudioRequest says whose sound a share carries.
type AudioRequest struct {
	// PID is a process id: the sound of its process tree is captured, or, with
	// Exclude, everything except that tree.
	PID     uint32
	Exclude bool
}

// AudioFrame is 20 ms of stereo sound: 1920 interleaved float32 samples at
// 48 kHz. Samples is only valid during the call that delivers it.
type AudioFrame struct {
	Samples []float32
	// Silent: the frame is silence (flagged by the system, or digital zeros).
	Silent bool
	// At is the approximate capture time of the first sample.
	At time.Time
}

// AudioCapture is a running sound capture.
type AudioCapture interface{ Stop() }

// StartAudio opens a sound capture. It delivers frames to onFrame on a thread
// of its own and calls onEnd (optional) once if the capture ends by itself
// (the process exited, the device failed for good). The default captures with
// package appaudio; tests inject a synthetic source.
type StartAudio func(req AudioRequest, onFrame func(AudioFrame), onEnd func(error)) (AudioCapture, error)

// AudioSupported reports whether the default capture works on this system.
func AudioSupported() bool { return appaudio.Supported() }

// DefaultStartAudio captures with appaudio (process loopback).
func DefaultStartAudio(req AudioRequest, onFrame func(AudioFrame), onEnd func(error)) (AudioCapture, error) {
	mode := appaudio.IncludeProcessTree
	if req.Exclude {
		mode = appaudio.ExcludeProcessTree
	}
	c, err := appaudio.Start(appaudio.Config{
		PID: req.PID, Mode: mode,
		OnFrame: func(f appaudio.Frame) { onFrame(AudioFrame{Samples: f.Samples, Silent: f.Silent, At: f.At}) },
		OnState: func(s appaudio.State, err error) {
			if s == appaudio.StateEnded && onEnd != nil {
				onEnd(err)
			}
		},
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Audio rate and silence handling.
const (
	// AudioKbps is the music bitrate, AudioKbpsLow the one used while the video
	// rate control is low (it needs the room).
	AudioKbps    = codec.MusicBitrate / 1000
	AudioKbpsLow = codec.MusicBitrateLow / 1000
	// audioLowEnter and audioLowExit are the video targets (kbit/s) below and
	// above which the audio rate goes low and back; the gap is hysteresis.
	audioLowEnter = 500
	audioLowExit  = 700
	// audioDTXAfter is how many consecutive silent frames (one second) pass
	// before the sender stops sending and flags the last packet.
	audioDTXAfter = 50
	// audioMinLoss is the packet loss hint given to the encoder at least.
	audioMinLoss = 5
	// maxAudioAge bounds how far back a frame's capture time may lie.
	maxAudioAge = 200 * time.Millisecond
)

// audioSender encodes frames and sends them. onFrame is called from the
// capture thread; the setters from the sharer's control goroutine.
type audioSender struct {
	link  Link
	log   *slog.Logger
	now   func() time.Time
	t0    time.Time
	epoch func() uint8

	// Read by the capture thread.
	gate   func() bool // false while the share is paused, restarting or the link is down
	low    atomic.Bool // the video rate control is low: use the low rate
	loss   atomic.Int32
	enc    *codec.MusicEncoder
	seq    uint16
	silent int  // consecutive silent frames
	inDTX  bool // the run is over: nothing is sent until sound returns
	pkt    [codec.MaxPacketBytes]byte
	buf    [proto.ShareAudioC2SHeaderLen + proto.MaxShareAudio]byte

	sentPackets atomic.Uint64
	sentBytes   atomic.Uint64
	dtxCount    atomic.Uint64
	encErrs     atomic.Uint64
	sending     atomic.Bool // sound is going out now (not in DTX)
}

func newAudioSender(link Link, log *slog.Logger, now func() time.Time, t0 time.Time, epoch func() uint8, gate func() bool) (*audioSender, error) {
	enc, err := codec.NewMusicEncoder()
	if err != nil {
		return nil, err
	}
	return &audioSender{link: link, log: log, now: now, t0: t0, epoch: epoch, gate: gate, enc: enc}, nil
}

// bitrateKbps is the rate in use now (what the budget is charged).
func (a *audioSender) bitrateKbps() int {
	if a.low.Load() {
		return AudioKbpsLow
	}
	return AudioKbps
}

// onFrame encodes and sends one frame.
func (a *audioSender) onFrame(f AudioFrame) {
	if len(f.Samples) != codec.MusicFrameValues {
		return
	}
	if !a.gate() {
		// Paused, restarting or disconnected: nothing leaves, and the next
		// sound starts a new run.
		a.inDTX, a.silent = true, 0
		a.sending.Store(false)
		return
	}
	silent := f.Silent || codec.DigitalSilence(f.Samples)
	if silent {
		a.silent++
		if a.inDTX {
			return
		}
	} else {
		a.silent = 0
		a.inDTX = false
	}
	dtx := silent && a.silent >= audioDTXAfter
	rate := codec.MusicBitrate
	if a.low.Load() {
		rate = codec.MusicBitrateLow
	}
	_ = a.enc.Apply(codec.MusicSettings{Bitrate: rate, FEC: true, LossPct: max(int(a.loss.Load()), audioMinLoss)})
	n, err := a.enc.Encode(f.Samples, a.pkt[:])
	if err != nil {
		a.encErrs.Add(1)
		return
	}
	age := min(max(time.Since(f.At), 0), maxAudioAge)
	h := proto.ShareAudioHeader{
		Stream: a.epoch(), Seq: a.seq,
		TS: uint32((a.now().Sub(a.t0) - age).Milliseconds()),
	}
	if dtx {
		h.Flags = proto.ShareAudioDTX
		a.inDTX = true
		a.dtxCount.Add(1)
	}
	pl := proto.AppendShareAudioC2S(a.buf[:0], h, a.pkt[:n])
	if err := a.link.SendShareAudioPayload(pl); err != nil {
		return
	}
	a.seq++
	a.sentPackets.Add(1)
	a.sentBytes.Add(uint64(n))
	a.sending.Store(!dtx)
}

// ---- viewer side ----

// AudioReceiver plays the share sound of one sharer: it decodes the packets,
// smooths their timing in a jitter buffer (80 to 140 ms deep, music tolerates
// delay) and conceals losses. Push is called from the network goroutine, Pop
// from the render thread.
//
// It keeps the sound within about 200 ms of the picture, by the timestamps of
// both, without ever delaying the video: sound that is late is trimmed
// (queued frames are dropped), sound that is early gets a deeper buffer.
type AudioReceiver struct {
	dec *codec.MusicDecoder
	buf *jitter.Buffer
	now func() time.Time

	decReset atomic.Bool // the render thread resets the decoder before its next Pop
	epoch    atomic.Int32
	rx       atomic.Uint64 // packets received
	lastRx   atomic.Int64  // unix nanos of the last packet

	mu       sync.Mutex // the lip-sync filters
	aLag     lagFilter  // audio: arrival time minus capture time
	vLag     lagFilter  // video, likewise
	vSeen    time.Time
	offBad   int // consecutive checks with the sound too early
	pops     int
	trimmed  uint64
	rebuilds uint64
	offsetMs atomic.Int64
	extra    int
}

// Lip-sync limits.
const (
	// MaxAudioSkewMs is how far the sound may drift from the picture.
	MaxAudioSkewMs = 200
	syncEvery      = 25 // pops (0.5 s) between lip-sync checks
	maxExtraFrames = 10
	// audioStaleAfter: a stream that sent nothing for this long has ended its
	// run (a DTX pause, or the share stopped).
	audioStaleAfter = time.Second
)

// lagFilter is a smoothed (arrival - timestamp) in ms.
type lagFilter struct {
	v    float64
	have bool
}

func (l *lagFilter) add(x float64) {
	if !l.have {
		l.v, l.have = x, true
		return
	}
	if d := x - l.v; d > 2000 || d < -2000 { // a jump: the sender's clock restarted
		l.v = x
		return
	}
	l.v += (x - l.v) / 16
}

// NewAudioReceiver returns a receiver; now defaults to time.Now.
func NewAudioReceiver(now func() time.Time) (*AudioReceiver, error) {
	dec, err := codec.NewMusicDecoder()
	if err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	r := &AudioReceiver{dec: dec, now: now}
	r.buf = jitter.NewWith(dec, jitter.Config{
		FrameLen: codec.MusicFrameValues, MaxPacket: codec.MaxPacketBytes,
		MinTarget: 4, MaxTarget: 7, BaseMs: 80,
	})
	r.epoch.Store(-1)
	return r, nil
}

// Push hands a received packet to the receiver. A packet of another stream
// epoch than the current one starts over (a new share or an encoder restart).
func (r *AudioReceiver) Push(h proto.ShareAudioHeader, opus []byte) {
	at := r.now()
	if int32(h.Stream) != r.epoch.Load() {
		r.epoch.Store(int32(h.Stream))
		r.buf.Reset()
		r.decReset.Store(true)
		r.mu.Lock()
		r.aLag = lagFilter{}
		r.extra, r.offBad = 0, 0
		r.mu.Unlock()
		r.buf.SetExtra(0)
	}
	r.rx.Add(1)
	r.lastRx.Store(at.UnixNano())
	var flags byte
	if h.DTX() {
		flags = jitter.FlagLast
	}
	r.buf.Push(h.Seq, flags, opus, at)
	r.mu.Lock()
	r.aLag.add(float64(at.UnixMilli()) - float64(h.TS))
	r.mu.Unlock()
}

// VideoClock tells the receiver about a video frame of the same share: its
// capture timestamp. The engine calls it for the first fragment of each frame.
func (r *AudioReceiver) VideoClock(ts uint32) {
	at := r.now()
	r.mu.Lock()
	r.vLag.add(float64(at.UnixMilli()) - float64(ts))
	r.vSeen = at
	r.mu.Unlock()
}

// Pop fills out (codec.MusicFrameValues interleaved stereo samples) with the
// next 20 ms and reports whether there is sound in it. Without sound out is
// zeroed. It does not allocate.
func (r *AudioReceiver) Pop(out []float32) bool {
	if r.decReset.Swap(false) {
		r.dec.Reset()
	}
	st := r.buf.Pop(out)
	r.pops++
	if r.pops%syncEvery == 0 {
		r.syncCheck()
	}
	return st.Active()
}

// syncCheck keeps the sound within MaxAudioSkewMs of the picture.
func (r *AudioReceiver) syncCheck() {
	r.mu.Lock()
	if !r.aLag.have || !r.vLag.have || r.now().Sub(r.vSeen) > time.Second ||
		r.now().UnixNano()-r.lastRx.Load() > int64(audioStaleAfter) {
		r.offBad = 0
		r.mu.Unlock()
		return
	}
	// When the sound is heard, relative to the picture of the same instant:
	// positive means late.
	depth := float64(r.buf.Depth()) * 20
	off := r.aLag.v + depth - r.vLag.v
	r.offsetMs.Store(int64(off))
	trim, early := 0, false
	switch {
	case off > MaxAudioSkewMs:
		trim = int((off-MaxAudioSkewMs/2)/20 + 0.5)
		r.offBad = 0
	case off < -MaxAudioSkewMs:
		r.offBad++
		early = r.offBad >= 4 // 2 s: not a blip
	default:
		r.offBad = 0
	}
	if early {
		r.extra = min(r.extra+int((-off-MaxAudioSkewMs/2)/20+0.5), maxExtraFrames)
		r.offBad = 0
		r.rebuilds++
	}
	extra := r.extra
	if trim > 0 {
		r.trimmed += uint64(trim)
	}
	r.mu.Unlock()
	if trim > 0 {
		r.buf.Trim(trim)
	}
	if early {
		// A deeper buffer takes effect when a run starts: start one now.
		r.buf.SetExtra(extra)
		r.buf.Reset()
	}
}

// AudioStats is a snapshot of a receiver.
type AudioStats struct {
	Packets  uint64
	Jitter   jitter.Stats
	OffsetMs int // how late the sound is relative to the picture (negative: early)
	Trimmed  uint64
	Rebuilds uint64
	// Active is true while packets arrive (within the last second).
	Active bool
}

// Stats returns a snapshot.
func (r *AudioReceiver) Stats() AudioStats {
	r.mu.Lock()
	trimmed, rebuilds := r.trimmed, r.rebuilds
	r.mu.Unlock()
	return AudioStats{
		Packets: r.rx.Load(), Jitter: r.buf.Stats(), OffsetMs: int(r.offsetMs.Load()),
		Trimmed: trimmed, Rebuilds: rebuilds,
		Active: r.now().UnixNano()-r.lastRx.Load() < int64(audioStaleAfter),
	}
}
