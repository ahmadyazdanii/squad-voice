package engine

import (
	"errors"
	"image"
	"math"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/appaudio"
	"squadvoice/internal/client"
	"squadvoice/internal/config"
	"squadvoice/internal/media"
	"squadvoice/internal/music"
	"squadvoice/internal/proto"
	"squadvoice/internal/screen"
	"squadvoice/internal/server"
	"squadvoice/internal/share"
)

// The music player in the engine: the player (your app's sound to the room), the
// listener (the room's music into your mix, with volume, mute and ducking), the
// Music player's state for the UI, and the host's controls. See docs/09-music-player.md.

// Music errors returned to the UI (the texts are shown as they are).
var (
	ErrAlreadyPlayingMusic = errors.New("You are already playing music.")
	ErrMusicUnsupported    = errors.New("The host needs SquadVoice 1.3 for the Music player.")
	ErrMusicApp            = errors.New("That app is not playing sound any more. Start it, then refresh the list.")
	ErrMusicCapture        = errors.New("Playing an app's sound needs Windows 10 version 2004 or newer.")
)

const (
	// infoExpiry: music is over for a listener when no MusicInfo came for this
	// long (the server repeats it every 2 s while music plays).
	infoExpiry = 6 * time.Second
	// musicWatchEvery is how often the Music player's flowing state is looked at while
	// music plays, so the UI follows pauses and resumes.
	musicWatchEvery = 250 * time.Millisecond
)

// MusicApp is an application that produces sound now and can be played.
type MusicApp struct {
	PID uint32
	// Exe is the executable file name, Name what to show for it.
	Exe, Name string
	// Active: it is playing sound this moment.
	Active bool
}

// musicState is the engine's music state.
type musicState struct {
	op sync.Mutex // serializes StartMusic, StopMusic and teardown

	lis  *music.Listener // read by the render thread; never replaced
	duck *music.Ducker   // render thread only

	gain      atomic.Uint32 // float32 bits: the Music player's volume as a factor (0..2)
	muted     atomic.Bool
	ducking   atomic.Bool
	duckBits  atomic.Uint32 // float32 bits: the ducking gain of the last frame
	nackBuf   [proto.MaxMusicNacks]uint16
	nackCount atomic.Uint64

	mu       sync.Mutex
	player   *music.Player
	pid      uint32              // the app the player plays
	quality  config.MusicQuality // the quality it was started with
	media    music.Media
	gen      uint64
	endText  string
	epoch    uint8
	active   bool // the last MusicInfo said music plays
	infoAt   time.Time
	info     proto.MusicInfo
	asm      music.Assembler
	watching bool
	lastSig  uint64
}

func (m *musicState) applyPref(p config.UserPref) {
	m.gain.Store(math.Float32bits(float32(min(max(p.Percent, 0), 200)) / 100))
	m.muted.Store(p.Muted)
}

func (m *musicState) pref() config.UserPref {
	return config.UserPref{Percent: int(math.Round(float64(math.Float32frombits(m.gain.Load())) * 100)), Muted: m.muted.Load()}
}

// MusicView is what the UI shows about the music player.
type MusicView struct {
	// Supported: the host knows the music player. MayPlay: you may start music
	// now. Reason says why not, in words ("" when you may, or no room).
	Supported, MayPlay bool
	Reason             string
	// CaptureOK says whether this computer can play an app's sound at all;
	// CaptureReason is the short reason when not.
	CaptureOK     bool
	CaptureReason string

	// Active: music plays in the room. Self: you are the player. PlayerID and
	// PlayerName say who, App which application.
	Active     bool
	Self       bool
	PlayerID   uint8
	PlayerName string
	App        string
	Quality    string

	// The track: Title and Artist (""), Art a small JPEG (nil), ArtVersion
	// changes when the picture does.
	Title, Artist string
	Art           []byte
	ArtVersion    uint32
	// Playing: sound is flowing now (heard, or sent). A pause shows as false.
	Playing bool
	// Paused: you are the player and the app says it is paused.
	Paused bool
	// CanControl: you are the player and the app has media controls.
	CanControl bool

	// Listener settings for the Music player (not for the player): volume 0-200, mute,
	// and whether the music is being ducked by voices now.
	Percent int
	Muted   bool
	Ducked  bool
	// Kbps is the rate you send (Self), Note an error in words (Self), and
	// EndReason why your music ended by itself ("" after a stop by you).
	Kbps      int
	Note      string
	EndReason string
}

