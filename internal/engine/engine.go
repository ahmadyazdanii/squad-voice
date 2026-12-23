// Package engine joins audio, dsp, codec, jitter, hotkeys, the client and (when
// hosting) the server into one object the UI can drive and observe.
package engine

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/audio"
	"squadvoice/internal/client"
	"squadvoice/internal/codec"
	"squadvoice/internal/config"
	"squadvoice/internal/dsp"
	"squadvoice/internal/e2e"
	"squadvoice/internal/hostdocs"
	"squadvoice/internal/hostroom"
	"squadvoice/internal/hotkey"
	"squadvoice/internal/identity"
	"squadvoice/internal/invite"
	"squadvoice/internal/jitter"
	"squadvoice/internal/members"
	"squadvoice/internal/music"
	"squadvoice/internal/proto"
	"squadvoice/internal/relaystore"
	"squadvoice/internal/server"
	"squadvoice/internal/share"
	"squadvoice/internal/udpsock"
)

// AudioFactory creates the audio streams. The default uses WASAPI; tests
// substitute fakes.
type AudioFactory interface {
	NewCapture(onFrame func(frame []float32), onState func(audio.State)) audio.CaptureStream
	NewRender(fill func(frame []float32), onState func(audio.State)) audio.RenderStream
}

type wasapiFactory struct{}

func (wasapiFactory) NewCapture(f func([]float32), s func(audio.State)) audio.CaptureStream {
	return audio.NewCapture(f, s)
}
func (wasapiFactory) NewRender(f func([]float32), s func(audio.State)) audio.RenderStream {
	return audio.NewRender(f, s)
}

// Options configure an Engine.
type Options struct {
	// DataDir holds identity.bin, rooms.json and the state of the hosted rooms
	// (package hostroom).
	DataDir string
	// Config is the settings store (required).
	Config *config.Store
	// Audio defaults to WASAPI.
	Audio AudioFactory
	// KeyState overrides the hotkey key-state source (default: system).
	KeyState func(vk uint8) bool
	Logger   *slog.Logger

	// Test hooks.
	ServerHook    func(*server.Config)
	ClientTimings client.Timings
	ClientBind4   string
	// ClientNetwork opens the sockets of the client sessions (nil: the real network).
	ClientNetwork udpsock.Network
	// VoiceTap, if set, sees every relayed voice packet before it is queued.
	VoiceTap       func(user uint8, seq uint16, flags byte, opusBytes int)
	DisableHotkeys bool

	// OutsideApproval watches the owner's relay rooms the owner is not in, so
	// that waiting people can be approved from anywhere (docs/14, 14.13). While it
	// is on, a relay accepts invites for those rooms, so it must only be on where
	// Requests are shown. RoomCreation allows CreateRoom and implies it. Both are
	// off until the screens for them exist.
	OutsideApproval bool
	RoomCreation    bool
	// approveStep is asked at each step of an approval (tests: see approveCrash).
	approveStep func(step string) bool

	// Screen sharing. ShareBackend replaces the real capture (tests use
	// share.SyntheticBackend); NewEncoder and NewDecoder replace Media
	// Foundation; VideoDropOut and VideoDropIn, if set, are asked for every
	// video packet this client sends or receives and drop it when they return
	// true (loss injection in tests).
	ShareBackend share.Backend
	NewEncoder   share.NewEncoder
	NewDecoder   share.NewDecoder
	VideoDropOut func() bool
	VideoDropIn  func() bool
	// ShareAudio replaces the sound capture of a share (tests inject a synthetic
	// source); it also makes sound sharing count as supported. VideoDropOut and
	// VideoDropIn drop share sound packets as well.
	ShareAudio share.StartAudio

	// Music player. MusicSource replaces the capture of the played app (tests inject
	// a synthetic one; it also makes playing music count as supported),
	// MusicMedia the system media controls, MusicApps the list of apps that make
	// sound, MusicIcon their icons and MusicWindowTitle the title of an app's
	// window. VideoDropOut and VideoDropIn drop music packets as well.
	MusicSource      music.StartCapture
	MusicMedia       music.Media
	MusicApps        func() ([]MusicApp, error)
	MusicIcon        func(app MusicApp, size int) (*image.RGBA, error)
	MusicWindowTitle func(exe string) string

	// AwayHold and GuestWindow shorten the timers of a room without its owner
	// (tests only; see client.Config).
	AwayHold, GuestWindow time.Duration

	// Prober proves that a share source or a music app saved for an update
	// restart is still the same one (default: the real windows and processes).
	Prober Prober
}

// Errors returned to the UI.
var (
	ErrBusy       = errors.New("already in a room")
	ErrNotHosting = errors.New("not hosting")
	ErrBadInvite  = errors.New("That invite code is not valid.")
	ErrNoRoom     = errors.New("That saved room no longer exists.")
	// ErrOldInvite is the answer to an invite code made by protocol v1 (SQ1-).
	ErrOldInvite = errors.New("That invite is from an older version of SquadVoice. Ask the host to update the app and send you a new invite.")
	// ErrOldRoom is the answer to a saved room that cannot be used without a new
	// invite (a room of protocol v1 can: the host's keys are learned on joining).
	ErrOldRoom = errors.New("That saved room was made by an older version of SquadVoice. Ask the host to update the app and send you a new invite.")
)

