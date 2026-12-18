//go:build windows

package audio

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	bufferDurationHNS = 200000 // 20 ms in 100 ns units
	stallTimeout      = 2 * time.Second
	hrBufferEmpty     = 0x08890001 // AUDCLNT_S_BUFFER_EMPTY, a success code
)

// base holds what capture and render sessions share.
type base struct {
	flow     Flow
	enum     comObj
	dev      comObj
	client   comObj
	service  comObj
	event    windows.Handle
	wake     windows.Handle
	handles  [2]windows.Handle
	id, name string
	bufSize  uint32
	channels int
	lastEv   time.Time
}

func (b *base) ID() string   { return b.id }
func (b *base) Name() string { return b.name }

// Close stops the stream and releases every COM object and handle.
func (b *base) Close() {
	if !b.client.nil() {
		b.client.stop()
	}
	b.service.release()
	b.client.release()
	b.dev.release()
	b.enum.release()
	if b.event != 0 {
		windows.CloseHandle(b.event)
	}
	*b = base{}
}

// openBase resolves the device, activates and initializes an IAudioClient with
// the requested channel count, and wires the event.
func openBase(flow Flow, id string, channels int, wake windows.Handle) (*base, error) {
	return openBaseEx(flow, id, channels, wake, 0, true)
}

// openBaseEx is openBase with extra stream flags (loopback) and the choice to
// run without the event callback (polling; the base then has no event).
func openBaseEx(flow Flow, id string, channels int, wake windows.Handle, extraFlags uint32, useEvent bool) (*base, error) {
	b := &base{flow: flow, wake: wake, channels: channels}
	ok := false
	defer func() {
		if !ok {
			b.Close()
		}
	}()

	var err error
	if b.enum, err = createEnumerator(); err != nil {
		return nil, err
	}
	if id == DefaultDeviceID {
		b.dev, err = b.enum.getDefaultEndpoint(flowCode(flow))
	} else {
		var wid *uint16
		if wid, err = windows.UTF16PtrFromString(id); err != nil {
			return nil, err
		}
		b.dev, err = b.enum.getDevice(wid)
	}
	if err != nil {
		return nil, err
	}
	if b.id, err = b.dev.id(); err != nil {
		return nil, err
	}
	b.name = b.dev.friendlyName()

	if b.client, err = b.dev.activate(&iidIAudioClient); err != nil {
		return nil, err
	}
	f := floatFormat(channels)
	flags := uint32(streamFlagsAutoConvertPCM|streamFlagsSrcDefaultQuality) | extraFlags
	if useEvent {
		flags |= streamFlagsEventCallback
	}
	if err = b.client.initialize(flags, bufferDurationHNS, &f); err != nil {
		return nil, err
	}
	if useEvent {
		if b.event, err = windows.CreateEvent(nil, 0, 0, nil); err != nil {
			return nil, err
		}
		if err = b.client.setEventHandle(b.event); err != nil {
			return nil, err
		}
	}
	if b.bufSize, err = b.client.bufferSize(); err != nil {
		return nil, err
	}
	b.handles = [2]windows.Handle{b.event, wake}
	b.lastEv = time.Now()
	ok = true
	return b, nil
}

// wait blocks for a device event, a wake signal or the timeout. It returns true
// when the device event fired.
func (b *base) wait(maxWait time.Duration) (bool, error) {
	ms := uint32(maxWait / time.Millisecond)
	if ms == 0 {
		ms = 1
	}
	r, err := windows.WaitForMultipleObjects(b.handles[:], false, ms)
	switch {
	case err != nil:
		return false, err
	case r == waitObject0:
		b.lastEv = time.Now()
		return true, nil
	case r == waitObject0+1:
		return false, nil
	default: // timeout
		if time.Since(b.lastEv) > stallTimeout {
			return false, ErrStalled
		}
		return false, nil
	}
}

// ---------------- capture ----------------

type captureSession struct {
	*base
	onFrame func([]float32)
	acc     [FrameSamples]float32
	fill    int
}

