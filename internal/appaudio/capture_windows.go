//go:build windows

package appaudio

import (
	"errors"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Capture is a running capture. Create it with Start, end it with Stop.
type Capture struct {
	cfg    Config
	stopEv windows.Handle
	done   chan struct{}
	ready  chan error

	stopOnce sync.Once
	mu       sync.Mutex
	err      error
	m        meter
}

// Tunables of the capture loop.
const (
	bufferDurationHNS = 200000 // 20 ms in 100 ns units
	// loopWait is the longest the thread sleeps without a packet; it is also
	// how often the framer gets to make up frames while the target is quiet.
	loopWait    = 10 * time.Millisecond
	retryDelay  = 500 * time.Millisecond
	maxRetries  = 6
	retryWindow = 30 * time.Second
)

// Start opens the capture and returns once Windows accepted it (or with the
// error that stopped it: ErrUnsupported on an old system, ErrNoSuchProcess,
// an HRESULTError). Frames then arrive on a dedicated thread until Stop, until
// the target process exits (StateEnded with ErrTargetExited) or until the
// capture fails for good. A failing device is reopened a few times first.
func Start(cfg Config) (*Capture, error) {
	if cfg.OnFrame == nil {
		return nil, errors.New("appaudio: OnFrame is required")
	}
	if cfg.PID == 0 {
		return nil, ErrNoSuchProcess
	}
	if !Supported() {
		return nil, ErrUnsupported
	}
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, err
	}
	c := &Capture{cfg: cfg, stopEv: ev, done: make(chan struct{}), ready: make(chan error, 1)}
	go c.run()
	if err := <-c.ready; err != nil {
		<-c.done
		windows.CloseHandle(ev)
		return nil, err
	}
	return c, nil
}

// Stop ends the capture and waits for its thread. It is safe to call more than
// once and after the capture ended by itself.
func (c *Capture) Stop() {
	c.stopOnce.Do(func() { windows.SetEvent(c.stopEv) })
	<-c.done
	c.mu.Lock()
	ev := c.stopEv
	c.stopEv = 0
	c.mu.Unlock()
	if ev != 0 {
		windows.CloseHandle(ev)
	}
}

// Done is closed when the capture ended, by Stop or by itself.
func (c *Capture) Done() <-chan struct{} { return c.done }

// Err says why the capture ended by itself (nil while running and after Stop).
func (c *Capture) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Stats returns a snapshot.
func (c *Capture) Stats() Stats { return c.m.stats() }

func (c *Capture) state(s State, err error) {
	if f := c.cfg.OnState; f != nil {
		f(s, err)
	}
}

func (c *Capture) fail(err error) {
	c.mu.Lock()
	c.err = err
	c.mu.Unlock()
	c.state(StateEnded, err)
}

// run is the capture thread.
func (c *Capture) run() {
	defer close(c.done)
	cleanup := initThread()
	defer cleanup()

	var proc windows.Handle // the target, to notice that it exited
	if c.cfg.Mode == IncludeProcessTree {
		h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, c.cfg.PID)
		switch {
		case err == nil:
			proc = h
			defer windows.CloseHandle(h)
			if ev, _ := windows.WaitForSingleObject(h, 0); ev == windows.WAIT_OBJECT_0 {
				c.ready <- ErrNoSuchProcess // already gone
				return
			}
		case errors.Is(err, windows.ERROR_INVALID_PARAMETER):
			c.ready <- ErrNoSuchProcess
			return
		}
		// Access denied (an elevated process): capture works, the exit is not seen.
	}

	fr := &framer{emit: func(f Frame) { c.m.frame(f); c.cfg.OnFrame(f) }}
	first := true
	var failures []time.Time
	for {
		s, err := openSession(c.cfg, c.stopEv, proc, &c.m)
		if first {
			c.ready <- err
			first = false
			if err != nil {
				return
			}
		}
		var perr error
		if err != nil {
			perr = err
		} else {
			c.state(StateRunning, nil)
			perr = s.pump(fr)
			s.close()
		}
		switch {
		case errors.Is(perr, errStopped):
			return
		case errors.Is(perr, ErrTargetExited):
			c.fail(ErrTargetExited)
			return
		}
		// A device error: reopen, but not forever.
		now := time.Now()
		failures = append(failures, now)
		for len(failures) > 0 && now.Sub(failures[0]) > retryWindow {
			failures = failures[1:]
		}
		if len(failures) > maxRetries {
			c.fail(perr)
			return
		}
		c.m.restart()
		c.state(StateRetrying, perr)
		if r, _ := windows.WaitForSingleObject(c.stopEv, uint32(retryDelay/time.Millisecond)); r == windows.WAIT_OBJECT_0 {
			return
		}
		if proc != 0 {
			if r, _ := windows.WaitForSingleObject(proc, 0); r == windows.WAIT_OBJECT_0 {
				c.fail(ErrTargetExited)
				return
			}
		}
		fr = &framer{emit: fr.emit} // a fresh clock after the pause
	}
}