// Engine is the application core. All exported methods are safe for
// concurrent use.
type Engine struct {
	opt Options
	cfg *config.Store
	log *slog.Logger
	fac AudioFactory

	changed chan struct{}

	// stamper hands out the timestamps of this device's Init messages (they must
	// only go up, also across restarts and when the clock goes back). Its value
	// is kept in DataDir (init-stamp), not in config.json.
	stamper *proto.Stamper

	// opMu serializes lifecycle operations (Host, Join, Leave, teardown, Close)
	// so a new session waits for the previous one to finish shutting down. It
	// is never held by code that an e.mu holder waits for.
	opMu opLock

	// Lifecycle, guarded by mu.
	mu       sync.Mutex
	ident    *identity.Device
	identErr error
	dw       atomic.Pointer[docsWorker] // keeps the documents current while hosting
	rhw      atomic.Pointer[relayHost]  // the same for a room on a relay
	rooms    *client.RoomStore
	homes    *hostroom.Rooms // the state of the rooms this user hosts
	lh       *localHost      // the room hosted on this PC (with srv)
	srv      *server.Server
	rh       *relayHost // the relay the room is hosted on (instead of srv)
	relays   *relaystore.Store
	sess     *client.Session
	hostKey  [32]byte // pinned host key of the current room
	// prefKey is the host key the per-user prefs of the current room are kept
	// under: hostKey, or the relay's key once the room has moved there while
	// this session goes on.
	prefKey     [32]byte
	gen         uint64
	endReason   client.Reason
	dismissGen  uint64 // session generation whose end message the user dismissed
	prevRoster  map[uint8]string
	rosterInit  bool
	seenPending map[uint32]bool
	labelSaved  bool
	closed      bool
	lastCfgDev  [2]string
	resuming    string // "Updating... " text while a session resumes after an update

	// Audio lifecycle, guarded by audioMu.
	audioMu  sync.Mutex
	capture  audio.CaptureStream
	render   audio.RenderStream
	hk       *hotkey.Listener
	audioOn  bool
	stMu     sync.Mutex
	capState audio.State
	renState audio.State

	// Shared with the audio threads.
	cur         atomic.Pointer[client.Session]
	capSet      atomic.Pointer[capSettings]
	muted       atomic.Bool
	deaf        atomic.Bool
	canSend     atomic.Bool
	micTest     atomic.Bool
	ptt         atomic.Bool
	sounds      atomic.Bool
	selfTalking atomic.Bool
	master      atomic.Uint32
	levelBits   atomic.Uint64
	thrBits     atomic.Uint64 // gate threshold in effect, dBFS (float64 bits)
	autoSens    atomic.Bool
	peerLoss    atomic.Int32                  // worst loss percent the other users report
	testLoss    atomic.Int32                  // tests only: loss as if a peer had reported it
	meter       atomic.Pointer[udpsock.Meter] // network use of the current session
	peakBits    atomic.Uint64
	cueReq      atomic.Uint32
	audioRun    atomic.Bool
	meterDetail atomic.Bool
	loop        loopRing
	echo        echoState
	cap         captureState
	ren         renderState

	handoff atomic.Bool // the next teardown is an update restart (see CloseForUpdate)
	// restartToken is the token of the resume file PrepareRestart wrote (""
	// when none), guarded by mu; CloseForUpdate renews the file with it.
	restartToken string
	rev          resumeEvents

	sh  shareState
	mus musicState
	out outside
	// relaysDamaged: relays.json could not be read and was kept aside.
	relaysDamaged bool

	rmu     sync.Mutex
	remotes [256]atomic.Pointer[remote]
	nRemote int
	selfID  atomic.Int32
}

// New creates an idle engine.
func New(opt Options) (*Engine, error) {
	if opt.Config == nil {
		return nil, errors.New("engine: Config is required")
	}
	if opt.Logger == nil {
		opt.Logger = slog.New(slog.DiscardHandler)
	}
	if opt.DataDir != "" {
		if err := os.MkdirAll(opt.DataDir, 0o700); err != nil {
			return nil, err
		}
	}
	e := &Engine{opt: opt, cfg: opt.Config, log: opt.Logger, fac: opt.Audio,
		changed: make(chan struct{}, 1), opMu: newOpLock()}
	e.sh.op, e.mus.op = newOpLock(), newOpLock()
	e.out.init(opt.OutsideApproval || opt.RoomCreation)
	e.homes = hostroom.New(opt.DataDir, opt.Config)
	if err := e.homes.Recover(); err != nil {
		e.log.Warn("removing what was left of a room failed", "err", err)
	}
	if opt.DataDir != "" {
		e.stamper = proto.NewStamper(proto.FileStamps{Path: filepath.Join(opt.DataDir, "init-stamp")}, nil)
	}
	e.sh.co.init()
	lis, err := music.NewListener(nil)
	if err != nil {
		return nil, err
	}
	e.mus.lis, e.mus.duck = lis, music.NewDucker()
	e.mus.applyPref(config.UserPref{Percent: 100})
	if e.fac == nil {
		e.fac = wasapiFactory{}
	}
	enc, err := codec.NewEncoder()
	if err != nil {
		return nil, err
	}
	tenc, err := codec.NewEncoder()
	if err != nil {
		return nil, err
	}
	tdec, err := codec.NewDecoder()
	if err != nil {
		return nil, err
	}
	e.echo.pair = audio.NewRefPairer(0)
	e.cap = captureState{chain: dsp.NewCaptureChain(), enc: enc, testEnc: tenc, testDec: tdec, take: e.takeRef}
	e.cap.chain.EchoRefReady = func() bool { return e.echo.pair.Ready() && !e.echo.noRef.Load() }
	e.ren.lim = dsp.NewSoftLimiter()
	e.levelBits.Store(f64bits(dsp.FloorDB))
	e.echo.renderDB.Store(f64bits(dsp.FloorDB))
	e.echo.refDB.Store(f64bits(dsp.FloorDB))
	e.peakBits.Store(f64bits(dsp.FloorDB))
	e.thrBits.Store(f64bits(e.cfg.Get().GateThresholdDB))
	e.selfID.Store(-1)
	e.loadRooms()
	e.ApplyConfig()
	if !opt.DisableHotkeys {
		e.hk = hotkey.NewListener(opt.KeyState, 0, e.onHotkey)
		e.hk.SetBindings(e.bindings())
	}
	e.startOutside()
	return e, nil
}

func (e *Engine) loadRooms() {
	path := ""
	if e.opt.DataDir != "" {
		path = filepath.Join(e.opt.DataDir, "rooms.json")
	}
	rs, err := client.OpenRoomStore(path)
	if err != nil {
		// A corrupt rooms file is kept for inspection; start with an empty store.
		if path != "" {
			_ = os.Rename(path, path+".bak")
		}
		rs, _ = client.OpenRoomStore(path)
	}
	e.rooms = rs
}

// Changes returns a channel that receives a value (coalesced) whenever the
// Snapshot may have changed, except for the continuously changing mic level.
func (e *Engine) Changes() <-chan struct{} { return e.changed }

func (e *Engine) notify() {
	select {
	case e.changed <- struct{}{}:
	default:
	}
}

func (e *Engine) bindings() [hotkey.NumActions]hotkey.Binding {
	s := e.cfg.Get()
	return [hotkey.NumActions]hotkey.Binding{
		hotkey.ActionPTT: s.Hotkeys.PTT, hotkey.ActionMute: s.Hotkeys.Mute, hotkey.ActionDeafen: s.Hotkeys.Deafen,
		hotkey.ActionShare: s.Hotkeys.Share,
	}
}

func noiseMode(m config.NoiseMode) dsp.NoiseMode {
	switch m {
	case config.NoiseOff:
		return dsp.NoiseOff
	case config.NoiseStandard:
		return dsp.NoiseStandard
	}
	return dsp.NoiseAI
}

// publishCap hands the capture thread a new snapshot of the settings (and of
// the echo canceller to run, if any).
func (e *Engine) publishCap() {
	s := e.cfg.Get()
	gain := -60.0
	if s.InputVolume > 0.001 {
		gain = 20 * math.Log10(s.InputVolume)
	}
	e.capSet.Store(&capSettings{
		gainDB: gain, noise: noiseMode(s.NoiseMode), agc: s.AutoGain,
		ptt: s.GateMode == config.GatePTT, threshold: s.GateThresholdDB,
		autoSens: s.AutoSensitivity, quality: codec.ParseQuality(s.VoiceQuality),
		echo: e.echoCanceller(),
	})
}