// MyMusic reports whether this user plays music now (for the tray).
func (v MusicView) MyMusic() bool { return v.Active && v.Self }

func (e *Engine) musicSupported() (bool, string) {
	if e.opt.MusicSource != nil || music.CaptureSupported() {
		return true, ""
	}
	return false, "Needs Windows 10 version 2004 or newer."
}

// musicReasonText says why music cannot start, from a Caps reason.
func (e *Engine) musicReasonText(c client.MusicCaps) string {
	switch {
	case !c.Supported:
		return ErrMusicUnsupported.Error()
	case c.MayPlay:
		return ""
	}
	switch c.Reason {
	case proto.MusicNotAllowed:
		return "The host does not allow music in this room."
	case proto.MusicBusy:
		e.mus.mu.Lock()
		name := e.mus.info.Player
		e.mus.mu.Unlock()
		if n := e.nameOf(name); n != "" {
			return ltrName(n) + " is already playing music."
		}
		return "Someone is already playing music."
	case proto.MusicStoppedByHost:
		return "The host stopped your music."
	case proto.MusicServerMuted:
		return "You are muted by the host, so you cannot play music."
	}
	return "You cannot play music in this room right now."
}

func ltrName(n string) string { return n }

// nameOf returns the name of user id in the current roster ("" if unknown).
func (e *Engine) nameOf(id uint8) string {
	s := e.cur.Load()
	if s == nil {
		return ""
	}
	for _, u := range s.Status().Roster {
		if u.ID == id {
			return u.Name
		}
	}
	return ""
}

// MusicApps lists the programs that produce sound now (and so can be played),
// without SquadVoice itself, the active ones first.
func (e *Engine) MusicApps() ([]MusicApp, error) {
	if f := e.opt.MusicApps; f != nil {
		return f()
	}
	list, err := appaudio.ListSessions()
	if err != nil {
		return nil, err
	}
	return appsFrom(list, uint32(os.Getpid())), nil
}

// appsFrom turns audio sessions into the app list: one entry per executable
// (a browser has several audio processes), active ones first, never self.
func appsFrom(list []appaudio.Session, self uint32) []MusicApp {
	var out []MusicApp
	index := map[string]int{}
	for _, s := range list {
		if s.System || s.PID == 0 || s.PID == self || s.Exe == "" {
			continue
		}
		key := strings.ToLower(s.Exe)
		if i, ok := index[key]; ok {
			if s.Active && !out[i].Active {
				out[i].PID, out[i].Active = s.PID, true
			}
			continue
		}
		index[key] = len(out)
		out = append(out, MusicApp{PID: s.PID, Exe: s.Exe, Name: s.DisplayName, Active: s.Active})
	}
	// Stable: active first, in the order found.
	var act, idle []MusicApp
	for _, a := range out {
		if a.Active {
			act = append(act, a)
		} else {
			idle = append(idle, a)
		}
	}
	return append(act, idle...)
}

// MusicIcon is the program icon of an app from MusicApps (size x size pixels),
// taken from one of its windows.
func (e *Engine) MusicIcon(app MusicApp, size int) (*image.RGBA, error) {
	if f := e.opt.MusicIcon; f != nil {
		return f(app, size)
	}
	if src, ok := windowOf(app.Exe); ok {
		return screen.Icon(src, size)
	}
	return nil, screen.ErrNoIcon
}

// windowOf finds a window of the program with executable name exe.
func windowOf(exe string) (screen.Source, bool) {
	list, err := screen.Sources()
	if err != nil {
		return screen.Source{}, false
	}
	for _, s := range list {
		if s.Kind == screen.KindWindow && strings.EqualFold(s.Exe, exe) && s.Name != "" {
			return s, true
		}
	}
	return screen.Source{}, false
}

// reader returns the media reader, opened on first use (nil if the system
// media controls are not available).
func (e *Engine) mediaReader() music.Media {
	if e.opt.MusicMedia != nil {
		return e.opt.MusicMedia
	}
	r, err := media.Open()
	if err != nil {
		return nil
	}
	return r
}

