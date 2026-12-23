package engine

import (
	"errors"
	"image"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/config"
	"squadvoice/internal/hostroom"
	"squadvoice/internal/proto"
	"squadvoice/internal/screen"
	"squadvoice/internal/server"
	"squadvoice/internal/share"
)

// Screen sharing errors returned to the UI (the texts are shown as they are).
var (
	ErrNotInRoom        = errors.New("Join a room first.")
	ErrAlreadySharing   = errors.New("You are already sharing your screen.")
	ErrShareUnsupported = errors.New("This room's host does not support screen sharing. Ask them to update SquadVoice.")
	ErrShareSource      = errors.New("That window or screen is no longer available.")
	ErrTooManyViewers   = errors.New("You can watch up to two screens at once.")
	ErrNoSuchUser       = errors.New("That person is not in the room.")
)

// MaxViewers is how many shares this client watches at once (the server allows
// two sharers).
const MaxViewers = server.MaxSharers

// videoGap is the least time between two VideoChanges notifications (about 60
// per second).
const videoGap = 16 * time.Millisecond

// endedViewerLinger is how long a viewer of a share that ended stays until the
// engine drops it by itself (the UI normally closes the window after 3 s).
const endedViewerLinger = 10 * time.Second

// ShareSource is something the user can share.
type ShareSource struct {
	// ID identifies the source for StartShare; it is stable while the window
	// or display exists.
	ID string
	// Window is true for a window, false for a whole display.
	Window  bool
	Name    string
	Exe     string
	Primary bool
	// W and H are the size in pixels (0 if unknown).
	W, H int
}

// ShareCapsView says what the room allows.
type ShareCapsView struct {
	// Supported is false for a host from before screen sharing existed (or
	// until the host's first message arrives).
	Supported bool
	// MayShare is true when StartShare can succeed now.
	MayShare bool
	// Reason is a sentence for the user when sharing is not possible, else "".
	Reason string
	// AudioSupported says whether this computer can share sound with a share
	// (Windows 10 version 2004 or newer); AudioReason is a short reason when not.
	AudioSupported bool
	AudioReason    string
}

// MyShareView describes the share of this user.
type MyShareView struct {
	Active, Paused bool
	SourceName     string
	// Kind is what is shared: screen.KindMonitor for a whole display,
	// screen.KindWindow for one window. Only meaningful while Active.
	Kind screen.Kind
	// W and H are the encoded size, FPS the target frame rate, Kbps the
	// measured rate and Viewers the number of people watching.
	W, H, FPS, Kbps int
	Viewers         int
	// Audio: the share carries sound now. AudioKbps is its rate and AudioNote
	// says in words why requested sound is not there ("" otherwise).
	Audio     bool
	AudioKbps int
	AudioNote string
	// Encoder names the encoder ("... (hardware)" or "Software (Microsoft)").
	Encoder string
	// Quality is "auto", "low", "medium" or "high".
	Quality string
	// EndReason is why the last share ended by itself, in words for the user
	// ("" after a stop by the user and while sharing). DismissShareEnd clears it.
	EndReason string
}

// shareState is the engine's screen sharing state.
type shareState struct {
	op opLock // serializes StartShare, StopShare and teardown

	mu       sync.Mutex
	sharer   *share.Sharer
	gen      uint64 // identifies the current share for its OnEnd
	lastSrc  string
	endText  string
	run      shareRun // how the running share was started
	viewers  map[uint8]*viewerEntry
	aud      [256]atomic.Pointer[shareAudio] // read by the render thread
	wasConn  bool                            // the session was connected at the last look
	everConn bool                            // ... and had been connected before

	cur    atomic.Pointer[share.Sharer]
	arr    [256]atomic.Pointer[share.Viewer]
	picker atomic.Uint64
	busyHK atomic.Bool

	co coalescer
}

// shareRun is how the running share was started (for an update restart).
type shareRun struct {
	src     string
	quality string
	cursor  bool
}

type viewerEntry struct {
	v     *share.Viewer
	aud   *shareAudio
	name  string
	endAt time.Time // since when the sharer is gone (zero while sharing)
}

// coalescer turns many pokes into at most one notification per videoGap.
type coalescer struct {
	mu      sync.Mutex
	last    time.Time
	pending bool
	ch      chan struct{}
}

func (c *coalescer) init() { c.ch = make(chan struct{}, 1) }