// ApplyConfig makes the current settings effective. The capture thread picks
// up the new snapshot at its next frame.
func (e *Engine) ApplyConfig() {
	s := e.cfg.Get()
	e.publishCap()
	e.autoSens.Store(s.AutoSensitivity)
	if !s.AutoSensitivity {
		e.thrBits.Store(f64bits(s.GateThresholdDB))
	}
	e.master.Store(math.Float32bits(float32(s.MasterVolume)))
	e.sounds.Store(s.Sounds)
	e.mus.ducking.Store(s.MusicDucking)
	if e.hk != nil {
		e.hk.SetBindings(e.bindings())
	}
	e.applyShareHost()
	e.audioMu.Lock()
	if e.audioOn {
		if e.capture != nil && e.lastCfgDev[0] != s.InputDevice {
			e.capture.SetDevice(s.InputDevice)
		}
		if e.render != nil && e.lastCfgDev[1] != s.OutputDevice {
			e.render.SetDevice(s.OutputDevice)
			if e.echo.loop != nil {
				e.echo.loop.SetDevice(s.OutputDevice)
			}
		}
		e.lastCfgDev = [2]string{s.InputDevice, s.OutputDevice}
	}
	e.audioMu.Unlock()
	e.echoConfigChanged(s)
	e.notify()
}

func (e *Engine) onHotkey(ev hotkey.Event) {
	switch ev.Action {
	case hotkey.ActionPTT:
		e.ptt.Store(ev.Down)
	case hotkey.ActionMute:
		if ev.Down {
			e.SetMuted(!e.muted.Load() && !e.deaf.Load())
		}
	case hotkey.ActionDeafen:
		if ev.Down {
			e.SetDeafened(!e.deaf.Load())
		}
	case hotkey.ActionShare:
		if ev.Down {
			go e.onShareHotkey() // starting a capture takes a while
		}
	}
}

// PlayCue plays a notification sound if sounds are enabled and audio is running.
func (e *Engine) PlayCue(c Cue) {
	if e.sounds.Load() && e.audioRun.Load() {
		e.cueReq.Or(1 << c)
	}
}

func (e *Engine) loadIdentity() (identity.Device, error) {
	if e.ident != nil {
		return *e.ident, nil
	}
	if e.identErr != nil && !errors.Is(e.identErr, identity.ErrUnreadable) {
		e.identErr = nil
	}
	if e.identErr != nil {
		return identity.Device{}, e.identErr
	}
	path := ""
	if e.opt.DataDir != "" {
		path = filepath.Join(e.opt.DataDir, "identity.bin")
	}
	dev, _, err := identity.LoadOrCreateDevice(path)
	if err != nil && !errors.Is(err, identity.ErrUpgradeFailed) {
		e.identErr = err
		if errors.Is(err, identity.ErrUnreadable) {
			return dev, errors.New("Your device identity file could not be read. It may belong to another Windows user.")
		}
		return dev, fmt.Errorf("Could not load your device identity: %w", err)
	}
	e.ident = &dev
	return dev, nil
}

func (e *Engine) userName() string {
	n := proto.SanitizeName(e.cfg.Get().Name)
	return n
}

func (e *Engine) newSession(key proto.Keypair, dev identity.Device, rooms *client.RoomStore, m *udpsock.Meter, host *client.HostConfig, onControl func([]byte)) *client.Session {
	var s *client.Session
	x := dev.X25519
	cc := client.Config{
		Key: key, E2EKey: &x, Sign: dev.Sign, Host: host, Name: e.userName(), Rooms: rooms, Timings: e.opt.ClientTimings,
		Bind4: e.opt.ClientBind4, Network: e.opt.ClientNetwork, Logger: e.log,
		OnVoice: e.onVoice, Meter: m,
		OnVideo: e.onVideo, OnSharerFeedback: e.onSharerFeedback, OnShareAudio: e.onShareAudio,
		OnShareKeyframe: e.onShareKeyframe, OnShareKeyIn: e.onShareKeyIn, OnRoomRekey: e.onRoomRekey,
		DropIn:      func() bool { d := e.opt.VideoDropIn; return d != nil && d() }, // read when asked: tests set it later
		OnMusicInfo: e.onMusicInfo, OnMusicMeta: e.onMusicMeta, OnMusicAudio: e.onMusicAudio, OnMusicNack: e.onMusicNack,
		OnControl: onControl, OnRelayMove: e.onRelayMove,
		AwayHold: e.opt.AwayHold, GuestWindow: e.opt.GuestWindow, Stamper: e.stamper,
	}
	cc.OnCaps = func(c proto.Caps) { e.onCaps(s, c) }
	cc.OnChange = func() { e.onClientChange(s) }
	s = client.New(cc)
	return s
}

// Host starts a server and joins it as the hosting user.
func (e *Engine) Host() error { return e.host(nil, nil) }

// host is Host; resume, if set, restores the room state of the previous run
// (an update restart).
func (e *Engine) host(resume *server.ResumeState, carry *hostCarry) error {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	// What an unfinished approval from outside left must not count in the room.
	if first, err := e.homes.First(); err == nil {
		l := e.roomLock(first.ID())
		l.Lock()
		err := e.revertBeforeHosting(first)
		l.Unlock()
		if err != nil {
			return err
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sess != nil || e.closed {
		return ErrBusy
	}
	ident, err := e.loadIdentity()
	if err != nil {
		return err
	}
	// This PC hosts the first room only (docs/14, 14.1).
	room, err := e.homes.First()
	if err != nil {
		return err
	}
	// A resumed room keeps its ID and goes on above the epochs it had used.
	if carry != nil {
		if err := room.State().Adopt(carry.Room, carry.Epoch); err != nil {
			return err
		}
	}
	docs, release, err := e.useDocs(room, ident)
	if err != nil {
		return err
	}
	hosted := false
	defer func() {
		if !hosted {
			release()
		}
	}()
	if carry != nil {
		_ = docs.Adopt(carry.Registry, carry.Rules)
	}
	lh := &localHost{room: room, docs: docs, release: release, pins: map[[32]byte][]byte{}}
	if carry != nil && resume != nil {
		for _, p := range carry.Pins {
			lh.pins[p.X25519] = p.Ed25519
		}
	}
	// The hosting user's member client has a fresh transport key for its session
	// with its own server; its end-to-end identity is the device's.
	hostKey, err := proto.GenerateKeypair()
	if err != nil {
		return err
	}
	m := new(udpsock.Meter)
	st, pol := e.cfg.Get(), room.Policies()
	sc := server.Config{
		Identity: ident.X25519, HostSign: ident.SignPublic(), HostDevice: ident.X25519.Public, Room: room.ID(),
		HostClientKey: hostKey.Public, Members: room.Members(),
		Listen4:  fmt.Sprintf("0.0.0.0:%d", st.Port),
		NAT:      server.NATConfig{ManualAddr: st.PublicAddr, PortMapping: permOf(st.PortMapping), Map: e.mapConfig()},
		OnChange: e.onServerChange, Logger: e.log, Meter: m,
		SharePolicy: policyOf(pol.Share), ShareUploadLimitKbps: pol.VideoLimitKbps,
		MusicPolicy: policyOf(pol.Music),
		Resume:      resume,
	}
	if e.opt.ServerHook != nil {
		e.opt.ServerHook(&sc)
	}
	srv, err := server.Start(sc)
	for try := 0; err != nil && resume != nil && try < 20; try++ {
		// The previous process may still be closing its socket.
		time.Sleep(250 * time.Millisecond)
		srv, err = server.Start(sc)
	}
	if err != nil {
		return fmt.Errorf("Could not start hosting on UDP port %d. Is another program using it? (%w)", st.Port, err)
	}
	hostCfg := &client.HostConfig{
		Room: room.ID(), Epochs: room.State(), KeyOf: srv.UserKey,
		Vet: func(id e2e.PublicIdentity, name string) bool { return e.vet(srv, lh, id) },
	}
	hostCfg.RelayMove = e.currentMove
	sess := e.newSession(hostKey, ident, nil, m, hostCfg, nil)
	e.startDocs(lh, srv)
	e.lh = lh
	addr := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), srv.Addr().Port())
	e.beginLocked(sess, srv, ident.X25519.Public, m)
	if err := sess.ConnectDirect(ident.X25519.Public, addr); err != nil {
		hosted = true // the teardown releases the documents
		e.abortUnlocked()
		return err
	}
	hosted = true
	return nil
}