// musicLink is a session as a music.Link, with the loss injection of tests.
type musicLink struct {
	*client.Session
	drop func() bool
}

func (l musicLink) SendMusicAudioPayload(pl []byte) error {
	if l.drop != nil && l.drop() {
		return nil
	}
	return l.Session.SendMusicAudioPayload(pl)
}

// StartMusic plays the sound of the app with process id pid (from MusicApps) to
// the room, at the quality of the settings. It returns once the capture runs,
// or with an error in words for the user.
func (e *Engine) StartMusic(pid uint32) error {
	return e.startMusic(pid, e.cfg.Get().MusicQuality)
}

// startMusic is StartMusic with the quality given.
func (e *Engine) startMusic(pid uint32, q config.MusicQuality) error {
	e.mus.op.Lock()
	defer e.mus.op.Unlock()
	sess := e.cur.Load()
	if sess == nil || sess.State() != client.StateConnected {
		return ErrNotInRoom
	}
	e.mus.mu.Lock()
	playing := e.mus.player != nil
	e.mus.mu.Unlock()
	if playing {
		return ErrAlreadyPlayingMusic
	}
	caps := sess.MusicCaps()
	if caps.Supported && !caps.MayPlay && caps.Reason == proto.MusicStoppedByHost {
		// The stop of the host is remembered until we say we stopped.
		_ = sess.SendMusicState(proto.MusicState{})
		for i := 0; i < 20 && !caps.MayPlay; i++ {
			time.Sleep(20 * time.Millisecond)
			caps = sess.MusicCaps()
		}
	}
	if !caps.Supported {
		return ErrMusicUnsupported
	}
	if !caps.MayPlay {
		return errors.New(e.musicReasonText(caps))
	}
	if ok, _ := e.musicSupported(); !ok {
		return ErrMusicCapture
	}
	apps, err := e.MusicApps()
	if err != nil {
		return err
	}
	var app *MusicApp
	for i := range apps {
		if apps[i].PID == pid && pid != uint32(os.Getpid()) {
			app = &apps[i]
		}
	}
	if app == nil {
		return ErrMusicApp
	}
	e.mus.mu.Lock()
	e.mus.gen++
	gen := e.mus.gen
	e.mus.epoch++
	epoch := e.mus.epoch
	e.mus.endText = ""
	e.mus.mu.Unlock()

	cfg := music.PlayerConfig{
		Link: musicLink{sess, e.opt.VideoDropOut}, PID: app.PID, Exe: app.Exe, App: app.Name,
		Quality: music.FromConfig(q), Epoch: epoch,
		Capture: e.opt.MusicSource, Media: e.mediaReader(),
		WindowTitle: func() string { return e.windowTitle(app.Exe) },
		OnEnd:       func(err error) { go e.onMusicEnd(gen, err) },
		OnChange:    e.notify, Logger: e.log,
	}
	p, err := music.StartPlayer(cfg)
	if err != nil {
		if cfg.Media != nil && e.opt.MusicMedia == nil {
			cfg.Media.Close()
		}
		return errors.New("Could not play that app: " + share.AudioErrText(err))
	}
	e.mus.mu.Lock()
	e.mus.player, e.mus.media = p, cfg.Media
	e.mus.pid, e.mus.quality = app.PID, q
	e.mus.mu.Unlock()
	e.startMusicWatch()
	e.notify()
	return nil
}

// windowTitle is the title of a window of the program (the fallback for the
// track when it has no media session).
func (e *Engine) windowTitle(exe string) string {
	if f := e.opt.MusicWindowTitle; f != nil {
		return f(exe)
	}
	if src, ok := windowOf(exe); ok {
		return src.Name
	}
	return ""
}

// onRoomRekey runs when this client made a new room key: the player sends its
// track data again, sealed with it (a member who joined cannot open what was
// sealed before).
func (e *Engine) onRoomRekey() {
	e.mus.mu.Lock()
	p := e.mus.player
	e.mus.mu.Unlock()
	if p != nil {
		p.Rekeyed()
	}
}