func openCapture(id string, wake windows.Handle, onFrame func([]float32)) (session, error) {
	// Ask the engine for mono (AUTOCONVERTPCM mixes down); fall back to stereo
	// and downmix here if the device refuses.
	var lastErr error
	for _, ch := range [...]int{1, 2} {
		b, err := openBase(FlowCapture, id, ch, wake)
		if err != nil {
			lastErr = err
			if he, ok := err.(*HRESULTError); ok && he.HR == 0x88890008 {
				continue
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
		return &captureSession{base: b, onFrame: onFrame}, nil
	}
	return nil, lastErr
}

func (s *captureSession) Pump(maxWait time.Duration) error {
	fired, err := s.wait(maxWait)
	if err != nil || !fired {
		return err
	}
	for {
		var n uint32
		if hr := s.service.nextPacketSize(&n); int32(hr) < 0 {
			return hrErr("IAudioCaptureClient.GetNextPacketSize", hr)
		}
		if n == 0 {
			return nil
		}
		var data unsafe.Pointer
		var frames, flags uint32
		hr := s.service.capGetBuffer(&data, &frames, &flags)
		if int32(hr) < 0 {
			return hrErr("IAudioCaptureClient.GetBuffer", hr)
		}
		if frames == 0 || data == nil {
			s.service.capRelease(frames)
			return nil
		}
		s.consume(data, int(frames), flags&bufferFlagsSilent != 0)
		if hr := s.service.capRelease(frames); int32(hr) < 0 {
			return hrErr("IAudioCaptureClient.ReleaseBuffer", hr)
		}
	}
}

func (s *captureSession) consume(data unsafe.Pointer, frames int, silent bool) {
	ch := s.channels
	var src []float32
	if !silent {
		src = unsafe.Slice((*float32)(data), frames*ch)
	}
	for i := 0; i < frames; i++ {
		var v float32
		if !silent {
			if ch == 1 {
				v = src[i]
			} else {
				v = 0.5 * (src[2*i] + src[2*i+1])
			}
		}
		s.acc[s.fill] = v
		s.fill++
		if s.fill == FrameSamples {
			s.fill = 0
			s.onFrame(s.acc[:])
		}
	}
}

// ---------------- render ----------------

type renderSession struct {
	*base
	fillFn func([]float32)
	// stereo, if set, replaces fillFn: it fills left and right separately.
	stereo func(l, r []float32)
	pend   [FrameSamples]float32
	pendR  [FrameSamples]float32
	pos    int
}

func openRender(id string, wake windows.Handle, fill func([]float32), stereo func(l, r []float32)) (session, error) {
	b, err := openBase(FlowRender, id, 2, wake)
	if err != nil {
		return nil, err
	}
	s := &renderSession{base: b, fillFn: fill, stereo: stereo, pos: FrameSamples}
	if b.service, err = b.client.getService(&iidIAudioRenderClient); err == nil {
		// Prime the whole buffer so playback starts without an underrun.
		err = s.write(int(b.bufSize))
		if err == nil {
			err = b.client.start()
		}
	}
	if err != nil {
		b.Close()
		return nil, err
	}
	return s, nil
}

func (s *renderSession) Pump(maxWait time.Duration) error {
	fired, err := s.wait(maxWait)
	if err != nil || !fired {
		return err
	}
	pad, err := s.client.currentPadding()
	if err != nil {
		return err
	}
	if pad >= s.bufSize {
		return nil
	}
	return s.write(int(s.bufSize - pad))
}

// write pushes up to avail frames, pulling 960-sample mono frames from the
// callback as needed. The mono signal is duplicated to both channels.
func (s *renderSession) write(avail int) error {
	for avail > 0 {
		if s.pos >= FrameSamples {
			clear(s.pend[:])
			if s.stereo != nil {
				clear(s.pendR[:])
				s.stereo(s.pend[:], s.pendR[:])
			} else {
				s.fillFn(s.pend[:])
			}
			s.pos = 0
		}
		n := min(avail, FrameSamples-s.pos)
		var data unsafe.Pointer
		if hr := s.service.renGetBuffer(uint32(n), &data); int32(hr) < 0 {
			return hrErr("IAudioRenderClient.GetBuffer", hr)
		}
		dst := unsafe.Slice((*float32)(data), n*2)
		if s.stereo != nil {
			for i := 0; i < n; i++ {
				dst[2*i], dst[2*i+1] = s.pend[s.pos+i], s.pendR[s.pos+i]
			}
		} else {
			for i := 0; i < n; i++ {
				v := s.pend[s.pos+i]
				dst[2*i], dst[2*i+1] = v, v
			}
		}
		if hr := s.service.renRelease(uint32(n), 0); int32(hr) < 0 {
			return hrErr("IAudioRenderClient.ReleaseBuffer", hr)
		}
		s.pos += n
		avail -= n
	}
	return nil
}

// ---------------- public streams ----------------

// Capture is the WASAPI microphone stream.
type Capture struct {
	*runner
	wake windows.Handle
}

var _ CaptureStream = (*Capture)(nil)

// NewCapture creates a stopped capture stream. onFrame receives 960-sample mono
// frames on the audio thread; onState (optional) receives state changes.
func NewCapture(onFrame func(frame []float32), onState func(State)) *Capture {
	c := &Capture{}
	c.wake, _ = windows.CreateEvent(nil, 0, 0, nil)
	c.runner = newRunner(runnerConfig{
		open:       func(id string) (session, error) { return openCapture(id, c.wake, onFrame) },
		defaultID:  defaultDeviceID(FlowCapture),
		signal:     func() { windows.SetEvent(c.wake) },
		initThread: initAudioThread,
		onState:    onState,
	})
	return c
}

// Render is the WASAPI playback stream.
type Render struct {
	*runner
	wake   windows.Handle
	stereo func(l, r []float32) // set before Start
}

var _ StereoRenderStream = (*Render)(nil)

// NewRender creates a stopped render stream. fill must write 960 mono samples.
func NewRender(fill func(frame []float32), onState func(State)) *Render {
	r := &Render{}
	r.wake, _ = windows.CreateEvent(nil, 0, 0, nil)
	r.runner = newRunner(runnerConfig{
		open:       func(id string) (session, error) { return openRender(id, r.wake, fill, r.stereo) },
		defaultID:  defaultDeviceID(FlowRender),
		signal:     func() { windows.SetEvent(r.wake) },
		initThread: initAudioThread,
		onState:    onState,
	})
	return r
}

// SetStereoFill makes the stream play a stereo signal: fill then gets the left
// and the right channel (960 samples each, zeroed) instead of the mono frame
// the constructor was given, which is no longer called. It must be called
// before Start.
func (r *Render) SetStereoFill(fill func(l, r []float32)) { r.stereo = fill }

// Close stops the stream and releases the wake event. The Capture must not be
// used afterwards.
func (c *Capture) Close() {
	c.Stop()
	if c.wake != 0 {
		windows.CloseHandle(c.wake)
		c.wake = 0
	}
}

// Close stops the stream and releases the wake event. The Render must not be
// used afterwards.
func (r *Render) Close() {
	r.Stop()
	if r.wake != 0 {
		windows.CloseHandle(r.wake)
		r.wake = 0
	}
}
