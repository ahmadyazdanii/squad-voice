//go:build windows

package vcodec

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/screen"
)

// Encoder produces Annex-B H.264 access units from NV12 pictures or GPU frames.
//
// All Media Foundation calls run on a private locked OS thread, so an Encoder
// may be used from any goroutine; calls are serialized. Encode calls block
// until the encoder has produced the picture's output (typically a few
// milliseconds on hardware).
type Encoder struct {
	cfg    EncoderConfig
	info   EncoderInfo
	w      *worker
	m      *mfEncoder
	keyReq atomic.Bool

	mu     sync.Mutex
	closed bool
	stats  EncoderStats
	cpuBuf []byte // scratch for GPU->CPU readback (software encoder)
}

// NewEncoder opens an encoder. With cfg.Device set it prefers a hardware
// H.264 encoder on that device's adapter and falls back to the Microsoft
// software encoder; Info tells which one was chosen.
func NewEncoder(cfg EncoderConfig) (*Encoder, error) {
	if !validSize(cfg.Width, cfg.Height) || cfg.Width%2 != 0 || cfg.Height%2 != 0 {
		return nil, ErrBadSize
	}
	if cfg.FPS < 1 || cfg.FPS > 60 {
		cfg.FPS = 30
	}
	if cfg.Bitrate < 50_000 {
		cfg.Bitrate = 50_000
	}
	if cfg.KeyframeInterval <= 0 {
		cfg.KeyframeInterval = 10 * time.Second
	}
	if err := startMF(); err != nil {
		return nil, err
	}
	e := &Encoder{cfg: cfg, w: newWorker()}
	var err error
	e.w.do(func() { e.m, err = openEncoder(cfg) })
	if err != nil {
		e.w.stop()
		stopMF()
		return nil, err
	}
	e.info = e.m.info
	return e, nil
}

// Info describes the selected encoder.
func (e *Encoder) Info() EncoderInfo { return e.info }

// Stats returns the counters.
func (e *Encoder) Stats() EncoderStats {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stats
}

// RequestKeyframe makes the next encoded picture an IDR frame.
func (e *Encoder) RequestKeyframe() { e.keyReq.Store(true) }

// SetBitrate changes the target bitrate (bits per second) while running.
func (e *Encoder) SetBitrate(bps int) error {
	var err error
	if !e.run(func() { err = e.m.setBitrate(bps) }) {
		return ErrClosed
	}
	return err
}

// EncodeNV12 encodes one packed NV12 picture (Width x Height, Y plane followed
// by interleaved UV). ts is the capture time of the picture; it is returned in
// the Packet. The result is empty when the encoder skipped the picture (busy)
// or has not produced output yet.
func (e *Encoder) EncodeNV12(nv12 []byte, ts time.Duration) ([]Packet, error) {
	if len(nv12) < nv12Size(e.cfg.Width, e.cfg.Height) {
		return nil, ErrBadSize
	}
	return e.encode(ts, func(m *mfEncoder) ([]Packet, error) { return m.encodeCPU(nv12, ts) })
}

// EncodeFrame encodes a frame from the screen capturer. With a hardware
// encoder on the capturer's device the texture goes straight to the GPU
// encoder; otherwise the picture is read back to the CPU first. The frame must
// have the encoder's size.
func (e *Encoder) EncodeFrame(f *screen.Frame, ts time.Duration) ([]Packet, error) {
	if f == nil || f.Width != e.cfg.Width || f.Height != e.cfg.Height {
		return nil, ErrBadSize
	}
	return e.encode(ts, func(m *mfEncoder) ([]Packet, error) {
		if m.gpu {
			if f.Device() != e.cfg.Device {
				return nil, errors.New("vcodec: frame comes from a different device than the encoder")
			}
			return m.encodeTexture(f.Texture, ts)
		}
		buf, err := f.ReadNV12(e.cpuBuf)
		if err != nil {
			return nil, err
		}
		e.cpuBuf = buf
		return m.encodeCPU(buf, ts)
	})
}

func (e *Encoder) encode(ts time.Duration, fn func(*mfEncoder) ([]Packet, error)) ([]Packet, error) {
	var out []Packet
	var err error
	ok := e.run(func() {
		if e.keyReq.Swap(false) {
			e.m.forceKey = true
		}
		before := e.m.dropped
		out, err = fn(e.m)
		e.mu.Lock()
		e.stats.Frames++
		e.stats.Dropped += e.m.dropped - before
		if e.m.dropped > before {
			e.stats.Frames--
		}
		for _, p := range out {
			e.stats.Bytes += uint64(len(p.Data))
			if p.Keyframe {
				e.stats.Keyframes++
			}
		}
		e.mu.Unlock()
	})
	if !ok {
		return nil, ErrClosed
	}
	return out, err
}

// run executes f on the encoder thread unless the encoder is closed.
func (e *Encoder) run(f func()) bool {
	e.mu.Lock()
	closed := e.closed
	e.mu.Unlock()
	if closed {
		return false
	}
	return e.w.do(f)
}

// Close releases the encoder. It is safe to call more than once.
func (e *Encoder) Close() {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.closed = true
	e.mu.Unlock()
	e.w.do(e.m.close)
	e.w.stop()
	stopMF()
}