// onMusicEnd runs after the capture of the player ended by itself (the app was
// closed).
func (e *Engine) onMusicEnd(gen uint64, err error) {
	e.mus.op.Lock()
	defer e.mus.op.Unlock()
	e.mus.mu.Lock()
	if e.mus.gen != gen || e.mus.player == nil {
		e.mus.mu.Unlock()
		return
	}
	e.mus.endText = share.AudioErrText(err)
	e.mus.mu.Unlock()
	e.stopMusicLocked()
	e.notify()
}

// StopMusic stops your music.
func (e *Engine) StopMusic() {
	e.mus.op.Lock()
	defer e.mus.op.Unlock()
	e.mus.mu.Lock()
	e.mus.endText = ""
	e.mus.gen++
	e.mus.mu.Unlock()
	e.stopMusicLocked()
	e.notify()
}

func (e *Engine) stopMusicLocked() {
	e.mus.mu.Lock()
	p, m := e.mus.player, e.mus.media
	e.mus.player, e.mus.media = nil, nil
	e.mus.mu.Unlock()
	if p != nil {
		p.Stop()
	}
	if m != nil && e.opt.MusicMedia == nil {
		m.Close()
	}
}

// DismissMusicEnd clears MusicView.EndReason.
func (e *Engine) DismissMusicEnd() {
	e.mus.mu.Lock()
	e.mus.endText = ""
	e.mus.mu.Unlock()
	e.notify()
}

// MusicControl sends a transport command (media.PlayPause, Next, Previous) to
// the app you play.
func (e *Engine) MusicControl(cmd media.Command) {
	e.mus.mu.Lock()
	p := e.mus.player
	e.mus.mu.Unlock()
	if p == nil {
		return
	}
	go func() {
		_ = p.Control(cmd)
		time.Sleep(300 * time.Millisecond)
		e.notify()
	}()
}

// SetMusicVolume sets the playback volume of the Music player, in percent (0-200). It is
// kept for this host.
func (e *Engine) SetMusicVolume(percent int) {
	e.setMusicPref(func(p *config.UserPref) { p.Percent = min(max(percent, 0), 200) })
}

// SetMusicMuted mutes or unmutes the Music player for you only. The server then stops
// sending you the music. It is kept for this host.
func (e *Engine) SetMusicMuted(muted bool) {
	e.setMusicPref(func(p *config.UserPref) { p.Muted = muted })
}

func (e *Engine) setMusicPref(edit func(*config.UserPref)) {
	p := e.mus.pref()
	edit(&p)
	e.mus.applyPref(p)
	e.mu.Lock()
	sess := e.sess
	if sess != nil {
		e.cfg.SetUser(config.MusicPrefKey(e.prefKey), p)
	}
	e.mu.Unlock()
	if sess != nil {
		sess.SetMusicListen(!p.Muted)
	}
	e.notify()
}

// loadMusicPref applies the stored preference of the Music player of the room with hostKey
// and tells the server whether to send the music. e.mu is not held.
func (e *Engine) loadMusicPref(sess *client.Session, hostKey [32]byte) {
	p := e.cfg.Get().User(config.MusicPrefKey(hostKey))
	e.mus.applyPref(p)
	sess.SetMusicListen(!p.Muted)
}

// SetMusicDucking turns "lower music while people talk" on or off.
func (e *Engine) SetMusicDucking(on bool) {
	e.cfg.Update(func(s *config.Settings) { s.MusicDucking = on })
	e.ApplyConfig()
}

// SetMusicQuality sets the rate of the music you play (for the next music).
func (e *Engine) SetMusicQuality(q config.MusicQuality) {
	e.cfg.Update(func(s *config.Settings) { s.MusicQuality = q })
	e.notify()
}

// onMusicInfo runs on the client's receive goroutine.
func (e *Engine) onMusicInfo(m proto.MusicInfo) {
	e.mus.mu.Lock()
	was := e.mus.active
	changed := e.mus.info != m || was != m.Active()
	e.mus.info, e.mus.active, e.mus.infoAt = m, m.Active(), time.Now()
	if !m.Active() {
		e.mus.asm.Reset()
	}
	e.mus.mu.Unlock()
	if !m.Active() {
		e.mus.lis.Reset()
	}
	if m.Active() {
		e.startMusicWatch()
	}
	if changed {
		e.notify()
	}
}

