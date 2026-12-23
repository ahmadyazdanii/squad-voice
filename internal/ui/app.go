// Package ui is the SquadVoice window, built with Gio. It redraws only when
// something changed, and not at all while minimized, so it stays out of the
// way of a running game.
package ui

import (
	"errors"
	"image"
	"sync"
	"sync/atomic"
	"time"

	"gioui.org/app"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/widget"
	"gioui.org/widget/material"

	"squadvoice/internal/audio"
	"squadvoice/internal/client"
	"squadvoice/internal/config"
	"squadvoice/internal/e2e"
	"squadvoice/internal/engine"
	"squadvoice/internal/media"
	"squadvoice/internal/server"
	"squadvoice/internal/share"
)

// Backend is what the UI needs from the engine. *engine.Engine implements it;
// tests use a fake.
type Backend interface {
	Snapshot() engine.Snapshot
	Activity() uint64
	SetMeterDetail(bool)
	Changes() <-chan struct{}
	Rooms() []client.Room
	Host() error
	Join(code string) error
	JoinRoom(id string) error
	RemoveRoom(id string)
	Leave()
	DismissEnded()
	SetMuted(bool)
	SetDeafened(bool)
	SetMicTest(bool)
	SetUserVolume(id uint8, percent int)
	SetUserMuted(id uint8, muted bool)
	CreateInvite(expiry time.Duration, uses int) (string, error)
	InviteCode(id [8]byte) (string, bool)
	RevokeInvite(id [8]byte)
	SetLocked(bool)
	Kick(userID uint8) error
	SetServerMuted(userID uint8, muted bool) error
	RemoveMember(key [32]byte) error
	ApplyConfig()

	// Screen sharing (see engine/share.go for the rules of use).
	ShareSources() ([]engine.ShareSource, error)
	// ShareThumbnail and ShareIcon give the picker its previews; they may take
	// long and are called off the UI goroutine.
	ShareThumbnail(id string, maxW, maxH int) (*image.RGBA, error)
	ShareIcon(id string, size int) (*image.RGBA, error)
	StartShare(srcID, quality string, cursor bool) error
	StopShare()
	SetSharePaused(bool)
	DismissShareEnd()
	Watch(uid uint8, on bool) error
	// TakeResumeEvents returns what the UI is asked to do after an update
	// restart (open the viewers of restored watches, toasts); see engine.ResumeEvent.
	TakeResumeEvents() []engine.ResumeEvent
	SetViewerSize(uid uint8, w, h int)
	VideoFrame(uid uint8) (*image.RGBA, share.ViewerStats, uint64)
	VideoChanges() <-chan struct{}
	StopUserShare(userID uint8) error
	SetSharePolicy(config.SharePolicy)
	SetShareUploadLimit(kbps int)
	// Share sound: the viewer window shows the sound state of the sharer and sets
	// the volume (0-200) and the mute of that sound alone.
	ShareAudio(uid uint8) engine.ShareAudioView
	SetShareVolume(uid uint8, percent int)
	SetShareMuted(uid uint8, muted bool)

	// Music player (see engine/music.go).
	MusicApps() ([]engine.MusicApp, error)
	MusicIcon(app engine.MusicApp, size int) (*image.RGBA, error)
	StartMusic(pid uint32) error
	StopMusic()
	DismissMusicEnd()
	MusicControl(cmd media.Command)
	SetMusicVolume(percent int)
	SetMusicMuted(muted bool)
	SetMusicDucking(on bool)
	SetMusicQuality(q config.MusicQuality)
	StopUserMusic(userID uint8) error
	SetMusicPolicy(p config.SharePolicy)

	// Private relays and where the room lives (see engine/relay.go). The
	// address of a relay is never shown or logged by the UI.
	Relays() []engine.RelayView
	ClaimRelay(addr, code, label string) (engine.RelayView, error)
	ForgetRelay(id string) error
	SetRelayLabel(id, label string) error
	HostOnRelay(id string) error
	AnnounceRelayMove(id string) error
	StopRelayMove(id string) error
	SetMemberCanJoinWithoutOwner(key [32]byte, can bool) error
	// SetPortMapping records the answer about asking the router to open a port
	// (config.PortMappingOn or config.PortMappingOff).
	SetPortMapping(v string)

	// The rooms of the relays and who waits in them (see engine/rooms.go and
	// engine/approvals.go). RelayRooms reads the disk; Approve, CreateRoom,
	// DeleteRoom, RefreshRooms and CreateInviteFor wait for the relay.
	RelayRooms(id string) ([]engine.RoomView, error)
	Requests() []engine.JoinRequest
	Approve(ref engine.RequestRef, remember bool) error
	DenyRequest(ref engine.RequestRef) error
	CreateRoom(id, name string) (e2e.RoomID, error)
	DeleteRoom(id string, room e2e.RoomID) error
	RenameRoom(id string, room e2e.RoomID, name string) error
	RefreshRooms(id string) error
	CreateInviteFor(id string, room e2e.RoomID, expiry time.Duration, uses int) (string, [8]byte, error)
	HostRoomOnRelay(id string, room e2e.RoomID) error
	RelaysDamaged() bool
}