// Join connects with an invite code.
func (e *Engine) Join(code string) error {
	inv, err := invite.Decode(code)
	if errors.Is(err, invite.ErrOldVersion) {
		return ErrOldInvite
	}
	if err != nil {
		return ErrBadInvite
	}
	e.opMu.Lock()
	defer e.opMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sess != nil || e.closed {
		return ErrBusy
	}
	ident, err := e.loadIdentity()
	if err != nil {
		return err
	}
	m := new(udpsock.Meter)
	sess := e.newSession(ident.X25519, ident, e.rooms, m, nil, nil)
	e.beginLocked(sess, nil, inv.HostKey, m)
	if err := sess.ConnectInvite(code); err != nil {
		e.abortUnlocked()
		return ErrBadInvite
	}
	return nil
}

// JoinRoom rejoins a saved room as a remembered member.
func (e *Engine) JoinRoom(id string) error {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sess != nil || e.closed {
		return ErrBusy
	}
	var room *client.Room
	for _, r := range e.rooms.List() {
		if r.ID() == id {
			r := r
			room = &r
			break
		}
	}
	if room == nil {
		return ErrNoRoom
	}
	ident, err := e.loadIdentity()
	if err != nil {
		return err
	}
	m := new(udpsock.Meter)
	sess := e.newSession(ident.X25519, ident, e.rooms, m, nil, nil)
	e.beginLocked(sess, nil, room.HostKey, m)
	if err := sess.ConnectRoom(*room); err != nil {
		e.abortUnlocked()
		if errors.Is(err, client.ErrRoomNeedsInvite) {
			return ErrOldRoom
		}
		return err
	}
	return nil
}

// Rooms lists the saved rooms, most recent first.
func (e *Engine) Rooms() []client.Room { return e.rooms.List() }

// RemoveRoom forgets a saved room.
func (e *Engine) RemoveRoom(id string) {
	for _, r := range e.rooms.List() {
		if r.ID() == id {
			_ = e.rooms.Remove(r.HostKey)
		}
	}
	e.notify()
}

// beginLocked installs a new session. e.mu must be held.
func (e *Engine) beginLocked(sess *client.Session, srv *server.Server, hostKey [32]byte, meter *udpsock.Meter) {
	e.gen++
	e.sess, e.srv, e.hostKey, e.prefKey = sess, srv, hostKey, hostKey
	e.meter.Store(meter)
	e.peerLoss.Store(0)
	e.endReason = client.ReasonNone
	e.prevRoster, e.rosterInit, e.labelSaved = nil, false, false
	e.seenPending = map[uint32]bool{}
	e.selfID.Store(-1)
	e.canSend.Store(false)
	m, d := e.muted.Load() || e.deaf.Load(), e.deaf.Load()
	sess.SetState(m, d)
	e.cur.Store(sess)
	e.loadMusicPref(sess, hostKey)
	e.notify()
}

// abortUnlocked tears down a session that failed to start. e.mu must be held;
// it is released while the session and server shut down, because both wait for
// goroutines that take e.mu.
func (e *Engine) abortUnlocked() {
	e.mu.Unlock()
	e.teardownOp(client.ReasonNone, 0)
	e.mu.Lock()
}

// Leave leaves the room (sending Bye), stops the server if hosting, and stops
// the audio streams unless the mic test is running.
func (e *Engine) Leave() { e.teardown(client.ReasonNone, 0) }

// DismissEnded clears the "room ended" message.
//
// A session that has ended but is still being torn down already shows as idle
// with its end reason; dismissing it must stick, so the teardown that follows
// does not bring the message back.
func (e *Engine) DismissEnded() {
	e.mu.Lock()
	sess, gen := e.sess, e.gen
	e.mu.Unlock()
	ended := sess != nil && sess.Status().State == client.StateEnded
	e.mu.Lock()
	e.endReason = client.ReasonNone
	if ended && e.sess == sess {
		e.dismissGen = gen
	}
	e.mu.Unlock()
	e.notify()
}

// teardown ends the current session. If gen is non-zero it only acts when it
// still matches (so a stale end notification cannot kill a newer session).
func (e *Engine) teardown(reason client.Reason, gen uint64) {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	e.teardownOp(reason, gen)
}

func (e *Engine) teardownOp(reason client.Reason, gen uint64) {
	e.mu.Lock()
	if e.sess == nil || (gen != 0 && gen != e.gen) {
		e.mu.Unlock()
		return
	}
	sess, srv, rh, lh := e.sess, e.srv, e.rh, e.lh
	if rh != nil && !e.closed {
		e.mu.Unlock()
		e.keepWaiting(rh)
		e.mu.Lock()
	}
	e.sess, e.srv, e.lh, e.rh = nil, nil, nil, nil
	e.resuming = ""
	e.meter.Store(nil)
	e.peerLoss.Store(0)
	if e.dismissGen == e.gen {
		reason = client.ReasonNone // the user already dismissed this end
	}
	e.endReason = reason
	e.cur.Store(nil)
	e.canSend.Store(false)
	e.selfID.Store(-1)
	e.mu.Unlock()

	// Stop sharing and watching first, while the session can still say so.
	e.shutdownShare()
	e.shutdownMusic()
	e.stopDocs()
	e.stopRelayHost(rh)
	// Close sends Bye; the server stops last so it can tell the others. For an
	// update restart the server instead tells everyone it will be back, first,
	// so the others do not see the host leave.
	switch {
	case srv != nil && e.handoff.Load():
		srv.Handoff()
		sess.Close()
	case e.handoff.Load():
		sess.CloseForUpdate() // the host keeps an "allow once" admission for the reconnect window
	default:
		sess.Close()
		if srv != nil {
			srv.Stop()
		}
	}
	if lh != nil {
		lh.release()
	}
	e.clearRemotes()
	e.ptt.Store(false)
	e.updateAudio()
	if rh != nil {
		rh.release()
		e.syncApproversOp() // the room the owner left is watched again
	}
	e.notify()
}

