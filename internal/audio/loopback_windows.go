//go:build windows

package audio

import (
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Loopback captures what a render endpoint plays (WASAPI loopback, shared
// mode, event driven) as 48 kHz mono float32: the reference of the echo
// canceller. It runs on its own audio goroutine, follows the default render
// device and reopens after device loss like the other streams. While the
// endpoint plays nothing WASAPI delivers no packets; the stream then makes
// zeros at the pace of the wall clock (see refSource) so that it never stalls.

// loopbackPoll is how long the loopback thread waits for a packet: the grid of
// the zero-filling of silence.
const loopbackPoll = 10 * time.Millisecond

var (
	kernel32    = windows.NewLazySystemDLL("kernel32.dll")
	procQPC     = kernel32.NewProc("QueryPerformanceCounter")
	procQPF     = kernel32.NewProc("QueryPerformanceFrequency")
	qpcFreq     int64
	qpcFreqOnce sync.Once
)

// qpcNow returns the performance counter in 100 ns units (0 if unavailable).
func qpcNow() int64 {
	qpcFreqOnce.Do(func() { procQPF.Call(uintptr(unsafe.Pointer(&qpcFreq))) })
	if qpcFreq <= 0 {
		return 0
	}
	var t int64
	procQPC.Call(uintptr(unsafe.Pointer(&t)))
	return t/qpcFreq*10_000_000 + t%qpcFreq*10_000_000/qpcFreq
}

type loopbackSession struct {
	*base
	src   refSource
	event bool
	buf   [FrameSamples * 4]float32
}

// openLoopback opens the loopback of the render endpoint id ("" = default),
// calling emit with consecutive mono samples from the loopback goroutine.
func openLoopback(id string, wake windows.Handle, emit func([]float32)) (session, error) {
	var lastErr error
	// Stereo first (AUTOCONVERTPCM mixes surround down to it and the channels
	// are averaged here); mono if the device refuses; without the event
	// callback if loopback with events is refused (old Windows).
	for _, useEvent := range [...]bool{true, false} {
		for _, ch := range [...]int{2, 1} {
			b, err := openBaseEx(FlowRender, id, ch, wake, streamFlagsLoopback, useEvent)
			if err != nil {
				lastErr = err
				if he, ok := err.(*HRESULTError); ok && (he.HR == 0x88890008 || he.HR == 0x80070057) {
					continue // unsupported format / invalid argument: try the next form
				}
				return nil, err
			}
			if b.service, err = b.client.getService(&iidIAudioCaptureClient); err == nil {
				err = b.client.start()
			}
			if err != nil {
				b.Close()
				return nil, err
			}
			s := &loopbackSession{base: b, event: useEvent}
			s.src.emit = emit
			s.src.start(time.Now(), qpcNow())
			return s, nil
		}
	}
	return nil, lastErr
}

func (s *loopbackSession) Pump(maxWait time.Duration) error {
	maxWait = min(maxWait, loopbackPoll)
	ms := uint32(maxWait / time.Millisecond)
	if ms == 0 {
		ms = 1
	}
	var r uint32
	var err error
	if s.event {
		r, err = windows.WaitForMultipleObjects(s.handles[:], false, ms)
	} else {
		r, err = windows.WaitForSingleObject(s.wake, ms)
	}
	if err != nil {
		return err
	}
	if r == waitObject0+1 && s.event {
		return nil // woken: let the runner look at its requests
	}
	if !s.event && r == waitObject0 {
		return nil
	}
	got := false
	for {
		var n uint32
		if hr := s.service.nextPacketSize(&n); int32(hr) < 0 {
			return hrErr("IAudioCaptureClient.GetNextPacketSize", hr)
		}
		if n == 0 {
			break
		}
		var data unsafe.Pointer
		var frames, flags uint32
		var devPos, qpc uint64
		hr := s.service.capGetBufferTS(&data, &frames, &flags, &devPos, &qpc)
		if int32(hr) < 0 {
			return hrErr("IAudioCaptureClient.GetBuffer", hr)
		}
		if frames == 0 || data == nil {
			s.service.capRelease(frames)
			break
		}
		s.consume(data, int(frames), flags, int64(qpc))
		if hr := s.service.capRelease(frames); int32(hr) < 0 {
			return hrErr("IAudioCaptureClient.ReleaseBuffer", hr)
		}
		got = true
	}
	if !got {
		s.src.idle(time.Now())
	}
	return nil
}

// consume downmixes one packet to mono (the average of the channels) and hands
// it to the reference timeline.
func (s *loopbackSession) consume(data unsafe.Pointer, frames int, flags uint32, qpc int64) {
	silent := flags&bufferFlagsSilent != 0
	discont := flags&bufferFlagsDataDiscontinuity != 0
	ch := s.channels
	var src []float32
	if !silent {
		src = unsafe.Slice((*float32)(data), frames*ch)
	}
	now := time.Now()
	for off := 0; off < frames; off += len(s.buf) {
		n := min(frames-off, len(s.buf))
		out := s.buf[:n]
		for i := range out {
			var v float32
			if !silent {
				if ch == 1 {
					v = src[off+i]
				} else {
					v = 0.5 * (src[(off+i)*2] + src[(off+i)*2+1])
				}
			}
			out[i] = sanitizeSample(v)
		}
		t := qpc
		if t > 0 {
			t += int64(off) * 10_000_000 / SampleRate
		}
		s.src.packet(now, t, out, discont && off == 0)
	}
}

func sanitizeSample(v float32) float32 {
	if !(v > -8 && v < 8) {
		if v >= 8 {
			return 8
		}
		if v <= -8 {
			return -8
		}
		return 0
	}
	return v
}

// Loopback is the WASAPI loopback stream of a render endpoint.
type Loopback struct {
	*runner
	wake windows.Handle
}

// LoopbackStream is what the engine needs of a loopback capture.
type LoopbackStream interface {
	// Start begins capturing what deviceID (a render device, DefaultDeviceID
	// for the default) plays. It returns immediately.
	Start(deviceID string)
	SetDevice(deviceID string)
	Stop()
	State() State
}

var _ LoopbackStream = (*Loopback)(nil)

// NewLoopback creates a stopped loopback stream. onSamples receives the mono
// reference in consecutive pieces of at most 960 samples on the loopback
// goroutine (valid only during the call); onState (optional) receives state
// changes.
func NewLoopback(onSamples func(samples []float32), onState func(State)) *Loopback {
	l := &Loopback{}
	l.wake, _ = windows.CreateEvent(nil, 0, 0, nil)
	l.runner = newRunner(runnerConfig{
		open:       func(id string) (session, error) { return openLoopback(id, l.wake, onSamples) },
		defaultID:  defaultDeviceID(FlowRender),
		signal:     func() { windows.SetEvent(l.wake) },
		initThread: initAudioThread,
		onState:    onState,
		pumpWait:   loopbackPoll,
	})
	return l
}

// Close stops the stream and releases the wake event. The Loopback must not be
// used afterwards.
func (l *Loopback) Close() {
	l.Stop()
	if l.wake != 0 {
		windows.CloseHandle(l.wake)
		l.wake = 0
	}
}

// OutputFormFactor returns the form factor of the render endpoint id ("" =
// the default render device).
func OutputFormFactor(id string) (FormFactor, error) {
	ff := FormFactorUnknown
	err := withCOM(func() error {
		enum, err := createEnumerator()
		if err != nil {
			return err
		}
		defer enum.release()
		var dev comObj
		if id == DefaultDeviceID {
			dev, err = enum.getDefaultEndpoint(eRender)
		} else {
			var wid *uint16
			if wid, err = windows.UTF16PtrFromString(id); err != nil {
				return err
			}
			dev, err = enum.getDevice(wid)
		}
		if err != nil {
			return err
		}
		defer dev.release()
		ff, err = dev.formFactor()
		return err
	})
	return ff, err
}
