package tray

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmApp          = 0x8000
	wmTrayIcon     = wmApp + 1
	wmUpdate       = wmApp + 2
	wmBalloon      = wmApp + 3
	wmShutdown     = wmApp + 4
	wmNull         = 0x0000
	wmClose        = 0x0010
	wmDestroy      = 0x0002
	wmQueryEnd     = 0x0011
	wmSettingChg   = 0x001A
	wmDisplayChg   = 0x007E
	wmDpiChanged   = 0x02E0
	mfChecked      = 0x8
	wmEndSession   = 0x0016
	wmLButtonUp    = 0x0202
	wmLButtonDbl   = 0x0203
	wmRButtonUp    = 0x0205
	wmContextMenu  = 0x007B
	ninBalloonUser = 0x0405 // WM_USER + 5

	nimAdd    = 0
	nimModify = 1
	nimDelete = 2

	nifMessage = 0x1
	nifIcon    = 0x2
	nifTip     = 0x4
	nifInfo    = 0x10

	niifInfo   = 0x1
	niifNoSnd  = 0x10
	mfString   = 0x0
	mfGrayed   = 0x1
	mfSep      = 0x800
	tpmRight   = 0x2
	tpmBottom  = 0x20
	tpmReturn  = 0x100
	idiApp     = 32512
	imageIcon  = 1
	lrDefault  = 0x40
	lrShared   = 0x8000
	swpNoZ     = 0x4
	hwndMsgPar = ^uintptr(2) // HWND_MESSAGE (-3)
)

// notifyIconData mirrors NOTIFYICONDATAW on 64-bit Windows (976 bytes).
type notifyIconData struct {
	Size            uint32
	_               uint32
	HWnd            uintptr
	ID              uint32
	Flags           uint32
	CallbackMessage uint32
	_               uint32
	Icon            uintptr
	Tip             [128]uint16
	State           uint32
	StateMask       uint32
	Info            [256]uint16
	Version         uint32
	InfoTitle       [64]uint16
	InfoFlags       uint32
	Guid            windows.GUID
	BalloonIcon     uintptr
}

var (
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	pShellNotifyIcon  = shell32.NewProc("Shell_NotifyIconW")
	pRegisterClassEx  = user32.NewProc("RegisterClassExW")
	pCreateWindowEx   = user32.NewProc("CreateWindowExW")
	pDefWindowProc    = user32.NewProc("DefWindowProcW")
	pGetMessage       = user32.NewProc("GetMessageW")
	pTranslateMessage = user32.NewProc("TranslateMessage")
	pDispatchMessage  = user32.NewProc("DispatchMessageW")
	pPostMessage      = user32.NewProc("PostMessageW")
	pPostQuitMessage  = user32.NewProc("PostQuitMessage")
	pDestroyWindow    = user32.NewProc("DestroyWindow")
	pRegisterWinMsg   = user32.NewProc("RegisterWindowMessageW")
	pCreatePopupMenu  = user32.NewProc("CreatePopupMenu")
	pAppendMenu       = user32.NewProc("AppendMenuW")
	pTrackPopupMenu   = user32.NewProc("TrackPopupMenu")
	pDestroyMenu      = user32.NewProc("DestroyMenu")
	pSetForeground    = user32.NewProc("SetForegroundWindow")
	pGetCursorPos     = user32.NewProc("GetCursorPos")
	pLoadImage        = user32.NewProc("LoadImageW")
	pLoadIcon         = user32.NewProc("LoadIconW")
	pFindWindow       = user32.NewProc("FindWindowW")
	pGetModuleHandle  = kernel32.NewProc("GetModuleHandleW")
)

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type point struct{ X, Y int32 }

type msg struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

// Callbacks receive tray events on their own goroutines (never on the tray
// thread), so they may block.
type Callbacks struct {
	// Open is called for a left click, a double click, a balloon click, or an
	// open request from a second launch.
	Open func()
	// Command is called with a Cmd* menu ID.
	Command func(id int)
	// Message is called for a posted command (MsgQuit, MsgStats).
	Message func(cmd int)
	// EndSession is called when Windows is logging off or shutting down. It
	// should finish quickly; the tray waits for it.
	EndSession func()
}