// Close ends everything and releases the audio devices. The engine cannot be
// used afterwards.
func (e *Engine) Close() {
	e.mu.Lock()
	e.closed = true
	e.mu.Unlock()
	e.micTest.Store(false)
	e.teardown(client.ReasonNone, 0)
	e.closeOutside(e.handoff.Load())
	e.updateAudio()
}

func (e *Engine) onServerChange() {
	e.mu.Lock()
	srv := e.srv
	e.mu.Unlock()
	if srv == nil {
		return
	}
	e.refreshDocs()
	e.checkNewPending()
	e.notify()
}

// checkNewPending plays the request cue for a waiting user the host has not
// heard about yet. A user counts once its join request (with its name) is here,
// so it can come from the server (a new waiting user) or from the client (the
// request arrived).
func (e *Engine) checkNewPending() {
	e.mu.Lock()
	sess, srv, rh := e.sess, e.srv, e.rh
	e.mu.Unlock()
	if (srv == nil && rh == nil) || sess == nil {
		return
	}
	newReq := false
	var pend []server.PendingInfo
	if rh != nil {
		pend = rh.pending()
	} else {
		pend = e.pendingViews(sess, srv)
	}
	e.mu.Lock()
	for _, p := range pend {
		if !e.seenPending[p.ID] {
			e.seenPending[p.ID] = true
			newReq = true
		}
	}
	e.mu.Unlock()
	if newReq {
		e.PlayCue(CueRequest)
	}
}

func (e *Engine) onClientChange(s *client.Session) {
	if s == nil || e.cur.Load() != s {
		return
	}
	st := s.Status()
	e.mu.Lock()
	if st.State == client.StateConnected {
		e.resuming = ""
	}
	gen := e.gen
	if e.sess != s {
		e.mu.Unlock()
		return
	}
	self := -1
	if st.State == client.StateConnected || st.State == client.StateReconnecting {
		self = int(st.UserID)
	}
	e.selfID.Store(int32(self))
	serverMuted := false
	for _, u := range st.Roster {
		if int(u.ID) == self && u.Flags&proto.FlagServerMuted != 0 {
			serverMuted = true
		}
	}
	worst := 0
	if st.State == client.StateConnected {
		worst = fecLoss(st.Roster, self, st.UpLossPct)
	}
	e.peerLoss.Store(int32(worst))
	e.canSend.Store(st.State == client.StateConnected && !serverMuted)
	if st.State == client.StateConnected {
		// Announce the current mute and deafen state again on every (re)connect.
		s.SetState(e.muted.Load() || e.deaf.Load(), e.deaf.Load())
	}
	var cues []Cue
	if st.State == client.StateConnected {
		cues = e.diffRosterLocked(st.Roster, self)
		e.saveLabelLocked(st.Roster)
	}
	hostKey := e.prefKey
	e.mu.Unlock()

	if st.State == client.StateConnected {
		e.reconcileRemotes(s, st.Roster, self, hostKey)
		e.syncViewers(st.Roster)
	}
	if e.shareConnState(st.State == client.StateConnected) {
		e.shareReconnected()
	}
	for _, c := range cues {
		e.PlayCue(c)
	}
	e.updateAudio()
	e.notify()
	if st.State == client.StateEnded {
		go e.teardown(st.Reason, gen)
	}
	e.checkNewPending() // a join request may have arrived (it does nothing unless hosting)
}

func (e *Engine) diffRosterLocked(roster []proto.RosterEntry, self int) []Cue {
	cur := make(map[uint8]string, len(roster))
	for _, u := range roster {
		cur[u.ID] = u.Name
	}
	var cues []Cue
	if e.rosterInit {
		join, leave := false, false
		for id, n := range cur {
			if int(id) != self && e.prevRoster[id] != n {
				join = true
			}
		}
		for id := range e.prevRoster {
			if _, ok := cur[id]; !ok && int(id) != self {
				leave = true
			}
		}
		if join {
			cues = append(cues, CueJoin)
		}
		if leave {
			cues = append(cues, CueLeave)
		}
	}
	e.prevRoster, e.rosterInit = cur, true
	return cues
}

// saveLabelLocked names a saved room after its host once the roster shows who
// that is.
func (e *Engine) saveLabelLocked(roster []proto.RosterEntry) {
	if e.labelSaved || e.srv != nil || e.rh != nil {
		return
	}
	for _, u := range roster {
		if u.Flags&proto.FlagHost != 0 && u.Name != "" {
			e.labelSaved = true
			name := u.Name + "'s room"
			_ = e.rooms.Update(e.hostKey, func(r *client.Room) { r.Label = name })
			return
		}
	}
}

// onVoice runs on the client's receive goroutine.
func (e *Engine) onVoice(user uint8, seq uint16, flags byte, opus []byte) {
	if t := e.opt.VoiceTap; t != nil {
		t(user, seq, flags, len(opus))
	}
	rm := e.remotes[user].Load()
	if rm == nil {
		rm = e.addRemote(user, "")
		if rm == nil {
			return
		}
	}
	rm.buf.Push(seq, flags, opus, time.Now())
}

// addRemote creates the playback state for a user, or returns the existing one.
func (e *Engine) addRemote(id uint8, name string) *remote {
	e.rmu.Lock()
	defer e.rmu.Unlock()
	if rm := e.remotes[id].Load(); rm != nil {
		return rm
	}
	if e.nRemote >= MaxRemotes {
		return nil
	}
	dec, err := codec.NewDecoder()
	if err != nil {
		return nil
	}
	rm := &remote{id: id, created: time.Now(), buf: jitter.New(dec)}
	rm.name.set(name)
	rm.setGain(1)
	e.applyPrefLocked(rm)
	e.remotes[id].Store(rm)
	e.nRemote++
	return rm
}

func (e *Engine) applyPrefLocked(rm *remote) {
	if rm.name.get() == "" {
		return
	}
	e.mu.Lock()
	hk := e.prefKey
	e.mu.Unlock()
	p := e.cfg.Get().User(config.UserKey(hk, rm.name.get()))
	rm.setGain(float32(p.Percent) / 100)
	rm.muted.Store(p.Muted)
}

func (e *Engine) clearRemotes() {
	e.rmu.Lock()
	for i := range e.remotes {
		e.remotes[i].Store(nil)
	}
	e.nRemote = 0
	e.rmu.Unlock()
}

