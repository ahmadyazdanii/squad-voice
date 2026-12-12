// Package appaudio captures the sound of one application, or of the whole
// system except one application, with Windows "process loopback"
// (ActivateAudioInterfaceAsync with VIRTUAL_AUDIO_DEVICE_PROCESS_LOOPBACK,
// Windows 10 version 2004, build 19041, or newer). It needs no driver and no
// cgo: the COM interfaces are driven through vtables from pure Go.
//
// It is a standalone, reusable package. Screen share sound uses it first; a
// music player can use it the same way:
//
//	if !appaudio.Supported() { ... }
//	list, _ := appaudio.ListSessions()            // who produces sound now
//	c, err := appaudio.Start(appaudio.Config{
//	    PID: pid, Mode: appaudio.IncludeProcessTree,
//	    OnFrame: func(f appaudio.Frame) { /* 20 ms, 48 kHz stereo float32 */ },
//	})
//	defer c.Stop()
//
// The capture delivers an unbroken sequence of 20 ms frames: while the target
// plays nothing (the system sends no packets then) it delivers frames flagged
// Silent, at the normal cadence, so a consumer never has to guess whether the
// capture is alive. What to do with long silence (for example stop sending,
// "DTX") is up to the consumer.
//
// Everything except the Windows code (the framer, the types) builds and is
// tested on every platform; elsewhere Supported reports false and Start and
// ListSessions fail with ErrUnsupported.
package appaudio

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"time"
)

// Stream format of the delivered frames.
const (
	SampleRate = 48000
	Channels   = 2
	// FrameSamples is the number of sample frames (per channel) in a Frame.
	FrameSamples = 960
	// FrameValues is the length of Frame.Samples: FrameSamples x Channels.
	FrameValues = FrameSamples * Channels
	// FrameDuration is the length of one Frame.
	FrameDuration = 20 * time.Millisecond
	// MinBuild is the first Windows build with process loopback capture
	// (Windows 10 version 2004).
	MinBuild = 19041
)

// Errors.
var (
	// ErrUnsupported: this system cannot capture per-process sound (older than
	// Windows 10 version 2004, or not Windows).
	ErrUnsupported = errors.New("appaudio: capturing one application's sound needs Windows 10 version 2004 or newer")
	// ErrTargetExited is the reason a capture of a process ended because the
	// process (and with it the sound) is gone.
	ErrTargetExited = errors.New("appaudio: the captured process exited")
	// ErrNoSuchProcess: the process to capture does not exist.
	ErrNoSuchProcess = errors.New("appaudio: no such process")
	// ErrActivateTimeout: Windows did not answer the activation request.
	ErrActivateTimeout = errors.New("appaudio: activating the capture timed out")
	// ErrStopped is returned by calls on a stopped capture.
	ErrStopped = errors.New("appaudio: stopped")
)

// HRESULTError is a failed COM call.
type HRESULTError struct {
	Op string
	HR uint32
}

func (e *HRESULTError) Error() string {
	return fmt.Sprintf("appaudio: %s failed: HRESULT 0x%08X", e.Op, e.HR)
}

// Mode says which sound is captured.
type Mode int

// Modes (the values are PROCESS_LOOPBACK_MODE of the SDK).
const (
	// IncludeProcessTree captures only the target process and the processes it
	// started (a browser's audio process is a child of the browser).
	IncludeProcessTree Mode = 0
	// ExcludeProcessTree captures everything the system plays except the
	// target process tree. With the own PID it gives "all sound but ours".
	ExcludeProcessTree Mode = 1
)

func (m Mode) String() string {
	if m == ExcludeProcessTree {
		return "exclude"
	}
	return "include"
}

// Frame is 20 ms of captured sound.
type Frame struct {
	// Samples is FrameValues interleaved stereo float32 samples (L R L R ...),
	// 48 kHz, nominally -1..1. It is only valid during the OnFrame call.
	Samples []float32
	// Silent is true when the frame is silence: the packets were flagged
	// silent, or held only digital zeros, or none arrived.
	Silent bool
	// At is the approximate capture time of the first sample.
	At time.Time
}

// State is a state of a running capture, reported through Config.OnState.
type State int

// States.
const (
	// StateRunning: frames are flowing (reported again after a restart).
	StateRunning State = iota
	// StateRetrying: the capture device went away or failed (the error says
	// why); the capture is being reopened.
	StateRetrying
	// StateEnded: the capture ended by itself and will deliver no more frames;
	// the error says why (ErrTargetExited if the process exited).
	StateEnded
)

func (s State) String() string { return [...]string{"running", "retrying", "ended"}[s] }

// Config configures Start.
type Config struct {
	// PID is the target process.
	PID uint32
	// Mode selects the captured sound (default IncludeProcessTree).
	Mode Mode
	// OnFrame receives every 20 ms frame, on the capture thread. It must not
	// block, and must copy what it keeps.
	OnFrame func(Frame)
	// OnState, if set, is called on state changes, on the capture thread.
	OnState func(State, error)
}

