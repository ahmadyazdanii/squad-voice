//go:build windows

package screen

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	poolBuffers         = 3
	outputRing          = 6
	idleRepeat          = 250 * time.Millisecond // re-deliver a static picture this often
	resizeSettle        = 400 * time.Millisecond // output size follows the source after this
	pixelFormatB8G8R8A8 = 87                     // DirectXPixelFormat.B8G8R8A8UIntNormalized
)

var (
	kernel32              = windows.NewLazySystemDLL("kernel32.dll")
	procSetThreadPriority = kernel32.NewProc("SetThreadPriority")
	procGetCurrentThread  = kernel32.NewProc("GetCurrentThread")
)

// IsSupported reports whether Windows.Graphics.Capture is available (Windows 10
// 1803 or newer).
func IsSupported() bool {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	undo := initThread()
	defer undo()
	f, err := activationFactory(clsNameGraphicsCaptureSession, &iidCaptureSessionStatics)
	if err != nil {
		return false
	}
	defer f.release()
	var ok byte
	if f.call(6, uintptr(unsafe.Pointer(&ok))) != 0 { // IsSupported
		return false
	}
	return ok != 0
}

// Capturer captures one source and delivers NV12 frames until Stop.
type Capturer struct {
	src  Source
	opts Options
	h    Handler

	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once

	mu         sync.Mutex
	dev        *Device
	stats      Stats
	outW, outH int
	endErr     error
}

// Start begins capturing src. It returns once capture is running (or failed).
// All COM work happens on a dedicated locked OS thread inside the capturer, so
// Start and Stop may be called from any goroutine.
func Start(src Source, opts Options, h Handler) (*Capturer, error) {
	if h.OnFrame == nil {
		return nil, errors.New("screen: Handler.OnFrame is required")
	}
	if opts.FPS <= 0 {
		opts.FPS = 30
	}
	if opts.FPS > 60 {
		opts.FPS = 60
	}
	c := &Capturer{src: src, opts: opts, h: h, stop: make(chan struct{}), done: make(chan struct{})}
	ready := make(chan error, 1)
	go c.run(ready)
	if err := <-ready; err != nil {
		<-c.done
		return nil, err
	}
	return c, nil
}

// Stop ends the capture and releases everything. It blocks until the capture
// thread has finished, so no callback runs after it returns. Safe to call twice.
func (c *Capturer) Stop() {
	c.stopOnce.Do(func() { close(c.stop) })
	<-c.done
}

// Done is closed when the capture thread has exited (after Stop, or when the
// source ended on its own).
func (c *Capturer) Done() <-chan struct{} { return c.done }

// Err returns why the capture ended on its own, if it did.
func (c *Capturer) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.endErr
}

// Device returns the D3D11 device frames live on, for creating the matching
// hardware encoder. It is closed when the capturer stops.
func (c *Capturer) Device() *Device {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dev
}

// OutputSize is the size of the frames currently delivered.
func (c *Capturer) OutputSize() (w, h int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.outW, c.outH
}

// Stats returns a snapshot of the counters.
func (c *Capturer) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}

// grab holds the WinRT objects of a running capture.
type grab struct {
	item, d3dDev, pool, session comObj
	conv                        *converter
	poolW, poolH                int32
}

func (g *grab) close() {
	if !g.session.isNil() {
		g.session.close()
		g.session.release()
	}
	if !g.pool.isNil() {
		g.pool.close()
		g.pool.release()
	}
	g.d3dDev.release()
	g.item.release()
	if g.conv != nil {
		g.conv.close()
	}
	*g = grab{}
}

func (c *Capturer) run(ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(c.done)
	undo := initThread()
	defer undo()
	h, _, _ := procGetCurrentThread.Call()
	prio := -1 // THREAD_PRIORITY_BELOW_NORMAL: the game and voice come first
	procSetThreadPriority.Call(h, uintptr(prio))

	dev, err := OpenDeviceForMonitor(monitorOf(c.src))
	if err != nil {
		ready <- err
		return
	}
	c.mu.Lock()
	c.dev = dev
	c.mu.Unlock()
	defer dev.Close()

	var g grab
	defer g.close()
	if err := c.open(dev, &g); err != nil {
		ready <- err
		return
	}
	ready <- nil
	c.loop(dev, &g)
}