// Tray is the notification-area icon.
type Tray struct {
	cb    Callbacks
	class string

	hwnd      atomic.Uintptr
	added     atomic.Bool
	closeOnce sync.Once
	done      chan struct{}

	mu       sync.Mutex
	state    State
	balTitle string
	balText  string
	lastOpen time.Time

	// Icon state, used on the tray thread only (shown is also read under mu).
	shown      State // state with the debounced Talking, what icon and tooltip show
	deb        Debounce
	cache      *iconCache
	applied    appliedIcon
	lastModify time.Time
	timer      *time.Timer

	wmTaskbarCreated uint32
	wmCommand        uint32
	proc             uintptr
}

var tray *Tray // the window procedure has no user data, so there is one tray

// ClassFor returns the window class used by the instance with the given data
// key ("" for the default instance). Other processes find a running instance
// by this class.
func ClassFor(key string) string {
	if key == "" {
		return "SquadVoiceTray"
	}
	return "SquadVoiceTray." + key
}

func commandMessage() uint32 {
	n, _ := windows.UTF16PtrFromString("SquadVoice.Command")
	r, _, _ := pRegisterWinMsg.Call(uintptr(unsafe.Pointer(n)))
	return uint32(r)
}

// PostCommand sends a command (MsgOpen, ...) to the running instance with the
// given class. It reports whether such an instance was found.
func PostCommand(class string, cmd int) bool {
	c, _ := windows.UTF16PtrFromString(class)
	h, _, _ := pFindWindow.Call(uintptr(unsafe.Pointer(c)), 0)
	if h == 0 {
		return false
	}
	r, _, _ := pPostMessage.Call(h, uintptr(commandMessage()), uintptr(cmd), 0)
	return r != 0
}