// Options configure the UI.
type Options struct {
	Backend Backend
	Config  *config.Store
	// Devices lists audio devices (default: WASAPI).
	Devices func(audio.Flow) ([]audio.DeviceInfo, error)
	// Title is the window title.
	Title string
	// OnMinimized is called (off the UI goroutine, once per minimize) so the
	// process can give memory back while it sits in the background.
	OnMinimized func()
	// OnChange is called on every engine change notification (for the tray).
	OnChange func()
	// TrayAvailable reports whether closing the window may keep the app in the
	// tray; if it returns false, closing quits.
	TrayAvailable func() bool
	// OnOpenRequest is called (off the UI goroutine) when the app should bring
	// its window forward without one being open, for example when the share
	// hotkey wants the source picker. Optional.
	OnOpenRequest func()
	// Version is shown at the bottom of the settings screen (default "dev").
	Version string
	// Update drives the in-app updater (nil: the app has none, no update UI).
	Update UpdateControl
}

// App is the UI state.
type App struct {
	be      Backend
	cfg     *config.Store
	devices func(audio.Flow) ([]audio.DeviceInfo, error)
	title   string
	version string
	onMin   func()

	th    *material.Theme
	win   atomic.Pointer[app.Window]
	icons map[iconKey]*widget.Icon

	minimized atomic.Bool
	hwnd      atomic.Uint64
	animating atomic.Bool
	animWake  chan struct{}
	quit      chan struct{}
	startOnce sync.Once
	shown     atomic.Bool
	pulseMov  atomic.Bool
	liveAnim  atomic.Bool // the LIVE dot is on screen
	eqAnim    atomic.Bool // the music strip's equalizer moves
	pulse     pulse
	lastRect  winRect
	onChange  func()
	trayOK    func() bool

	mu       sync.Mutex
	errMsg   string
	toast    string
	toastEnd time.Time
	devCap   []audio.DeviceInfo
	devRen   []audio.DeviceInfo
	devErr   string

	onOpenReq func()
	share     shareUI
	music     musicUI
	viewers   viewerSet

	upd      UpdateControl
	updUI    updateUI
	home     homeState
	room     roomState
	settings settingsState
	capt     captureTracker // capture state of our windows (capture.go)
	inviteUI inviteState
	rl       relayUI
	invite   inviteSent // guarded by mu
	data     roomData
	reqUI    reqState
	pasteTag struct{ _ int }
}

// New creates the UI. Call Run with a window.
func New(o Options) *App {
	a := &App{be: o.Backend, cfg: o.Config, devices: o.Devices, title: o.Title, onMin: o.OnMinimized, onChange: o.OnChange, trayOK: o.TrayAvailable, onOpenReq: o.OnOpenRequest,
		th: newTheme(), animWake: make(chan struct{}, 1), quit: make(chan struct{})}
	if a.devices == nil {
		a.devices = audio.ListDevices
	}
	a.upd = o.Update
	a.version = o.Version
	if a.version == "" {
		a.version = "dev"
	}
	if a.title == "" {
		a.title = "SquadVoice"
	}
	a.initState()
	a.refreshData() // no window yet
	return a
}