func (c *coalescer) poke() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending {
		return
	}
	if d := videoGap - time.Since(c.last); d > 0 {
		c.pending = true
		time.AfterFunc(d, c.fire)
		return
	}
	c.send()
}

func (c *coalescer) fire() {
	c.mu.Lock()
	c.pending = false
	c.send()
	c.mu.Unlock()
}

func (c *coalescer) send() {
	c.last = time.Now()
	select {
	case c.ch <- struct{}{}:
	default:
	}
}

// VideoChanges returns a channel that receives a value (coalesced, at most
// about 60 per second) when a watched stream has a new picture or state. The
// UI invalidates its viewer windows on it. It does not fire for the Snapshot;
// those use Changes.
func (e *Engine) VideoChanges() <-chan struct{} { return e.sh.co.ch }

func (e *Engine) backend() share.Backend {
	if e.opt.ShareBackend != nil {
		return e.opt.ShareBackend
	}
	return share.ScreenBackend{}
}

// ShareSources lists the windows and displays that can be shared. The list is
// taken fresh on every call.
func (e *Engine) ShareSources() ([]ShareSource, error) {
	list, err := e.backend().Sources()
	if err != nil {
		return nil, err
	}
	out := make([]ShareSource, 0, len(list))
	for _, s := range list {
		out = append(out, ShareSource{ID: s.ID, Window: s.Kind == share.KindWindow, Name: s.Name,
			Exe: s.Exe, Primary: s.Primary, W: s.W, H: s.H})
	}
	return out, nil
}

// ErrNoPreview means the share backend cannot show previews.
var ErrNoPreview = errors.New("Previews are not available.")

// ShareThumbnail is a small picture (at most maxW x maxH) of a source from
// ShareSources, for the picker. It is made on request and not kept.
func (e *Engine) ShareThumbnail(id string, maxW, maxH int) (*image.RGBA, error) {
	if p, ok := e.backend().(share.Previewer); ok {
		return p.Thumbnail(id, maxW, maxH)
	}
	return nil, ErrNoPreview
}

// ShareIcon is the program icon of a window source, size x size pixels.
func (e *Engine) ShareIcon(id string, size int) (*image.RGBA, error) {
	if p, ok := e.backend().(share.Previewer); ok {
		return p.Icon(id, size)
	}
	return nil, ErrNoPreview
}

func qualityByte(q string) uint8 {
	switch config.ShareQuality(q) {
	case config.ShareLow:
		return 1
	case config.ShareMedium:
		return 2
	case config.ShareHigh:
		return 3
	}
	return 0
}

func qualityName(b uint8) string {
	return [...]string{"auto", "low", "medium", "high"}[min(b, 3)]
}

// capsLink adds the test drop hook to a session's video send path.
type capsLink struct {
	*client.Session
	drop func() bool
}

func (l capsLink) SendVideoPayload(pl []byte) error {
	if l.drop != nil && l.drop() {
		return nil
	}
	return l.Session.SendVideoPayload(pl)
}

func (l capsLink) SendShareAudioPayload(pl []byte) error {
	if l.drop != nil && l.drop() {
		return nil
	}
	return l.Session.SendShareAudioPayload(pl)
}

func reasonText(c client.ShareCaps) string {
	switch {
	case !c.Supported:
		return ErrShareUnsupported.Error()
	case c.MayShare:
		return ""
	}
	return share.ReasonFromCaps(c.Reason).Text()
}

// StartShare starts sharing the source srcID (from ShareSources) with the
// quality "auto", "low", "medium" or "high". It returns once capture and
// encoder run, or with an error in words for the user. If the server does not
// allow it (host policy, two sharers already, stopped by the host, muted) the
// error says why.
func (e *Engine) StartShare(srcID, quality string, cursor bool) error {
	return e.startShare(srcID, quality, cursor, false)
}

