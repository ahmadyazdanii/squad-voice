package ui

import (
	"time"

	"gioui.org/app"
	"gioui.org/op"
	"gioui.org/unit"
)

// Result says why RunWindow returned.
type Result int

// Results.
const (
	// ResultQuit: the application should shut down.
	ResultQuit Result = iota
	// ResultTray: the window was closed but the app keeps running in the tray.
	ResultTray
)

// Start launches the app-lifetime goroutines (engine change hub and animation
// timer). They outlive individual windows; RunWindow calls it.
func (a *App) Start() {
	a.startOnce.Do(func() {
		go a.hub()
		go a.animate()
	})
}

// Stop ends the app-lifetime goroutines.
func (a *App) Stop() {
	select {
	case <-a.quit:
	default:
		close(a.quit)
	}
}

// WindowOpen reports whether a window currently exists.
func (a *App) WindowOpen() bool { return a.shown.Load() }

// WindowVisible reports whether a window exists that is not minimized.
func (a *App) WindowVisible() bool { return a.shown.Load() && !a.minimized.Load() }

// trayWanted reports whether closing should keep the app in the tray.
func (a *App) trayWanted() bool {
	if !a.cfg.Get().KeepInTray {
		return false
	}
	return a.trayOK != nil && a.trayOK()
}

// RunWindow creates a fresh window and runs it until it is destroyed. Closing
// the window (X, Alt+F4) destroys it, which frees its GPU resources; the App,
// engine and UI state stay alive and a later RunWindow shows it all again at
// the previous position and size.
func (a *App) RunWindow() Result {
	a.Start()
	w := new(app.Window)
	w.Option(app.Title(a.title), app.Size(unit.Dp(420), unit.Dp(640)), app.MinSize(340, 480))
	a.hwnd.Store(0)
	a.minimized.Store(false)
	a.pulse.reset()
	a.win.Store(w)
	a.shown.Store(true)
	res := ResultQuit
	var ops op.Ops
	for {
		switch e := w.Event().(type) {
		case app.DestroyEvent:
			a.capt.forget(uintptr(a.hwnd.Load()))
			a.shown.Store(false)
			a.win.Store(nil)
			a.hwnd.Store(0)
			a.minimized.Store(false)
			a.closeTransient()
			return res
		case *app.ClosingEvent:
			a.rememberRect()
			if a.trayWanted() {
				res = ResultTray
			} else {
				res = ResultQuit
			}
			go func() { _ = a.cfg.Flush() }()
		case app.ConfigEvent:
			a.checkMinimized()
		case app.FrameEvent:
			a.checkMinimized()
			gtx := app.NewContext(&ops, e)
			a.Layout(gtx)
			e.Frame(gtx.Ops)
		default:
			if h, ok := viewHandle(e); ok && h != 0 {
				a.hwnd.Store(uint64(h))
				go a.captureWindow(h)
				// SetWindowPos sends messages to the window thread, which may be waiting
				// for this loop to take an event, so it must not run on this goroutine.
				go a.restoreRect()
			}
		}
	}
}

// closeTransient drops state that must not survive a closed window.
func (a *App) closeTransient() {
	a.leaveHome()
	a.mu.Lock()
	if a.settings.cancelCap != nil {
		a.settings.cancelCap()
		a.settings.cancelCap = nil
	}
	a.settings.capturing = 0
	a.invite.code = "" // not pasted into a later window
	a.mu.Unlock()
}

func (a *App) checkMinimized() {
	min := false
	if h := a.hwnd.Load(); h != 0 {
		min = iconic(uintptr(h))
	}
	if min {
		a.home.onScreen = false // restored, the home screen comes on screen again
	}
	if a.minimized.Swap(min) != min && min && a.onMin != nil {
		go func() {
			time.Sleep(time.Second)
			if a.minimized.Load() {
				a.onMin()
			}
		}()
	}
}

// hub is the single consumer of engine change notifications.
func (a *App) hub() {
	a.refreshData()
	for {
		select {
		case <-a.quit:
			return
		case <-a.be.Changes():
			a.refreshData()
			a.invalidate()
			a.viewers.invalidateAll()
			a.shareHub(a.be.Snapshot())
			a.resumeHub()
			if a.onChange != nil {
				a.onChange()
			}
		case <-a.be.VideoChanges():
			a.viewers.invalidateAll()
		}
	}
}

func (a *App) invalidate() {
	if w := a.win.Load(); w != nil && !a.isMinimized() {
		w.Invalidate()
	}
}

// isMinimized asks Windows now; the cached flag can lag behind by a frame.
func (a *App) isMinimized() bool {
	if h := a.hwnd.Load(); h != 0 {
		return iconic(uintptr(h))
	}
	return false
}

func (a *App) frameInterval() time.Duration {
	fg := false
	if h := a.hwnd.Load(); h != 0 {
		fg = foreground(uintptr(h))
	}
	return animInterval(a.shown.Load(), a.isMinimized(), fg)
}

// animate redraws for the voice circle and meters: 30 fps while this is the
// foreground window, 5 fps behind a game, never when minimized or closed, and
// only while something is moving or the engine reports a visible change.
func (a *App) animate() {
	var last uint64
	for {
		select {
		case <-a.quit:
			return
		case <-a.animWake:
		}
		for a.animating.Load() {
			frame := a.frameInterval()
			if frame == 0 {
				// Minimized or closed: sleep until the next frame event wakes us.
				a.animating.Store(false)
				break
			}
			select {
			case <-a.quit:
				return
			case <-time.After(pollInterval(frame, a.pulseMov.Load() || a.liveAnim.Load() || a.eqAnim.Load())):
			}
			if sig := a.be.Activity(); sig != last || a.pulseMov.Load() || a.liveAnim.Load() || a.eqAnim.Load() {
				last = sig
				a.invalidate()
			}
		}
	}
}

func (a *App) setAnimating(on bool) {
	if a.animating.Swap(on) != on && on {
		select {
		case a.animWake <- struct{}{}:
		default:
		}
	}
}