func (a *App) initState() {
	s := a.cfg.Get()
	a.home.name.SingleLine = true
	a.home.name.Submit = true
	a.home.name.MaxLen = 24
	a.home.name.SetText(s.Name)
	a.home.join.SingleLine = true
	a.home.join.Submit = true
	a.home.join.Mask = '•'
	a.home.rows = map[string]*roomRow{}
	a.home.rooms = map[roomKey]*roomRowUI{}
	a.home.relays = map[string]*widget.Clickable{}
	a.room.users = map[uint8]*userRow{}
	a.reqUI.rows = map[engine.RequestRef]*reqRow{}
	a.room.invs = map[[8]byte]*invRow{}
	a.room.members = map[[32]byte]*widget.Clickable{}
	a.room.list.Axis = layout.Vertical
	a.room.hostList.Axis = layout.Vertical
	a.home.list.Axis = layout.Vertical
	a.settings.search.SingleLine = true
	a.settings.port.SingleLine = true
	a.settings.port.Filter = "0123456789"
	a.settings.port.MaxLen = 5
	a.settings.port.SetText(s.PortString())
	a.settings.pubAddr.SingleLine = true
	a.settings.pubAddr.SetText(s.PublicAddr)
	a.room.sheet.id = -1
	a.initRelayUI()
	a.inviteUI.uses = 1
	a.inviteUI.expiry = 1
	a.settings.inVol.Value = float32(s.InputVolume / 2)
	a.settings.master.Value = float32(s.MasterVolume / 2)
	a.settings.thr.Value = float32((s.GateThresholdDB + 80) / 80)
}

func (a *App) setErr(msg string) {
	a.mu.Lock()
	a.errMsg = msg
	a.mu.Unlock()
	a.invalidate()
}

func (a *App) getErr() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.errMsg
}

// report shows a failed host action. ErrNotFound only means the target
// vanished while the user clicked, which is not worth a message.
func (a *App) report(err error) {
	if err == nil || errors.Is(err, server.ErrNotFound) {
		return
	}
	a.showToast(err.Error())
}

func (a *App) showToast(msg string) {
	a.mu.Lock()
	a.toast, a.toastEnd = msg, time.Now().Add(3*time.Second)
	a.mu.Unlock()
	time.AfterFunc(3100*time.Millisecond, a.invalidate)
	a.invalidate()
}

func (a *App) currentToast() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if time.Now().Before(a.toastEnd) {
		return a.toast
	}
	return ""
}