// startShare is StartShare; paused starts the share paused (no picture leaves
// before the user resumes it).
func (e *Engine) startShare(srcID, quality string, cursor, paused bool) error {
	e.sh.op.Lock()
	defer e.sh.op.Unlock()
	sess := e.cur.Load()
	if sess == nil || sess.State() != client.StateConnected {
		return ErrNotInRoom
	}
	e.sh.mu.Lock()
	active := e.sh.sharer != nil
	e.sh.mu.Unlock()
	if active {
		return ErrAlreadySharing
	}
	caps := sess.ShareCaps()
	if caps.Supported && !caps.MayShare && caps.Reason == proto.ShareStoppedByHost {
		// The stop of the host is remembered until we say we stopped; our own
		// inactive state clears it. Wait briefly for the new Caps.
		_ = sess.SendShareState(proto.ShareState{})
		for i := 0; i < 20 && !caps.MayShare; i++ {
			time.Sleep(20 * time.Millisecond)
			caps = sess.ShareCaps()
		}
	}
	if !caps.Supported {
		return ErrShareUnsupported
	}
	if !caps.MayShare {
		if t := reasonText(caps); t != "" {
			return errors.New(t)
		}
		return errors.New(share.EndNotAllowed.Text())
	}
	src, err := e.backend().Open(srcID)
	if err != nil {
		if errors.Is(err, share.ErrNoSource) {
			return ErrShareSource
		}
		return err
	}

	e.sh.mu.Lock()
	e.sh.gen++
	id := e.sh.gen
	e.sh.endText = ""
	e.sh.mu.Unlock()
	areq := e.audioRequest(src)
	sh, err := share.StartSharer(share.SharerConfig{
		Link: capsLink{sess, e.opt.VideoDropOut}, Source: src, Quality: qualityByte(quality), Cursor: cursor, StartPaused: paused,
		Audio: areq, StartAudio: e.opt.ShareAudio,
		Logger: e.log, NewEncoder: e.opt.NewEncoder,
		OnEnd:    func(r share.EndReason, err error) { go e.onShareEnd(id, r, err) },
		OnChange: e.notify,
	})
	if err != nil {
		return shareStartError(err)
	}
	e.sh.mu.Lock()
	e.sh.sharer, e.sh.lastSrc = sh, srcID
	e.sh.run = shareRun{src: srcID, quality: qualityName(qualityByte(quality)), cursor: cursor}
	e.sh.cur.Store(sh)
	e.sh.mu.Unlock()
	e.notify()
	return nil
}

func shareStartError(err error) error {
	return errors.New("Could not start sharing: " + err.Error())
}

// onShareEnd runs after a share ended by itself (closed window, lost
// permission, failure).
func (e *Engine) onShareEnd(id uint64, r share.EndReason, err error) {
	e.sh.op.Lock()
	defer e.sh.op.Unlock()
	e.sh.mu.Lock()
	if e.sh.gen != id || e.sh.sharer == nil {
		e.sh.mu.Unlock()
		return
	}
	sh := e.sh.sharer
	e.sh.sharer = nil
	e.sh.cur.Store(nil)
	text := r.Text()
	if r == share.EndError && err != nil {
		text = "Screen sharing stopped: " + err.Error()
	}
	e.sh.endText = text
	e.sh.mu.Unlock()
	sh.Stop()
	e.notify()
}

// StopShare stops sharing. The server is told three times, so the share ends
// even if a packet is lost.
func (e *Engine) StopShare() {
	e.sh.op.Lock()
	defer e.sh.op.Unlock()
	e.stopShareLocked()
	e.notify()
}

func (e *Engine) stopShareLocked() {
	e.sh.mu.Lock()
	sh := e.sh.sharer
	e.sh.sharer = nil
	e.sh.cur.Store(nil)
	e.sh.gen++
	e.sh.endText = ""
	e.sh.mu.Unlock()
	if sh != nil {
		sh.Stop()
	}
}

// SetSharePaused pauses or resumes the share. Viewers see "paused" and no
// pictures are sent meanwhile.
func (e *Engine) SetSharePaused(p bool) {
	if sh := e.sh.cur.Load(); sh != nil {
		sh.SetPaused(p)
		e.notify()
	}
}

// DismissShareEnd clears MyShare.EndReason.
func (e *Engine) DismissShareEnd() {
	e.sh.mu.Lock()
	e.sh.endText = ""
	e.sh.mu.Unlock()
	e.notify()
}

// IsSharing reports whether a share is running.
func (e *Engine) IsSharing() bool { return e.sh.cur.Load() != nil }

func (e *Engine) onCaps(sess *client.Session, c proto.Caps) {
	if e.cur.Load() != sess {
		return
	}
	e.musicCapsChanged(sess, c)
	if sh := e.sh.cur.Load(); sh != nil {
		switch {
		case c.Bits&proto.CapScreenShare == 0:
			sh.Abort(share.EndUnsupported)
		case c.Bits&proto.CapMayShare == 0:
			r := share.ReasonFromCaps(c.Reason)
			if r == share.EndNone {
				r = share.EndNotAllowed
			}
			sh.Abort(r)
		}
	}
	e.notify()
}