// Stats is a snapshot of a capture.
type Stats struct {
	// Frames counts the frames delivered, SilentFrames those flagged silent.
	Frames, SilentFrames uint64
	// Packets counts the packets the system delivered.
	Packets uint64
	// Peak is the highest absolute sample value delivered since Start.
	Peak float32
	// Restarts counts reopenings after a device failure.
	Restarts int
}

// Session is an audio session: one application's sound stream on a playback
// device, as listed by ListSessions.
type Session struct {
	// PID is the owning process (0 for the system sounds session).
	PID uint32
	// Exe is the executable file name of the process ("" if unknown).
	Exe string
	// DisplayName is the name the application gave its session, or else the
	// executable name without ".exe".
	DisplayName string
	// Active is true while the session is playing a stream.
	Active bool
	// System is the Windows system sounds session.
	System bool
}

// Producing returns the sessions of list that are active and not the system
// sounds, in their order.
func Producing(list []Session) []Session {
	var out []Session
	for _, s := range list {
		if s.Active && !s.System && s.PID != 0 {
			out = append(out, s)
		}
	}
	return out
}

// framer turns packets of any size into 20 ms frames at a steady cadence.
// It is not safe for concurrent use; the Windows capture thread owns one.
type framer struct {
	emit func(Frame)

	acc   [FrameValues]float32
	n     int       // values in acc
	sound bool      // some value in acc is above digital silence
	next  time.Time // capture time of the first sample of the next frame
	init  bool
}

const (
	// resyncSlack: when a frame completes this far from when it was due, the
	// clock restarts from now (a stall of the capture, a burst of packets).
	resyncSlack = 60 * time.Millisecond
	// idleGrace is how long past its due time an unfinished frame (or a
	// missing one) is waited for before it is padded or made up as silence.
	idleGrace = 30 * time.Millisecond
	// digitalSilence is the sample magnitude below which a frame is silence (half
	// a 16-bit step).
	digitalSilence = 1.0 / 65536
)

// write adds frames sample frames. samples holds frames*Channels interleaved
// values, or is nil for silence. silent flags the packet as silent.
func (f *framer) write(samples []float32, frames int, silent bool, now time.Time) {
	if !f.init {
		f.init = true
		f.next = now.Add(-time.Duration(frames) * time.Second / SampleRate)
	}
	done := 0
	for done < frames {
		take := min(frames-done, (FrameValues-f.n)/Channels)
		dst := f.acc[f.n : f.n+take*Channels]
		if samples == nil || silent {
			clear(dst)
		} else {
			src := samples[done*Channels : (done+take)*Channels]
			copy(dst, src)
			if !f.sound {
				// The system often sends packets of plain zeros without the silent
				// flag when nothing plays; those are silence as well.
				for _, v := range src {
					if !(v > -digitalSilence && v < digitalSilence) {
						f.sound = true
						break
					}
				}
			}
		}
		f.n += take * Channels
		done += take
		if f.n == FrameValues {
			f.flush(now, true)
		}
	}
}

// flush emits the (full or padded) frame. real is true for a frame completed
// by data arriving now, which re-anchors the clock when it is far off.
func (f *framer) flush(now time.Time, real bool) {
	if real {
		due := f.next.Add(FrameDuration)
		if d := now.Sub(due); d > resyncSlack || d < -resyncSlack {
			f.next = now.Add(-FrameDuration)
		}
	}
	f.emit(Frame{Samples: f.acc[:], Silent: !f.sound, At: f.next})
	f.next = f.next.Add(FrameDuration)
	f.n, f.sound = 0, false
}

// idle is called when no packet arrived for a while (and also now and then
// while packets flow). It finishes a stuck partial frame with silence and
// makes up the frames that nothing was captured for, so the cadence of
// frames holds while the target is quiet.
func (f *framer) idle(now time.Time) {
	if !f.init {
		f.init = true
		f.next = now
		return
	}
	for now.Sub(f.next.Add(FrameDuration)) >= idleGrace {
		if f.n > 0 {
			clear(f.acc[f.n:])
			f.flush(now, false)
			continue
		}
		clear(f.acc[:])
		f.sound = false
		f.emit(Frame{Samples: f.acc[:], Silent: true, At: f.next})
		f.next = f.next.Add(FrameDuration)
	}
}

// meter wraps the frame callback with the statistics.
type meter struct {
	mu sync.Mutex
	st Stats
}

func (m *meter) frame(f Frame) {
	var peak float32
	if !f.Silent {
		for _, v := range f.Samples {
			a := v
			if a < 0 {
				a = -a
			}
			if a > peak {
				peak = a
			}
		}
	}
	m.mu.Lock()
	m.st.Frames++
	if f.Silent {
		m.st.SilentFrames++
	}
	if peak > m.st.Peak && !math.IsNaN(float64(peak)) {
		m.st.Peak = peak
	}
	m.mu.Unlock()
}

func (m *meter) packet() {
	m.mu.Lock()
	m.st.Packets++
	m.mu.Unlock()
}

func (m *meter) restart() {
	m.mu.Lock()
	m.st.Restarts++
	m.mu.Unlock()
}

func (m *meter) stats() Stats {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.st
}