var errStopped = errors.New("appaudio: stop requested")

// session is one opened IAudioClient with its capture service.
type session struct {
	client  comObj
	service comObj
	event   windows.Handle
	handles []windows.Handle
	float   bool
	m       *meter
	conv    []float32
}

// openSession activates the process loopback client and starts it. The format
// is explicit (the process loopback client has no mix format): 48 kHz stereo
// float, or, if the system refuses it, 16-bit PCM converted here.
func openSession(cfg Config, stopEv, proc windows.Handle, m *meter) (*session, error) {
	client, err := activateProcessLoopback(cfg.PID, cfg.Mode)
	if err != nil {
		return nil, err
	}
	s := &session{client: client, m: m}
	ok := false
	defer func() {
		if !ok {
			s.close()
		}
	}()
	flags := uint32(streamFlagsLoopback | streamFlagsEventCallback)
	f := floatFormat()
	err = client.initialize(flags, bufferDurationHNS, &f)
	s.float = true
	if he := (*HRESULTError)(nil); errors.As(err, &he) && (he.HR == hrUnsupFormat || he.HR == hrInvalidArg) {
		// A client that failed Initialize cannot be initialized again: take a new one.
		client.release()
		if client, err = activateProcessLoopback(cfg.PID, cfg.Mode); err != nil {
			s.client = comObj{}
			return nil, err
		}
		s.client = client
		p := pcm16Format()
		err = client.initialize(flags, bufferDurationHNS, &p)
		s.float = false
	}
	if err != nil {
		return nil, err
	}
	if s.event, err = windows.CreateEvent(nil, 0, 0, nil); err != nil {
		return nil, err
	}
	if err = client.setEventHandle(s.event); err != nil {
		return nil, err
	}
	if s.service, err = client.getService(&iidIAudioCaptureClient); err != nil {
		return nil, err
	}
	if err = client.start(); err != nil {
		return nil, err
	}
	s.handles = []windows.Handle{s.event, stopEv}
	if proc != 0 {
		s.handles = append(s.handles, proc)
	}
	ok = true
	return s, nil
}

func (s *session) close() {
	if !s.client.nil() {
		s.client.stop()
	}
	s.service.release()
	s.client.release()
	if s.event != 0 {
		windows.CloseHandle(s.event)
	}
	*s = session{}
}

// pump moves packets into the framer until stop (errStopped), the target's
// exit (ErrTargetExited) or a device error.
func (s *session) pump(fr *framer) error {
	for {
		r, err := windows.WaitForMultipleObjects(s.handles, false, uint32(loopWait/time.Millisecond))
		if err != nil {
			return err
		}
		switch r {
		case windows.WAIT_OBJECT_0:
			if err := s.drain(fr); err != nil {
				return err
			}
		case windows.WAIT_OBJECT_0 + 1:
			return errStopped
		case windows.WAIT_OBJECT_0 + 2:
			// The process is gone; hand over what is left first.
			_ = s.drain(fr)
			fr.idle(time.Now().Add(time.Second))
			return ErrTargetExited
		}
		fr.idle(time.Now())
	}
}

// drain reads every packet that is ready.
func (s *session) drain(fr *framer) error {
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
		if frames > 0 {
			s.m.packet()
			s.deliver(fr, data, int(frames), flags&bufferFlagsSilent != 0)
		}
		if hr := s.service.capRelease(frames); int32(hr) < 0 {
			return hrErr("IAudioCaptureClient.ReleaseBuffer", hr)
		}
	}
}

func (s *session) deliver(fr *framer, data unsafe.Pointer, frames int, silent bool) {
	now := time.Now()
	if silent || data == nil {
		fr.write(nil, frames, true, now)
		return
	}
	if s.float {
		fr.write(unsafe.Slice((*float32)(data), frames*Channels), frames, false, now)
		return
	}
	src := unsafe.Slice((*int16)(data), frames*Channels)
	if cap(s.conv) < len(src) {
		s.conv = make([]float32, len(src))
	}
	out := s.conv[:len(src)]
	for i, v := range src {
		out[i] = float32(v) / 32768
	}
	fr.write(out, frames, false, now)
}