// reconcileRemotes aligns playback state with the roster: users who left are
// dropped and an ID reused by another name starts with a fresh buffer.
func (e *Engine) reconcileRemotes(sess *client.Session, roster []proto.RosterEntry, self int, hostKey [32]byte) {
	e.rmu.Lock()
	defer e.rmu.Unlock()
	if e.cur.Load() != sess {
		return // a stale notification of a session that ended
	}
	inRoster := [256]bool{}
	for _, u := range roster {
		if int(u.ID) == self {
			continue
		}
		inRoster[u.ID] = true
		rm := e.remotes[u.ID].Load()
		if rm != nil && rm.name.get() != "" && rm.name.get() != u.Name {
			e.remotes[u.ID].Store(nil)
			e.nRemote--
			rm = nil
		}
		if rm == nil {
			if e.nRemote >= MaxRemotes {
				continue
			}
			dec, err := codec.NewDecoder()
			if err != nil {
				continue
			}
			rm = &remote{id: u.ID, created: time.Now(), buf: jitter.New(dec)}
			rm.name.set(u.Name)
			rm.setGain(1)
			p := e.cfg.Get().User(config.UserKey(hostKey, u.Name))
			rm.setGain(float32(p.Percent) / 100)
			rm.muted.Store(p.Muted)
			e.remotes[u.ID].Store(rm)
			e.nRemote++
		} else if rm.name.get() == "" {
			// Created by an early voice packet: adopt the name and preferences.
			rm.name.set(u.Name)
			p := e.cfg.Get().User(config.UserKey(hostKey, u.Name))
			rm.setGain(float32(p.Percent) / 100)
			rm.muted.Store(p.Muted)
		}
	}
	for i := range e.remotes {
		rm := e.remotes[i].Load()
		if rm != nil && !inRoster[i] && time.Since(rm.created) > 2*time.Second {
			e.remotes[i].Store(nil)
			e.nRemote--
		}
	}
}

func (e *Engine) remoteByID(id uint8) *remote { return e.remotes[id].Load() }

// SetUserVolume sets a remote user's local playback volume in percent (0-200).
func (e *Engine) SetUserVolume(id uint8, percent int) {
	percent = min(200, max(0, percent))
	e.setUserPref(id, func(p *config.UserPref) { p.Percent = percent }, func(rm *remote) { rm.setGain(float32(percent) / 100) })
	e.notify()
}

// SetUserMuted mutes a remote user for this listener only.
func (e *Engine) SetUserMuted(id uint8, muted bool) {
	e.setUserPref(id, func(p *config.UserPref) { p.Muted = muted }, func(rm *remote) { rm.muted.Store(muted) })
	e.notify()
}

// setUserPref changes a playback preference of the user with this ID. The UI
// lists users from the roster, which can be ahead of the playback state, so
// when there is no remote yet the preference is stored by name and applied when
// the remote appears. It runs under rmu, like the creation of remotes, so a
// remote created at the same moment cannot miss it.
func (e *Engine) setUserPref(id uint8, edit func(*config.UserPref), live func(*remote)) {
	e.rmu.Lock()
	defer e.rmu.Unlock()
	if rm := e.remotes[id].Load(); rm != nil {
		live(rm)
		e.saveUserPref(rm)
		return
	}
	sess := e.cur.Load()
	if sess == nil {
		return
	}
	name := ""
	for _, u := range sess.Status().Roster {
		if u.ID == id {
			name = u.Name
		}
	}
	if name == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock() // a room move must not come in between
	key := config.UserKey(e.prefKey, name)
	p := e.cfg.Get().User(key)
	edit(&p)
	e.cfg.SetUser(key, p)
}

func (e *Engine) saveUserPref(rm *remote) {
	if rm.name.get() == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock() // a room move must not come in between
	e.cfg.SetUser(config.UserKey(e.prefKey, rm.name.get()), config.UserPref{
		Percent: int(math.Round(float64(math.Float32frombits(rm.gain.Load())) * 100)), Muted: rm.muted.Load(),
	})
}

// SetMuted mutes or unmutes the microphone. Unmuting also undeafens.
func (e *Engine) SetMuted(m bool) {
	wasEff := e.muted.Load() || e.deaf.Load()
	e.muted.Store(m)
	if !m {
		e.deaf.Store(false)
	}
	e.afterSelfState(wasEff)
}

// SetDeafened deafens or undeafens. Deafening also mutes the microphone.
func (e *Engine) SetDeafened(d bool) {
	wasEff := e.muted.Load() || e.deaf.Load()
	e.deaf.Store(d)
	e.afterSelfState(wasEff)
}

func (e *Engine) afterSelfState(wasEffMuted bool) {
	m, d := e.muted.Load() || e.deaf.Load(), e.deaf.Load()
	if s := e.cur.Load(); s != nil {
		s.SetState(m, d)
	}
	if !d {
		switch {
		case m && !wasEffMuted:
			e.PlayCue(CueMute)
		case !m && wasEffMuted:
			e.PlayCue(CueUnmute)
		}
	}
	e.notify()
}

// SetMicTest turns the local loopback on or off. Audio streams run for the
// test even outside a room.
func (e *Engine) SetMicTest(on bool) {
	if on {
		e.loop.clear()
	}
	e.micTest.Store(on)
	e.updateAudio()
	e.notify()
}

// SetPTT sets the push-to-talk state directly (used when the key is not a hotkey).
func (e *Engine) SetPTT(held bool) { e.ptt.Store(held) }

func (e *Engine) onCapState(s audio.State) {
	e.stMu.Lock()
	e.capState = s
	if s.Phase == audio.PhaseRunning {
		e.noteDevice(&e.echo.capDev, s.DeviceID)
	}
	e.stMu.Unlock()
	e.notify()
}

func (e *Engine) onRenState(s audio.State) {
	e.stMu.Lock()
	e.renState = s
	changed := false
	if s.Phase == audio.PhaseRunning {
		changed = e.noteDevice(&e.echo.renDev, s.DeviceID)
	}
	e.stMu.Unlock()
	if changed {
		go e.evalEcho() // the output may be another kind of device now
	}
	e.notify()
}