// onMusicMeta runs on the client's receive goroutine.
func (e *Engine) onMusicMeta(m proto.MusicMeta) {
	e.mus.mu.Lock()
	changed := e.mus.active && m.Epoch == e.mus.info.Epoch && e.mus.asm.Add(m)
	e.mus.mu.Unlock()
	if changed {
		e.notify()
	}
}

// onMusicAudio runs on the client's receive goroutine for each relayed frame.
func (e *Engine) onMusicAudio(player uint8, h proto.MusicAudioHeader, opus []byte) {
	e.mus.lis.Push(h, opus)
	sess := e.cur.Load()
	if sess == nil {
		return
	}
	epoch, nk := e.mus.lis.DueNacks(e.mus.nackBuf[:0])
	if len(nk) > 0 {
		e.mus.nackCount.Add(uint64(len(nk)))
		_ = sess.SendMusicNack(proto.MusicNack{Epoch: epoch, Seqs: nk})
	}
}

// onMusicNack runs on the client's receive goroutine: the server asks the
// player for frames its uplink lost.
func (e *Engine) onMusicNack(n proto.MusicNack) {
	e.mus.mu.Lock()
	p := e.mus.player
	e.mus.mu.Unlock()
	if p != nil {
		p.Resend(n)
	}
}

// musicCapsChanged stops your music when the room no longer allows it.
func (e *Engine) musicCapsChanged(sess *client.Session, c proto.Caps) {
	mc := client.MusicCapsFrom(&c)
	e.mus.mu.Lock()
	p := e.mus.player
	e.mus.mu.Unlock()
	if p == nil || (mc.Supported && mc.MayPlay) {
		return
	}
	text := "Music stopped because of a problem."
	switch {
	case !mc.Supported:
		text = ErrMusicUnsupported.Error()
	case mc.Reason == proto.MusicNotAllowed:
		text = "The host does not allow music in this room."
	case mc.Reason == proto.MusicStoppedByHost:
		text = "The host stopped your music."
	case mc.Reason == proto.MusicServerMuted:
		text = "You are muted by the host, so you cannot play music."
	}
	go func() {
		e.mus.op.Lock()
		defer e.mus.op.Unlock()
		e.mus.mu.Lock()
		if e.mus.player != p {
			e.mus.mu.Unlock()
			return
		}
		e.mus.endText = text
		e.mus.mu.Unlock()
		e.stopMusicLocked()
		e.notify()
	}()
}

// startMusicWatch runs the watcher while music plays: it tells the UI when
// sound starts or stops flowing, and ends the music of a room that stopped
// announcing it.
func (e *Engine) startMusicWatch() {
	e.mus.mu.Lock()
	if e.mus.watching {
		e.mus.mu.Unlock()
		return
	}
	e.mus.watching = true
	e.mus.mu.Unlock()
	go func() {
		t := time.NewTicker(musicWatchEvery)
		defer t.Stop()
		for range t.C {
			e.mus.mu.Lock()
			live := e.mus.player != nil || (e.mus.active && time.Since(e.mus.infoAt) < infoExpiry)
			if !live && e.mus.active {
				e.mus.active = false
				e.mus.asm.Reset()
			}
			sig := e.musicSigLocked()
			changed := sig != e.mus.lastSig
			e.mus.lastSig = sig
			if !live {
				e.mus.watching = false
			}
			e.mus.mu.Unlock()
			if changed || !live {
				if !live {
					e.mus.lis.Reset()
				}
				e.notify()
			}
			if !live {
				return
			}
			if e.closedNow() {
				return
			}
		}
	}()
}

func (e *Engine) closedNow() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.closed
}

// musicSigLocked is a signature of what the watcher reports (flowing and the
// ducking). e.mus.mu is held.
func (e *Engine) musicSigLocked() uint64 {
	var sig uint64
	if e.mus.player != nil {
		if e.mus.player.Stats().Sending {
			sig |= 1
		}
	} else if e.mus.lis.Flowing() {
		sig |= 1
	}
	if math.Float32frombits(e.mus.duckBits.Load()) < 0.99 {
		sig |= 2
	}
	return sig
}