// open creates the capture item, frame pool and session and starts capturing.
func (c *Capturer) open(dev *Device, g *grab) (err error) {
	defer func() {
		if err != nil {
			g.close()
		}
	}()

	interop, err := activationFactory(clsNameGraphicsCaptureItem, &iidIGraphicsCaptureItemInterop)
	if err != nil {
		return fmt.Errorf("screen: capture is not available: %w", err)
	}
	defer interop.release()
	var p unsafe.Pointer
	if c.src.Kind == KindMonitor {
		err = hrErr("CreateForMonitor", interop.call(4, c.src.Monitor, uintptr(unsafe.Pointer(&iidIGraphicsCaptureItem)), uintptr(unsafe.Pointer(&p))))
	} else {
		err = hrErr("CreateForWindow", interop.call(3, c.src.HWND, uintptr(unsafe.Pointer(&iidIGraphicsCaptureItem)), uintptr(unsafe.Pointer(&p))))
	}
	if err != nil {
		return err
	}
	g.item = comObj{p}

	var size [2]int32
	if err = hrErr("GraphicsCaptureItem.Size", g.item.call(7, uintptr(unsafe.Pointer(&size)))); err != nil {
		return err
	}
	if size[0] <= 0 || size[1] <= 0 {
		return errors.New("screen: the source has no visible area")
	}

	// The WinRT IDirect3DDevice wrapping our D3D11 device.
	dxgi, err := dev.dev.query(&iidIDXGIDevice)
	if err != nil {
		return err
	}
	var insp unsafe.Pointer
	r, _, _ := procCreateD3DDeviceFromD.Call(uintptr(dxgi.p), uintptr(unsafe.Pointer(&insp)))
	dxgi.release()
	if err = hrErr("CreateDirect3D11DeviceFromDXGIDevice", r); err != nil {
		return err
	}
	inspObj := comObj{insp}
	g.d3dDev, err = inspObj.query(&iidIDirect3DDevice)
	inspObj.release()
	if err != nil {
		return err
	}

	statics, err := activationFactory(clsNameFramePool, &iidFramePoolStatics2)
	if err != nil {
		return err
	}
	defer statics.release()
	p = nil
	packed := uintptr(uint32(size[0])) | uintptr(uint32(size[1]))<<32 // SizeInt32 by value
	r = statics.call(6, uintptr(g.d3dDev.p), pixelFormatB8G8R8A8, poolBuffers, packed, uintptr(unsafe.Pointer(&p)))
	if err = hrErr("CreateFreeThreaded", r); err != nil {
		return err
	}
	g.pool = comObj{p}
	g.poolW, g.poolH = size[0], size[1]

	p = nil
	if err = hrErr("CreateCaptureSession", g.pool.call(10, uintptr(g.item.p), uintptr(unsafe.Pointer(&p)))); err != nil {
		return err
	}
	g.session = comObj{p}
	// Cursor capture needs IGraphicsCaptureSession2 (Windows 10 2004); older
	// systems always include the cursor.
	if s2, qerr := g.session.query(&iidCaptureSession2); qerr == nil {
		cursor := uintptr(0)
		if c.opts.Cursor {
			cursor = 1
		}
		s2.call(7, cursor) // put_IsCursorCaptureEnabled
		s2.release()
	}
	// The yellow capture border is deliberately left on: it tells the user
	// that the screen is being shared.
	if err = hrErr("StartCapture", g.session.call(6)); err != nil {
		return err
	}

	ow, oh := FitSize(int(size[0]), int(size[1]), c.opts.MaxW, c.opts.MaxH)
	if g.conv, err = newConverter(dev, int(size[0]), int(size[1]), ow, oh, outputRing); err != nil {
		return err
	}
	c.mu.Lock()
	c.outW, c.outH = ow, oh
	c.mu.Unlock()
	return nil
}