// updateAudio starts or stops the audio streams and hotkey polling to match
// the need: in a connected room, or the mic test is running.
func (e *Engine) updateAudio() {
	e.audioMu.Lock()
	defer e.audioMu.Unlock()
	sess := e.cur.Load()
	want := e.micTest.Load()
	if sess != nil {
		switch sess.State() {
		case client.StateConnected, client.StateReconnecting:
			want = true
		}
	}
	if want == e.audioOn {
		return
	}
	if want {
		s := e.cfg.Get()
		e.lastCfgDev = [2]string{s.InputDevice, s.OutputDevice}
		e.cap.seq, e.cap.talking = 0, false
		e.cap.chain.Gate.Reset()
		e.cap.chain.Floor.Reset(true)
		e.cap.fec.Reset()
		e.loop.clear()
		e.stMu.Lock()
		e.capState, e.renState = audio.State{}, audio.State{}
		e.echo.capDev, e.echo.renDev = "", ""
		e.stMu.Unlock()
		e.capture = e.fac.NewCapture(e.onCapture, e.onCapState)
		e.render = e.fac.NewRender(e.onRender, e.onRenState)
		if sr, ok := e.render.(audio.StereoRenderStream); ok {
			sr.SetStereoFill(e.onRenderStereo) // the share sound keeps its stereo image
		}
		e.render.Start(s.OutputDevice)
		e.capture.Start(s.InputDevice)
		if e.hk != nil {
			e.hk.Start()
		}
		e.audioOn = true
		e.audioRun.Store(true)
		e.syncEchoLocked()
		return
	}
	e.audioRun.Store(false)
	if e.hk != nil {
		e.hk.Stop()
	}
	e.ptt.Store(false)
	e.capture.Stop()
	e.render.Stop()
	if c, ok := e.capture.(interface{ Close() }); ok {
		c.Close()
	}
	if c, ok := e.render.(interface{ Close() }); ok {
		c.Close()
	}
	e.capture, e.render = nil, nil
	e.audioOn = false
	e.stopEchoLocked()
	e.setTalking(false)
	e.levelBits.Store(f64bits(dsp.FloorDB))
	e.peakBits.Store(f64bits(dsp.FloorDB))
	e.stMu.Lock()
	e.capState, e.renState = audio.State{}, audio.State{}
	e.stMu.Unlock()
	e.notify()
}

// Server management (host only).

func (e *Engine) server() (*server.Server, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.srv == nil {
		return nil, ErrNotHosting
	}
	return e.srv, nil
}

// CreateInvite makes an invite and returns its code for the clipboard. The UI
// must never display the code.
func (e *Engine) CreateInvite(expiry time.Duration, uses int) (string, error) {
	if rh, err := e.relayHostOf(); err == nil {
		defer e.notify()
		return rh.createInvite(expiry, uses)
	}
	srv, err := e.server()
	if err != nil {
		return "", err
	}
	code, _, err := srv.CreateInvite(invite.Options{Expiry: expiry, Uses: uses})
	if errors.Is(err, server.ErrNoAddress) {
		return "", errors.New("No reachable address is known yet. Wait a few seconds and try again.")
	}
	e.notify()
	return code, err
}

// InviteCode returns the code of an existing invite, for copying again.
func (e *Engine) InviteCode(id [8]byte) (string, bool) {
	if rh, err := e.relayHostOf(); err == nil {
		rh.mu.Lock()
		defer rh.mu.Unlock()
		c, ok := rh.codes[id]
		return c, ok
	}
	srv, err := e.server()
	if err != nil {
		return "", false
	}
	return srv.InviteCode(id)
}

// RevokeInvite revokes an invite.
func (e *Engine) RevokeInvite(id [8]byte) {
	if rh, err := e.relayHostOf(); err == nil {
		ctx, cancel := rh.ctx()
		defer cancel()
		_ = rh.ctl.RevokeInvite(ctx, id)
		e.notify()
		return
	}
	if srv, err := e.server(); err == nil {
		srv.RevokeInvite(id)
		e.notify()
	}
}

// SetLocked locks or unlocks the room.
func (e *Engine) SetLocked(l bool) {
	if rh, err := e.relayHostOf(); err == nil {
		rh.mu.Lock()
		rh.locked = l
		rh.mu.Unlock()
		rh.wake()
		e.notify()
		return
	}
	if srv, err := e.server(); err == nil {
		srv.SetLocked(l)
		e.refreshDocs()
		e.notify()
	}
}

// pendingViews lists the users waiting for the host's decision. The server (the
// forwarder) knows who is waiting but not their names; the name and the safety
// code come from the join request the user sent the host over its pairwise
// channel. A waiting user whose join request has not arrived yet is not listed.
func (e *Engine) pendingViews(sess *client.Session, srv *server.Server) []server.PendingInfo {
	joins := sess.Joins()
	pend := srv.Pending()
	names := map[string]int{}
	for _, u := range sess.Status().Roster {
		names[proto.NameKey(u.Name)]++
	}
	out := make([]server.PendingInfo, 0, len(pend))
	for _, p := range pend {
		for _, j := range joins {
			if j.Identity.X25519 == p.Key {
				p.Name, p.SafetyCode = j.Name, j.SafetyCode
				out = append(out, p)
				names[proto.NameKey(j.Name)]++
				break
			}
		}
	}
	for i := range out {
		out[i].DuplicateName = names[proto.NameKey(out[i].Name)] > 1
	}
	return out
}

// Allow admits a waiting client. With remember it is also saved in the room's
// members, with the name it asked for and its signing key; otherwise it is admitted until
// it leaves (or is gone longer than the reconnect window).
func (e *Engine) Allow(id uint32, remember bool) error {
	if rh, err := e.relayHostOf(); err == nil {
		defer e.notify()
		return rh.allow(id, remember)
	}
	e.mu.Lock()
	sess, srv, lh := e.sess, e.srv, e.lh
	e.mu.Unlock()
	if srv == nil || sess == nil {
		return ErrNotHosting
	}
	defer e.notify()
	var pi *server.PendingInfo
	pend := e.pendingViews(sess, srv)
	for i := range pend {
		if pend[i].ID == id {
			pi = &pend[i]
		}
	}
	if pi == nil {
		return server.ErrNotFound
	}
	if remember {
		var sign []byte
		for _, j := range sess.Joins() {
			if j.Identity.X25519 == pi.Key {
				sign = j.Identity.Ed25519
			}
		}
		mem := lh.room.Members()
		was := mem.Has(pi.Key)
		if err := mem.AddIdentity(pi.Key, pi.Name, sign, time.Now()); err != nil {
			return err
		}
		e.refreshDocs()
		if err := srv.Allow(id, false); err != nil {
			if !was {
				_, _ = mem.Remove(pi.Key) // the user vanished meanwhile: undo
			}
			return err
		}
		return nil
	}
	return srv.Allow(id, false)
}

// Deny rejects a waiting client.
func (e *Engine) Deny(id uint32) error {
	if rh, err := e.relayHostOf(); err == nil {
		defer e.notify()
		return rh.deny(id)
	}
	srv, err := e.server()
	if err != nil {
		return err
	}
	defer e.notify()
	return srv.Deny(id)
}

// Kick removes a user and bans the device until the server restarts.
func (e *Engine) Kick(userID uint8) error {
	if rh, err := e.relayHostOf(); err == nil {
		defer e.notify()
		return rh.kickUser(userID)
	}
	srv, err := e.server()
	if err != nil {
		return err
	}
	defer e.notify()
	return srv.Kick(userID)
}

// SetServerMuted mutes a user for everyone.
func (e *Engine) SetServerMuted(userID uint8, m bool) error {
	if rh, err := e.relayHostOf(); err == nil {
		defer e.notify()
		ctx, cancel := rh.ctx()
		defer cancel()
		return relayErr(rh.ctl.ServerMute(ctx, userID, m))
	}
	srv, err := e.server()
	if err != nil {
		return err
	}
	defer e.notify()
	return srv.SetServerMuted(userID, m)
}