// New creates the hidden window and the icon. It returns an error if the
// window could not be created; a failure to add the icon is not an error here,
// it is visible as Available() == false (and retried when the taskbar is
// recreated).
func New(class string, cb Callbacks) (*Tray, error) {
	t := &Tray{cb: cb, class: class, done: make(chan struct{})}
	ready := make(chan error, 1)
	go t.loop(ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	return t, nil
}

// Available reports whether the icon is currently in the notification area.
func (t *Tray) Available() bool { return t != nil && t.added.Load() }

func (t *Tray) loop(ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(t.done)
	tray = t
	t.wmCommand = commandMessage()
	n, _ := windows.UTF16PtrFromString("TaskbarCreated")
	r, _, _ := pRegisterWinMsg.Call(uintptr(unsafe.Pointer(n)))
	t.wmTaskbarCreated = uint32(r)

	inst, _, _ := pGetModuleHandle.Call(0)
	cls, _ := windows.UTF16PtrFromString(t.class)
	wc := wndClassEx{ClassName: cls, Instance: inst, WndProc: syscall.NewCallback(wndProc)}
	wc.Size = uint32(unsafe.Sizeof(wc))
	if a, _, err := pRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))); a == 0 {
		ready <- errors.New("tray: RegisterClassEx: " + err.Error())
		return
	}
	// A top-level hidden window (not message-only) so that it receives
	// TaskbarCreated and the session-ending messages.
	h, _, err := pCreateWindowEx.Call(0, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(cls)), 0,
		0, 0, 0, 0, 0, 0, inst, 0)
	if h == 0 {
		ready <- errors.New("tray: CreateWindowEx: " + err.Error())
		return
	}
	t.hwnd.Store(h)
	t.addIcon()
	ready <- nil
	var m msg
	for {
		r, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// appliedIcon is what the shell currently shows.
type appliedIcon struct {
	ok  bool
	ic  Icon
	tip string
}

// iconHandle returns the HICON for ic at the current size, or the executable's
// own icon if the picture cannot be built.
func (t *Tray) iconHandle(ic Icon) uintptr {
	if t.cache == nil {
		t.cache = newIconCache(systemIconSize(t.hwnd.Load()))
	}
	if h := t.cache.get(ic); h != 0 {
		return h
	}
	return t.icon()
}

func (t *Tray) icon() uintptr {
	inst, _, _ := pGetModuleHandle.Call(0)
	// The executable's icon is resource 1; fall back to the stock icon.
	if h, _, _ := pLoadImage.Call(inst, 1, imageIcon, 16, 16, lrDefault|lrShared); h != 0 {
		return h
	}
	h, _, _ := pLoadIcon.Call(0, idiApp)
	return h
}

func (t *Tray) data(flags uint32) notifyIconData {
	var d notifyIconData
	d.Size = uint32(unsafe.Sizeof(d))
	d.HWnd = t.hwnd.Load()
	d.ID = 1
	d.Flags = flags
	return d
}

func copyUTF16(dst []uint16, s string) {
	u, _ := windows.UTF16FromString(s)
	if len(u) > len(dst) {
		u = u[:len(dst)]
		u[len(u)-1] = 0
	}
	copy(dst, u)
}

func (t *Tray) addIcon() {
	t.mu.Lock()
	shown := t.shown
	t.mu.Unlock()
	ic, tip := IconFor(shown), Tooltip(shown)
	d := t.data(nifMessage | nifIcon | nifTip)
	d.CallbackMessage = wmTrayIcon
	d.Icon = t.iconHandle(ic)
	copyUTF16(d.Tip[:], tip)
	// The shell can reject the first add while Explorer starts; retry briefly.
	for i := 0; i < 5; i++ {
		if r, _, _ := pShellNotifyIcon.Call(nimAdd, uintptr(unsafe.Pointer(&d))); r != 0 {
			t.added.Store(true)
			t.applied = appliedIcon{ok: true, ic: ic, tip: tip}
			t.lastModify = time.Now()
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.added.Store(false)
	t.applied = appliedIcon{}
}

// applyUpdate brings the shell in line with the state: it debounces the
// talking flag, changes icon and tooltip only when they differ from what is
// shown, and sends at most one NIM_MODIFY per IconRateLimit. Tray thread only.
func (t *Tray) applyUpdate() {
	now := time.Now()
	t.mu.Lock()
	raw := t.state
	if !raw.InRoom {
		t.deb.Reset()
	}
	talking, wait := t.deb.Update(now, raw.Talking && raw.InRoom)
	shown := raw
	shown.Talking = talking && raw.InRoom
	t.shown = shown
	t.mu.Unlock()

	ic, tip := IconFor(shown), Tooltip(shown)
	if t.added.Load() && (!t.applied.ok || t.applied.ic != ic || t.applied.tip != tip) {
		if since := now.Sub(t.lastModify); since < IconRateLimit {
			if w := IconRateLimit - since; wait == 0 || w < wait {
				wait = w
			}
		} else {
			var flags uint32
			if !t.applied.ok || t.applied.ic != ic {
				flags |= nifIcon
			}
			if !t.applied.ok || t.applied.tip != tip {
				flags |= nifTip
			}
			h := uintptr(0)
			if flags&nifIcon != 0 {
				h = t.iconHandle(ic)
			}
			t.modify(flags, func(d *notifyIconData) {
				d.Icon = h
				copyUTF16(d.Tip[:], tip)
			})
			t.applied = appliedIcon{ok: true, ic: ic, tip: tip}
			t.lastModify = now
		}
	}
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	if wait > 0 {
		hwnd := t.hwnd.Load()
		t.timer = time.AfterFunc(wait, func() { pPostMessage.Call(hwnd, wmUpdate, 0, 0) })
	}
}

// checkDPI rebuilds the icons when the system icon size changed.
func (t *Tray) checkDPI() {
	size := systemIconSize(t.hwnd.Load())
	if t.cache != nil && t.cache.size == size {
		return
	}
	old := t.cache
	t.cache = newIconCache(size)
	t.applied.ok = false // force the new picture out
	t.lastModify = time.Time{}
	t.applyUpdate()
	if old != nil {
		old.destroy()
	}
}

func (t *Tray) modify(flags uint32, f func(*notifyIconData)) {
	if !t.added.Load() {
		return
	}
	d := t.data(flags)
	f(&d)
	pShellNotifyIcon.Call(nimModify, uintptr(unsafe.Pointer(&d)))
}

// SetState updates the tooltip and the menu model.
func (t *Tray) SetState(s State) {
	if t == nil {
		return
	}
	t.mu.Lock()
	changed := t.state != s
	t.state = s
	t.mu.Unlock()
	if changed {
		pPostMessage.Call(t.hwnd.Load(), wmUpdate, 0, 0)
	}
}

// Balloon shows a notification. Never pass secrets (invite codes, addresses,
// safety codes).
func (t *Tray) Balloon(title, text string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.balTitle, t.balText = title, text
	t.mu.Unlock()
	pPostMessage.Call(t.hwnd.Load(), wmBalloon, 0, 0)
}

// Close removes the icon and stops the tray thread.
func (t *Tray) Close() {
	if t == nil {
		return
	}
	t.closeOnce.Do(func() {
		pPostMessage.Call(t.hwnd.Load(), wmShutdown, 0, 0)
		select {
		case <-t.done:
		case <-time.After(2 * time.Second):
		}
	})
}

func (t *Tray) open() {
	t.mu.Lock()
	if time.Since(t.lastOpen) < 300*time.Millisecond {
		t.mu.Unlock()
		return
	}
	t.lastOpen = time.Now()
	t.mu.Unlock()
	if t.cb.Open != nil {
		go t.cb.Open()
	}
}

func (t *Tray) showMenu() {
	t.mu.Lock()
	items := BuildMenu(t.state)
	t.mu.Unlock()
	menu, _, _ := pCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer pDestroyMenu.Call(menu)
	for _, it := range items {
		switch {
		case it.Separator:
			pAppendMenu.Call(menu, mfSep, 0, 0)
		default:
			txt, _ := windows.UTF16PtrFromString(it.Text)
			fl := uintptr(mfString)
			if it.Disabled {
				fl |= mfGrayed
			}
			if it.Checked {
				fl |= mfChecked
			}
			pAppendMenu.Call(menu, fl, uintptr(it.ID), uintptr(unsafe.Pointer(txt)))
		}
	}
	var p point
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	h := t.hwnd.Load()
	// The menu closes when clicking elsewhere only if our window is foreground.
	pSetForeground.Call(h)
	id, _, _ := pTrackPopupMenu.Call(menu, tpmRight|tpmBottom|tpmReturn, uintptr(p.X), uintptr(p.Y), 0, h, 0)
	pPostMessage.Call(h, wmNull, 0, 0)
	if id == 0 {
		return
	}
	if id == CmdOpen {
		t.open()
		return
	}
	if t.cb.Command != nil {
		go t.cb.Command(int(id))
	}
}

func wndProc(hwnd, m, wp, lp uintptr) uintptr {
	t := tray
	if t == nil {
		r, _, _ := pDefWindowProc.Call(hwnd, m, wp, lp)
		return r
	}
	switch uint32(m) {
	case wmTrayIcon:
		switch uint32(lp) {
		case wmLButtonUp, wmLButtonDbl, ninBalloonUser:
			t.open()
		case wmRButtonUp, wmContextMenu:
			t.showMenu()
		}
		return 0
	case wmUpdate:
		t.applyUpdate()
		return 0
	case wmDpiChanged, wmDisplayChg, wmSettingChg:
		t.checkDPI()
		if uint32(m) == wmSettingChg {
			break
		}
		return 0
	case wmBalloon:
		t.mu.Lock()
		title, text := t.balTitle, t.balText
		t.mu.Unlock()
		t.modify(nifInfo, func(d *notifyIconData) {
			copyUTF16(d.Info[:], text)
			copyUTF16(d.InfoTitle[:], title)
			d.InfoFlags = niifInfo
		})
		return 0
	case wmShutdown:
		pDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		if t.added.Swap(false) {
			d := t.data(0)
			pShellNotifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&d)))
		}
		if t.timer != nil {
			t.timer.Stop()
		}
		if t.cache != nil {
			t.cache.destroy()
		}
		pPostQuitMessage.Call(0)
		return 0
	case wmQueryEnd:
		return 1
	case wmEndSession:
		if wp != 0 && t.cb.EndSession != nil {
			t.cb.EndSession()
		}
		return 0
	}
	switch {
	case uint32(m) == t.wmTaskbarCreated && t.wmTaskbarCreated != 0:
		t.addIcon() // Explorer restarted: the icon is gone, add it again
		return 0
	case uint32(m) == t.wmCommand && t.wmCommand != 0:
		switch int(wp) {
		case MsgOpen:
			t.open()
		default:
			if t.cb.Message != nil {
				go t.cb.Message(int(wp))
			}
		}
		return 0
	}
	r, _, _ := pDefWindowProc.Call(hwnd, m, wp, lp)
	return r
}