func (e *Engine) onSharerFeedback(f proto.SharerFeedback) {
	if sh := e.sh.cur.Load(); sh != nil {
		sh.Feedback(f)
	}
}

// onShareKeyframe: a watcher got our share key, or the key was replaced, so the
// next picture must be a keyframe the current watchers can open.
func (e *Engine) onShareKeyframe() {
	if sh := e.sh.cur.Load(); sh != nil {
		sh.ForceKeyframe()
	}
}

// onShareKeyIn: the share key of sharer arrived; ask for a keyframe, as the
// pictures sent before it could not be opened.
func (e *Engine) onShareKeyIn(sharer uint8) {
	if v := e.sh.arr[sharer].Load(); v != nil {
		v.RequestKeyframe()
	}
}

// onVideo runs on the client's receive goroutine.
func (e *Engine) onVideo(sharer uint8, h proto.VideoHeader, data []byte) {
	v := e.sh.arr[sharer].Load()
	if v == nil {
		return
	}
	v.Push(h, data)
	if h.Frag == 0 {
		if a := e.sh.aud[sharer].Load(); a != nil {
			a.rcv.VideoClock(h.TS) // keeps the sound in step with the picture
		}
	}
}

// Watch starts or stops watching the share of user uid. Only a stream the
// user asked for is received and decoded. The viewer shows "waiting" until
// the first picture arrives.
func (e *Engine) Watch(uid uint8, on bool) error {
	if !on {
		e.dropViewer(uid)
		return nil
	}
	sess := e.cur.Load()
	if sess == nil || sess.State() != client.StateConnected {
		return ErrNotInRoom
	}
	st := sess.Status()
	if uid == st.UserID {
		return ErrNoSuchUser
	}
	name, found := "", false
	for _, u := range st.Roster {
		if u.ID == uid {
			name, found = u.Name, true
		}
	}
	if !found {
		return ErrNoSuchUser
	}
	e.sh.mu.Lock()
	defer e.sh.mu.Unlock()
	if e.sh.viewers[uid] != nil {
		return nil
	}
	if len(e.sh.viewers) >= MaxViewers {
		return ErrTooManyViewers
	}
	v, err := share.StartViewer(share.ViewerConfig{
		Link: sess, Sharer: uid, NewDecoder: e.opt.NewDecoder, Logger: e.log,
		OnChange: e.sh.co.poke,
	})
	if err != nil {
		return errors.New("Could not start the video decoder: " + err.Error())
	}
	if e.sh.viewers == nil {
		e.sh.viewers = map[uint8]*viewerEntry{}
	}
	ent := &viewerEntry{v: v, name: name}
	if a, err := newShareAudio(e.sharePref(name)); err == nil {
		for _, u := range st.Roster {
			if u.ID == uid {
				a.present.Store(u.Flags&proto.FlagShareAudio != 0)
			}
		}
		ent.aud = a
		e.sh.aud[uid].Store(a)
	}
	e.sh.viewers[uid] = ent
	e.sh.arr[uid].Store(v)
	e.notify()
	return nil
}

func (e *Engine) dropViewer(uid uint8) {
	e.sh.mu.Lock()
	ent := e.sh.viewers[uid]
	delete(e.sh.viewers, uid)
	e.sh.arr[uid].Store(nil)
	e.sh.aud[uid].Store(nil)
	e.sh.mu.Unlock()
	if ent != nil {
		ent.v.Stop()
		e.notify()
	}
}

// SetViewerSize tells the viewer of user uid the largest size the picture is
// needed at (the viewer window's size in pixels). The picture keeps its aspect
// ratio and is never enlarged; call it when the window is resized.
func (e *Engine) SetViewerSize(uid uint8, w, h int) {
	if v := e.sh.arr[uid].Load(); v != nil {
		v.SetSize(w, h)
	}
}

// VideoFrame returns the newest picture of user uid's share, its statistics
// and a generation number that changes when the picture or the state does. The
// picture is nil until the first one arrives and stays valid until the next
// VideoFrame call for the same user. Without a viewer for uid it returns nil,
// state ViewerEnded and generation 0.
func (e *Engine) VideoFrame(uid uint8) (*image.RGBA, share.ViewerStats, uint64) {
	if v := e.sh.arr[uid].Load(); v != nil {
		return v.Frame()
	}
	return nil, share.ViewerStats{State: share.ViewerEnded, LossPct: -1}, 0
}