// loop polls the frame pool at the target rate until stopped or the source ends.
func (c *Capturer) loop(dev *Device, g *grab) {
	tick := time.NewTicker(time.Second / time.Duration(c.opts.FPS))
	defer tick.Stop()

	state := StateRunning
	setState := func(s State, err error) {
		if s == state {
			return
		}
		state = s
		if s == StateEnded {
			c.mu.Lock()
			c.endErr = err
			c.mu.Unlock()
		}
		if c.h.OnState != nil {
			c.h.OnState(s, err)
		}
	}

	var (
		last      *nv12Target
		lastSent  = time.Now()
		pendW     int
		pendH     int
		pendSince time.Time
		frame     Frame
	)
	frame.dev = dev
	deliver := func(t *nv12Target, repeat bool) {
		frame.Texture, frame.Width, frame.Height = t.tex.p, g.conv.outW, g.conv.outH
		frame.Captured, frame.Repeat = time.Now(), repeat
		lastSent = frame.Captured
		c.mu.Lock()
		c.stats.Delivered++
		if repeat {
			c.stats.Repeated++
		}
		c.mu.Unlock()
		c.h.OnFrame(&frame)
	}

	for {
		select {
		case <-c.stop:
			return
		case <-tick.C:
		}

		if c.src.Kind == KindWindow {
			if r, _, _ := procIsWindow.Call(c.src.HWND); r == 0 {
				setState(StateEnded, errors.New("screen: the shared window was closed"))
				return
			}
			if r, _, _ := procIsIconic.Call(c.src.HWND); r != 0 {
				setState(StatePaused, nil)
			} else {
				setState(StateRunning, nil)
			}
		}

		// Take the newest frame, drop older ones.
		var cur comObj
		for {
			var fp unsafe.Pointer
			if r := g.pool.call(7, uintptr(unsafe.Pointer(&fp))); int32(r) < 0 || fp == nil { // TryGetNextFrame
				if int32(r) < 0 {
					if derr := dev.deviceRemoved(); derr != nil {
						setState(StateEnded, derr)
						return
					}
				}
				break
			}
			if !cur.isNil() {
				cur.close()
				cur.release()
			}
			cur = comObj{fp}
		}

		if cur.isNil() {
			if last != nil && state == StateRunning && time.Since(lastSent) >= idleRepeat {
				deliver(last, true)
			}
			continue
		}

		t, err := c.process(dev, g, cur, &pendW, &pendH, &pendSince)
		cur.close()
		cur.release()
		if err != nil {
			last = nil
			if derr := dev.deviceRemoved(); derr != nil {
				setState(StateEnded, derr)
				return
			}
			continue // a bad single frame is not fatal
		}
		last = &t
		c.mu.Lock()
		c.stats.Captured++
		c.mu.Unlock()
		deliver(last, false)
	}
}

// process converts one captured frame, tracking source size changes.
func (c *Capturer) process(dev *Device, g *grab, fr comObj, pendW, pendH *int, pendSince *time.Time) (nv12Target, error) {
	var content [2]int32
	if err := hrErr("get_ContentSize", fr.call(8, uintptr(unsafe.Pointer(&content)))); err != nil {
		return nv12Target{}, err
	}
	if content[0] <= 0 || content[1] <= 0 {
		return nv12Target{}, errors.New("screen: empty frame")
	}
	if content != [2]int32{g.poolW, g.poolH} {
		// The source changed size: re-create the pool so new frames match.
		packed := uintptr(uint32(content[0])) | uintptr(uint32(content[1]))<<32
		if err := hrErr("Recreate", g.pool.call(6, uintptr(g.d3dDev.p), pixelFormatB8G8R8A8, poolBuffers, packed)); err == nil {
			g.poolW, g.poolH = content[0], content[1]
		}
	}

	// Follow the new aspect ratio once the size settled (dragging a window
	// edge would otherwise restart the encoder on every frame).
	ow, oh := FitSize(int(content[0]), int(content[1]), c.opts.MaxW, c.opts.MaxH)
	if ow != g.conv.outW || oh != g.conv.outH {
		if *pendW != ow || *pendH != oh {
			*pendW, *pendH, *pendSince = ow, oh, time.Now()
		} else if time.Since(*pendSince) >= resizeSettle {
			nc, err := newConverter(dev, int(content[0]), int(content[1]), ow, oh, outputRing)
			if err == nil {
				g.conv.close()
				g.conv = nc
				c.mu.Lock()
				c.outW, c.outH = ow, oh
				c.stats.Resizes++
				c.mu.Unlock()
			}
		}
	} else {
		*pendW, *pendH = 0, 0
	}

	var sp unsafe.Pointer
	if err := hrErr("get_Surface", fr.call(6, uintptr(unsafe.Pointer(&sp)))); err != nil {
		return nv12Target{}, err
	}
	surface := comObj{sp}
	defer surface.release()
	access, err := surface.query(&iidIDirect3DDxgiInterfaceAccess)
	if err != nil {
		return nv12Target{}, err
	}
	defer access.release()
	var tp unsafe.Pointer
	if err := hrErr("GetInterface", access.call(3, uintptr(unsafe.Pointer(&iidID3D11Texture2D)), uintptr(unsafe.Pointer(&tp)))); err != nil {
		return nv12Target{}, err
	}
	tex := comObj{tp}
	defer tex.release()
	return g.conv.convert(tex.p, int(content[0]), int(content[1]))
}