// shutdownMusic stops your music and forgets the room's. It runs at the start
// of a teardown, while the session still works.
func (e *Engine) shutdownMusic() {
	e.mus.op.Lock()
	defer e.mus.op.Unlock()
	e.mus.mu.Lock()
	e.mus.gen++
	e.mus.endText = ""
	e.mus.active = false
	e.mus.info = proto.MusicInfo{}
	e.mus.asm.Reset()
	e.mus.mu.Unlock()
	e.stopMusicLocked()
	e.mus.lis.Reset()
}

// mixMusic adds the room's music into r.shL and r.shR (already holding the
// share sound) and reports whether there is any. The listener is popped every
// frame, also while deaf or muted, so that it keeps its pace; the ducking
// envelope is stepped every frame too. It runs on the render thread and does
// not allocate.
func (e *Engine) mixMusic(deaf bool) bool {
	r := &e.ren
	m := &e.mus
	has := m.lis.Pop(r.shTmp[:])
	from, to := m.duck.Step(r.voiceHeard, m.ducking.Load())
	m.duckBits.Store(math.Float32bits(to))
	if !has || deaf || m.muted.Load() {
		return false
	}
	music.Mix(r.shL[:], r.shR[:], r.shTmp[:], from, to, math.Float32frombits(m.gain.Load()))
	return true
}

// StopUserMusic ends the music of a user (host only). The user cannot play
// again until they stop on their own side, which their client does when it
// learns about it.
func (e *Engine) StopUserMusic(userID uint8) error {
	if rh, err := e.relayHostOf(); err == nil {
		defer e.notify()
		ctx, cancel := rh.ctx()
		defer cancel()
		return relayErr(rh.ctl.StopMusic(ctx, userID))
	}
	srv, err := e.server()
	if err != nil {
		return err
	}
	defer e.notify()
	return srv.StopMusic(userID)
}

// SetMusicPolicy sets who may play music ("everyone", "host", "nobody"); it is
// saved in the settings and applied to the running room at once.
func (e *Engine) SetMusicPolicy(p config.SharePolicy) {
	e.cfg.Update(func(s *config.Settings) { s.MusicPolicy = p })
	e.applyShareHost()
	e.notify()
}

// musicView builds the MusicView of a snapshot.
func (e *Engine) musicView(sess *client.Session, users []UserView, self int) MusicView {
	c := sess.MusicCaps()
	ok, why := e.musicSupported()
	v := MusicView{Supported: c.Supported, MayPlay: c.MayPlay, Reason: e.musicReasonText(c), CaptureOK: ok, CaptureReason: why}
	cfg := e.cfg.Get()
	m := &e.mus
	m.mu.Lock()
	p, end, active, info, infoAt := m.player, m.endText, m.active, m.info, m.infoAt
	title, artist := m.asm.Title, m.asm.Artist
	art, artVer := m.asm.Art, m.asm.Version
	m.mu.Unlock()
	v.EndReason = end
	pref := m.pref()
	v.Percent, v.Muted = pref.Percent, pref.Muted
	v.Ducked = math.Float32frombits(m.duckBits.Load()) < 0.99
	if p != nil {
		st := p.Stats()
		v.Active, v.Self = true, true
		v.PlayerID = uint8(max(self, 0))
		v.App = info.App
		if v.App == "" {
			v.App = p.App()
		}
		v.Quality = string(cfg.MusicQuality)
		v.Title, v.Artist, v.Art, v.ArtVersion = st.Track.Title, st.Track.Artist, st.Track.Art, uint32(st.Track.Version)
		v.Playing, v.Kbps = st.Sending, st.Kbps
		v.Paused = st.Track.Known && !st.Track.Playing && !st.Sending
		v.CanControl = st.Track.Known
		if st.Err != nil {
			v.Note = share.AudioErrText(st.Err)
		}
	} else if active && time.Since(infoAt) < infoExpiry {
		v.Active, v.PlayerID, v.App = true, info.Player, info.App
		v.Quality = [...]string{"low", "normal", "high"}[min(info.Quality, 2)]
		v.Title, v.Artist, v.Art, v.ArtVersion = title, artist, art, artVer
		v.Playing = m.lis.Flowing()
	}
	for _, u := range users {
		if u.ID == v.PlayerID && v.Active {
			v.PlayerName = u.Name
		}
	}
	return v
}

// musicHostPolicy is the host's music policy for the HostView.
func musicHostPolicy(srv *server.Server) config.SharePolicy { return policyName(srv.MusicPolicy()) }