// syncViewers aligns the viewers with the roster (called with each roster):
// viewers of users who left or whose ID now belongs to someone else are
// dropped, the others learn whether their sharer still shares or paused.
func (e *Engine) syncViewers(roster []proto.RosterEntry) {
	e.sh.mu.Lock()
	var drop []*share.Viewer
	now := time.Now()
	for uid, ent := range e.sh.viewers {
		var u *proto.RosterEntry
		for i := range roster {
			if roster[i].ID == uid {
				u = &roster[i]
			}
		}
		if u == nil || u.Name != ent.name {
			drop = append(drop, ent.v)
			delete(e.sh.viewers, uid)
			e.sh.arr[uid].Store(nil)
			e.sh.aud[uid].Store(nil)
			continue
		}
		sharing := u.Flags&proto.FlagSharing != 0
		if ent.aud != nil {
			ent.aud.present.Store(u.Flags&proto.FlagShareAudio != 0)
		}
		ent.v.SetSharerState(sharing, u.Flags&proto.FlagSharePaused != 0)
		switch {
		case sharing:
			ent.endAt = time.Time{}
		case ent.endAt.IsZero():
			ent.endAt = now
		case now.Sub(ent.endAt) > endedViewerLinger:
			drop = append(drop, ent.v)
			delete(e.sh.viewers, uid)
			e.sh.arr[uid].Store(nil)
			e.sh.aud[uid].Store(nil)
		}
	}
	e.sh.mu.Unlock()
	for _, v := range drop {
		v.Stop()
	}
}

// shareReconnected runs when the session became connected again: the server
// forgot our share and watches, viewers lost the chain.
func (e *Engine) shareReconnected() {
	if sh := e.sh.cur.Load(); sh != nil {
		sh.Resync()
	}
	e.sh.mu.Lock()
	for _, ent := range e.sh.viewers {
		ent.v.Resync()
	}
	e.sh.mu.Unlock()
}

// shareConnState notes the connection state and reports whether the session
// just came back after having been connected before.
func (e *Engine) shareConnState(connected bool) (back bool) {
	e.sh.mu.Lock()
	defer e.sh.mu.Unlock()
	if connected {
		back = !e.sh.wasConn && e.sh.everConn
		e.sh.everConn = true
	}
	e.sh.wasConn = connected
	return back
}

// shutdownShare stops the share and all viewers, telling the server while the
// session still works. It runs at the start of a teardown.
func (e *Engine) shutdownShare() {
	e.sh.op.Lock()
	defer e.sh.op.Unlock()
	e.stopShareLocked()
	e.sh.mu.Lock()
	vs := make([]*share.Viewer, 0, len(e.sh.viewers))
	for uid, ent := range e.sh.viewers {
		vs = append(vs, ent.v)
		e.sh.arr[uid].Store(nil)
		e.sh.aud[uid].Store(nil)
	}
	e.sh.viewers = nil
	e.sh.wasConn, e.sh.everConn = false, false
	e.sh.mu.Unlock()
	for _, v := range vs {
		v.Stop()
	}
}

// Host management.

func policyOf(p config.SharePolicy) server.SharePolicy {
	switch p {
	case config.PolicyHost:
		return server.SharePolicyHostOnly
	case config.PolicyNobody:
		return server.SharePolicyNobody
	}
	return server.SharePolicyEveryone
}

func policyName(p server.SharePolicy) config.SharePolicy {
	switch p {
	case server.SharePolicyHostOnly:
		return config.PolicyHost
	case server.SharePolicyNobody:
		return config.PolicyNobody
	}
	return config.PolicyEveryone
}

// StopUserShare ends the screen share of a user (host only). The user cannot
// share again until they stop on their own side, which their client does when
// it learns about it.
func (e *Engine) StopUserShare(userID uint8) error {
	if rh, err := e.relayHostOf(); err == nil {
		defer e.notify()
		ctx, cancel := rh.ctx()
		defer cancel()
		return relayErr(rh.ctl.StopShare(ctx, userID))
	}
	srv, err := e.server()
	if err != nil {
		return err
	}
	defer e.notify()
	return srv.StopShare(userID)
}

// SetSharePolicy sets who may share ("everyone", "host", "nobody"); it is saved
// for the hosted room (the first room when none is hosted) and applied to the
// running room at once.
func (e *Engine) SetSharePolicy(p config.SharePolicy) {
	e.setPolicies(func(r *hostroom.Policies) { r.Share = p })
}