// RemoveMember forgets a remembered device and disconnects it.
func (e *Engine) RemoveMember(key [32]byte) error {
	if rh, err := e.relayHostOf(); err == nil {
		defer e.notify()
		return rh.removeMember(key)
	}
	srv, err := e.server()
	if err != nil {
		return err
	}
	defer e.notify()
	return srv.RemoveMember(key)
}

// fecLoss is what the adaptive FEC reacts to: the worse of our own uplink
// loss (measured by the server, -1 if unknown) and the highest loss any other
// user has in the roster. A roster loss is that user's worse direction, so it
// can include their uplink, which our stream does not use; erring towards
// FEC costs only some bitrate, and the 30 s hold-off stops it flapping.
func fecLoss(roster []proto.RosterEntry, self, ownUplink int) int {
	worst := max(ownUplink, 0)
	for _, u := range roster {
		if int(u.ID) != self {
			worst = max(worst, int(u.Loss))
		}
	}
	return worst
}

// setTalking records whether this user's voice is being sent. A change wakes
// the listeners (the tray icon shows it), coalesced like every notification;
// repeated stores of the same value cost one atomic swap.
func (e *Engine) setTalking(v bool) {
	if e.selfTalking.Swap(v) != v {
		e.notify()
	}
}

// vetMember is the host's check of a device that asks to join, beyond what the
// forwarder admitted: a remembered device must come back with the signing key
// it first showed. A device remembered by protocol v1 has none saved yet; the
// first time it joins with v2 (proving the key together with its device key
// inside its authenticated pairwise channel) the key is saved, with no new
// approval (docs/11, section 11.7.2).
func vetMember(mem *members.Store, id e2e.PublicIdentity) bool {
	m, ok := mem.Get(id.X25519)
	if !ok {
		return true
	}
	if len(m.Sign) == 0 {
		_ = mem.AddIdentity(id.X25519, m.Name, id.Ed25519, m.Added)
		return true
	}
	return bytes.Equal(m.Sign, id.Ed25519)
}

// vet decides whether a user the forwarder admitted may be listed under this
// identity: a remembered member must show the signing key it is remembered with
// (a v1 member's key is learned now); a person allowed once is pinned to the
// first signing key it showed, for as long as it stays admitted, also across an
// update restart.
func (e *Engine) vet(srv *server.Server, lh *localHost, id e2e.PublicIdentity) bool {
	mem := lh.room.Members()
	m, had := mem.Get(id.X25519)
	if !vetMember(mem, id) {
		return false
	}
	if had {
		if len(m.Sign) == 0 {
			e.refreshDocs() // a v1 member's signing key is known now
		}
		return true
	}
	lh.pinMu.Lock()
	defer lh.pinMu.Unlock()
	if !srv.IsAdmittedOnce(id.X25519) {
		delete(lh.pins, id.X25519) // it left: the next approval starts afresh
		return true
	}
	if pin, ok := lh.pins[id.X25519]; ok {
		return bytes.Equal(pin, id.Ed25519)
	}
	if len(lh.pins) < 4096 {
		lh.pins[id.X25519] = bytes.Clone(id.Ed25519)
	}
	return true
}

// localHost is the hosting side of the room on this PC.
type localHost struct {
	room *hostroom.Room
	docs *hostdocs.Docs // the signed registry and rules
	// release gives the documents back (useDocs).
	release func()

	pinMu sync.Mutex
	pins  map[[32]byte][]byte // signing keys of the people allowed once, by device key
}

// hostedRoomLocked is the room being hosted (nil: none). e.mu must be held.
func (e *Engine) hostedRoomLocked() *hostroom.Room {
	switch {
	case e.lh != nil:
		return e.lh.room
	case e.rh != nil:
		return e.rh.room
	}
	return nil
}

// docsWorker keeps the signed registry and rules current while a room is
// hosted. Changes (a member remembered or forgotten, a rule changed) only kick
// it; it signs and writes on its own goroutine, never under a lock of the
// engine or the client, and it is stopped (and waited for) before a session ends.
type docsWorker struct {
	kick, stop, done chan struct{}
}

func (e *Engine) startDocs(lh *localHost, srv *server.Server) {
	d, mem := lh.docs, lh.room.Members()
	w := &docsWorker{kick: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	e.dw.Store(w)
	go func() {
		defer close(w.done)
		for {
			if _, _, err := d.UpdateRegistryFrom(mem.List); err != nil {
				e.log.Warn("signing the member registry failed", "err", err)
			}
			if _, err := d.UpdateRules(hostdocs.Rules{
				Share: e2e.Policy(srv.SharePolicy()), Music: e2e.Policy(srv.MusicPolicy()),
				VideoLimitKbps: srv.ShareUploadLimit(), Locked: srv.Locked(),
			}); err != nil {
				e.log.Warn("signing the room rules failed", "err", err)
			}
			select {
			case <-w.stop:
				return
			case <-w.kick:
			}
		}
	}()
}

// refreshDocs asks the worker to bring the documents up to date. It never
// blocks and may be called with any lock held.
func (e *Engine) refreshDocs() {
	if rh := e.rhw.Load(); rh != nil {
		rh.wake()
	}
	if w := e.dw.Load(); w != nil {
		select {
		case w.kick <- struct{}{}:
		default:
		}
	}
}

func (e *Engine) stopDocs() {
	if w := e.dw.Swap(nil); w != nil {
		close(w.stop)
		<-w.done
	}
}

// hostCarry is what an update restart carries of the room beyond the forwarder's
// own state: the room ID and the epochs used (so the room goes on with a higher
// epoch, never a lower one), the signed registry and rules, and the signing keys
// of the people allowed once who are still in the room. No key of the content
// layer is carried: every member makes new ones after the restart.
type hostCarry struct {
	Room     e2e.RoomID `json:"room"`
	Epoch    uint32     `json:"epoch"`
	Registry []byte     `json:"registry,omitempty"`
	Rules    []byte     `json:"rules,omitempty"`
	Pins     []hostPin  `json:"pins,omitempty"`
}

type hostPin struct {
	X25519  [32]byte `json:"x"`
	Ed25519 []byte   `json:"ed"`
	// Name is the name signed into the pass of a person allowed once on a relay.
	Name string `json:"name,omitempty"`
	// PassID is the ID of that pass (so that the owner can end it later).
	PassID [8]byte `json:"pass,omitempty"`
}

// exportCarry captures hostCarry for a resume file. admitted are the device
// keys the forwarder holds admitted (the same list as in its resume state).
func exportCarry(lh *localHost, admitted [][32]byte) *hostCarry {
	c := &hostCarry{Room: lh.room.ID(), Epoch: lh.room.State().Last()}
	c.Registry, _ = lh.docs.Registry()
	c.Rules, _ = lh.docs.Rules()
	lh.pinMu.Lock()
	defer lh.pinMu.Unlock()
	for _, k := range admitted {
		if ed, ok := lh.pins[k]; ok {
			c.Pins = append(c.Pins, hostPin{X25519: k, Ed25519: bytes.Clone(ed)})
		}
	}
	return c
}