// Layout draws one frame.
func (a *App) Layout(gtx C) D {
	before := a.screenState()
	defer func() {
		// A click is handled while its widget is laid out, which can be after
		// the part of the frame that depends on it (the sheet of a person is
		// chosen before the roster reads its clicks). Without a new frame the
		// change would only show on the next unrelated redraw.
		if a.screenState() != before {
			gtx.Execute(op.InvalidateCmd{})
		}
	}()
	snap := a.be.Snapshot()
	s := a.cfg.Get()
	// The fine-grained engine detail is wanted where something live is shown:
	// the data table, the microphone level and the mic test.
	meterOn := a.settings.open && a.settings.page.meterPage()
	a.be.SetMeterDetail(meterOn)
	a.shareInput(gtx, snap)
	a.musicInput(snap)
	a.takeInvite(gtx)
	sheetUser, haveSheet := a.userSheetInput(snap)
	inRoom := snap.Phase == engine.PhaseConnected || snap.Phase == engine.PhaseReconnecting
	if snap.Phase != engine.PhaseIdle {
		a.rl.flow.page, a.rl.flow.pending = flowNone, "" // the room started: the pages before it are done
		a.leaveHome()
		if !a.settings.open && a.rl.add.open {
			a.closeAddRelay()
		}
	}
	a.homeShown(snap.Phase == engine.PhaseIdle && a.rl.flow.page == flowNone && !a.settings.open && !a.rl.add.open)
	if snap.Phase == engine.PhaseIdle && !a.settings.open && !a.rl.add.open {
		a.takeRoomResults()
		a.homeSheetCheck()
	}
	if !inRoom || a.settings.open {
		a.pulseMov.Store(false)
	}
	// Meters animate only where a meter is visible; the LIVE dot of the room
	// header breathes while a share runs (see liveDot).
	live := inRoom && !a.settings.open && a.share.sheet == sheetNone && snap.MyShare.Active && !snap.MyShare.Paused
	a.liveAnim.Store(live && !a.minimized.Load())
	eq := inRoom && !a.settings.open && a.share.sheet == sheetNone && !a.userSheetOpen() && snap.Music.Active && snap.Music.Playing
	a.eqAnim.Store(eq && !a.minimized.Load())
	a.setAnimating(!a.minimized.Load() && (live || eq ||
		snap.AudioRunning && (meterOn || (!a.settings.open && inRoom))))

	fill(gtx, colBg)
	dims := layout.UniformInset(0).Layout(gtx, func(gtx C) D {
		overlay := snap.Phase == engine.PhaseConnected || snap.Phase == engine.PhaseReconnecting
		base := func(gtx C) D {
			switch {
			case a.rl.add.open:
				return a.layoutAddRelay(gtx)
			case a.settings.open:
				return a.layoutSettings(gtx, snap, s)
			case snap.Phase == engine.PhaseIdle && a.rl.flow.page == flowNew:
				return a.layoutNewRoom(gtx, snap, s)
			case snap.Phase == engine.PhaseIdle && a.rl.flow.page == flowPortAsk:
				return a.layoutPortAsk(gtx, snap, s)
			case snap.Phase == engine.PhaseIdle:
				return a.layoutHome(gtx, snap, s)
			case snap.Phase == engine.PhaseConnecting || snap.Phase == engine.PhaseWaiting:
				return a.layoutWaiting(gtx, snap)
			default:
				return a.layoutRoom(gtx, snap, s)
			}
		}
		// The invite dialog belongs to the hosted room, or to the sheet of the room
		// it was opened from.
		invite := overlay && snap.Hosting && !a.inviteUI.onHome
		if a.inviteUI.onHome {
			invite = snap.Phase == engine.PhaseIdle && a.rl.flow.page == flowNone && a.roomSheetOf(a.inviteUI.target)
		}
		if a.inviteUI.open && invite && !a.settings.open && !a.rl.add.open {
			base(gtx.Disabled())
			return a.layoutInviteDialog(gtx)
		}
		if overlay && !a.settings.open && a.share.sheet != sheetNone {
			base(gtx.Disabled())
			return a.layoutShareSheet(gtx, snap, s)
		}
		if haveSheet && overlay && !a.settings.open {
			base(gtx.Disabled())
			return a.layoutUserSheet(gtx, snap, sheetUser)
		}
		a.inviteUI.open = a.inviteUI.open && (overlay || a.inviteUI.onHome && invite) && !a.settings.open
		return base(gtx)
	})
	return dims
}

var _ Backend = (*engine.Engine)(nil)

// applyCfg and setMicTest may wait for audio streams to start or stop, so they
// run off the frame loop.
func (a *App) applyCfg() { go a.be.ApplyConfig() }

func (a *App) setMicTest(on bool) { go a.be.SetMicTest(on) }

// screenState is what decides which screen, page or overlay a frame shows.
type screenState struct {
	settingsOpen bool
	settingsPage settingsPage
	shareSheet   sheetKind
	userSheet    int
	inviteOpen   bool
	hostOpen     bool
	flow         flowPage
	addRelay     bool
	homeSheet    *homeSheet
	editingName  bool
}

func (a *App) screenState() screenState {
	return screenState{
		settingsOpen: a.settings.open,
		settingsPage: a.settings.page,
		shareSheet:   a.share.sheet,
		userSheet:    a.room.sheet.id,
		inviteOpen:   a.inviteUI.open,
		hostOpen:     a.room.hostOpen,
		flow:         a.rl.flow.page,
		addRelay:     a.rl.add.open,
		homeSheet:    a.home.sheet,
		editingName:  a.home.editingName,
	}
}