// SetShareUploadLimit caps the video the host relays, in kbit/s (0 = automatic;
// the allowed values are config.ShareUploadLimits, others become 0).
func (e *Engine) SetShareUploadLimit(kbps int) {
	e.setPolicies(func(r *hostroom.Policies) { r.VideoLimitKbps = kbps })
}

// setPolicies changes the policies of the hosted room, or of the first room when
// none is hosted.
func (e *Engine) setPolicies(f func(*hostroom.Policies)) {
	e.mu.Lock()
	room := e.hostedRoomLocked()
	e.mu.Unlock()
	if room == nil {
		e.homes.SetFirstPolicies(f)
	} else if err := room.SetPolicies(f); err != nil {
		e.log.Warn("saving the room policies failed", "err", err)
	}
	e.applyShareHost()
	e.notify()
}

// applyShareHost pushes the share settings to the server when hosting.
func (e *Engine) applyShareHost() {
	e.mu.Lock()
	srv, lh, rh := e.srv, e.lh, e.rh
	e.mu.Unlock()
	if rh != nil {
		rh.wake() // the rules document is signed again and pushed
		return
	}
	if srv == nil {
		return
	}
	s := lh.room.Policies()
	if want := policyOf(s.Share); srv.SharePolicy() != want {
		srv.SetSharePolicy(want)
	}
	if srv.ShareUploadLimit() != s.VideoLimitKbps {
		srv.SetShareUploadLimit(s.VideoLimitKbps)
	}
	if want := policyOf(s.Music); srv.MusicPolicy() != want {
		srv.SetMusicPolicy(want)
	}
	e.refreshDocs()
}

// Hotkey.

// SharePickerRequests counts the times the share hotkey was pressed with no
// source to start (nothing chosen yet, or it is gone). The UI opens the picker
// whenever the value in the Snapshot grows.
func (e *Engine) SharePickerRequests() uint64 { return e.sh.picker.Load() }

// onShareHotkey: sharing stops; otherwise the last source of this run starts
// with the configured quality; with none, the UI is asked to open the picker.
func (e *Engine) onShareHotkey() {
	if !e.sh.busyHK.CompareAndSwap(false, true) {
		return
	}
	defer e.sh.busyHK.Store(false)
	if e.IsSharing() {
		e.StopShare()
		return
	}
	if e.cur.Load() == nil {
		return
	}
	e.sh.mu.Lock()
	id := e.sh.lastSrc
	e.sh.mu.Unlock()
	if id != "" {
		s := e.cfg.Get()
		err := e.StartShare(id, string(s.ShareQuality), s.ShareCursor)
		switch {
		case err == nil:
			return
		case errors.Is(err, ErrShareSource):
			// gone: pick again
		default:
			e.sh.mu.Lock()
			e.sh.endText = err.Error()
			e.sh.mu.Unlock()
			e.notify()
			return
		}
	}
	e.sh.picker.Add(1)
	e.notify()
}

// Snapshot parts.

func (e *Engine) shareCapsView(sess *client.Session) ShareCapsView {
	c := sess.ShareCaps()
	ok, why := e.shareAudioSupported()
	return ShareCapsView{Supported: c.Supported, MayShare: c.MayShare, Reason: reasonText(c), AudioSupported: ok, AudioReason: why}
}

func (e *Engine) myShareView() MyShareView {
	e.sh.mu.Lock()
	sh, end := e.sh.sharer, e.sh.endText
	e.sh.mu.Unlock()
	v := MyShareView{EndReason: end}
	if sh == nil {
		return v
	}
	st := sh.Stats()
	if !st.Active {
		return v
	}
	v.Active, v.Paused = true, st.Paused
	v.SourceName = st.Source.Name
	v.Kind = screen.KindWindow
	if st.Source.Kind == share.KindScreen {
		v.Kind = screen.KindMonitor
	}
	v.W, v.H, v.FPS, v.Kbps, v.Viewers = st.W, st.H, st.FPS, st.Kbps, st.Viewers
	v.Quality = qualityName(st.Quality)
	v.Audio, v.AudioKbps, v.AudioNote = st.Audio, st.AudioKbps, st.AudioErr
	v.Encoder = st.Encoder.Name
	if st.Encoder.Hardware {
		v.Encoder += " (hardware)"
	} else if v.Encoder == "" {
		v.Encoder = "Software"
	}
	return v
}

// viewing reports whether this client has a viewer for uid.
func (e *Engine) viewing(uid uint8) bool { return e.sh.arr[uid].Load() != nil }
