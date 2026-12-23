package ui

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gioui.org/gpu/headless"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"squadvoice/internal/audio"
	"squadvoice/internal/client"
	"squadvoice/internal/config"
	"squadvoice/internal/engine"
	"squadvoice/internal/invite"
	"squadvoice/internal/server"
	"squadvoice/internal/share"
)

type fakeBackend struct {
	snap   engine.Snapshot
	rooms  []client.Room
	detail bool

	// Screen sharing.
	mu      sync.Mutex
	sources []engine.ShareSource
	frame   *image.RGBA
	vstats  share.ViewerStats
	vgen    uint64
	started []string // "id/quality/cursor"
	stopped int
	watched map[uint8]bool
	vsize   map[uint8]image.Point
	vcalls  int
	// resumeEv are the events TakeResumeEvents hands out once.
	resumeEv []engine.ResumeEvent

	// Picker previews by source id; a missing one fails.
	thumbs, icons map[string]*image.RGBA

	music musicFake
	relayFake

	// Share sound of the watched sharers.
	audio   engine.ShareAudioView
	volSet  []int
	muteSet []bool

	// A log of the host and roster actions the UI asked for.
	cmu   sync.Mutex
	calls []string
}

// rec logs one action.
func (f *fakeBackend) rec(format string, args ...any) {
	f.cmu.Lock()
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
	f.cmu.Unlock()
}

// logged returns a copy of the action log.
func (f *fakeBackend) logged() []string {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	return append([]string(nil), f.calls...)
}

// did reports whether the action was logged.
func (f *fakeBackend) did(call string) bool {
	for _, c := range f.logged() {
		if c == call {
			return true
		}
	}
	return false
}

func (f *fakeBackend) Snapshot() engine.Snapshot   { return f.snap }
func (f *fakeBackend) Activity() uint64            { return 0 }
func (f *fakeBackend) SetMeterDetail(on bool)      { f.detail = on }
func (f *fakeBackend) Changes() <-chan struct{}    { return nil }
func (f *fakeBackend) Rooms() []client.Room        { return f.rooms }
func (f *fakeBackend) Host() error                 { f.rec("host"); return nil }
func (f *fakeBackend) Join(string) error           { return nil }
func (f *fakeBackend) JoinRoom(id string) error    { f.rec("joinroom %s", id); return nil }
func (f *fakeBackend) RemoveRoom(id string)        { f.rec("removeroom %s", id) }
func (f *fakeBackend) HostOnRelay(id string) error { f.rec("hostrelay %s", id); return f.hostErr }
func (f *fakeBackend) SetPortMapping(v string)     { f.rec("portmapping %s", v) }
func (f *fakeBackend) SetMemberCanJoinWithoutOwner(k [32]byte, can bool) error {
	f.rec("canjoin %d %v", k[0], can)
	return nil
}
func (f *fakeBackend) Leave()                        {}
func (f *fakeBackend) DismissEnded()                 {}
func (f *fakeBackend) SetMuted(bool)                 {}
func (f *fakeBackend) SetDeafened(bool)              {}
func (f *fakeBackend) SetMicTest(on bool)            { f.rec("mictest %v", on) }
func (f *fakeBackend) SetUserVolume(id uint8, p int) { f.rec("volume %d %d", id, p) }
func (f *fakeBackend) SetUserMuted(id uint8, m bool) { f.rec("mute %d %v", id, m) }
func (f *fakeBackend) CreateInvite(d time.Duration, n int) (string, error) {
	f.rec("invite %v %d", d, n)
	return "SQ1-X", nil
}
func (f *fakeBackend) InviteCode([8]byte) (string, bool) { return "SQ1-X", true }
func (f *fakeBackend) RevokeInvite(id [8]byte)           { f.rec("revoke %d", id[0]) }
func (f *fakeBackend) SetLocked(l bool)                  { f.rec("lock %v", l) }
func (f *fakeBackend) Allow(id uint32, remember bool) error {
	f.rec("allow %d remember=%v", id, remember)
	return nil
}
func (f *fakeBackend) Deny(id uint32) error { f.rec("deny %d", id); return nil }
func (f *fakeBackend) Kick(id uint8) error  { f.rec("kick %d", id); return nil }
func (f *fakeBackend) SetServerMuted(id uint8, m bool) error {
	f.rec("smute %d %v", id, m)
	return nil
}
func (f *fakeBackend) RemoveMember(k [32]byte) error { f.rec("forget %d", k[0]); return nil }
func (f *fakeBackend) ApplyConfig()                  {}

func (f *fakeBackend) ShareSources() ([]engine.ShareSource, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sources, nil
}
func (f *fakeBackend) ShareThumbnail(id string, maxW, maxH int) (*image.RGBA, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.thumbs[id]; ok {
		return p, nil
	}
	return nil, errors.New("no preview")
}
func (f *fakeBackend) ShareIcon(id string, size int) (*image.RGBA, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p, ok := f.icons[id]; ok {
		return p, nil
	}
	return nil, errors.New("no icon")
}
func (f *fakeBackend) StartShare(id, q string, c bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, fmt.Sprintf("%s/%s/%v", id, q, c))
	return nil
}
func (f *fakeBackend) StopShare()                        { f.mu.Lock(); f.stopped++; f.mu.Unlock() }
func (f *fakeBackend) SetSharePaused(bool)               {}
func (f *fakeBackend) DismissShareEnd()                  {}
func (f *fakeBackend) StopUserShare(id uint8) error      { f.rec("stopshare %d", id); return nil }
func (f *fakeBackend) SetSharePolicy(config.SharePolicy) {}
func (f *fakeBackend) SetShareUploadLimit(int)           {}
func (f *fakeBackend) VideoChanges() <-chan struct{}     { return nil }
func (f *fakeBackend) Watch(uid uint8, on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.watched == nil {
		f.watched = map[uint8]bool{}
	}
	f.watched[uid] = on
	return nil
}
func (f *fakeBackend) TakeResumeEvents() []engine.ResumeEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	ev := f.resumeEv
	f.resumeEv = nil
	return ev
}
func (f *fakeBackend) SetViewerSize(uid uint8, w, h int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.vsize == nil {
		f.vsize = map[uint8]image.Point{}
	}
	f.vsize[uid] = image.Pt(w, h)
}
func (f *fakeBackend) ShareAudio(uint8) engine.ShareAudioView {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.audio.Percent == 0 && !f.audio.Present && !f.audio.Muted {
		return engine.ShareAudioView{Percent: 100}
	}
	return f.audio
}
func (f *fakeBackend) SetShareVolume(_ uint8, p int) {
	f.mu.Lock()
	f.volSet = append(f.volSet, p)
	f.audio.Percent = p
	f.mu.Unlock()
}
func (f *fakeBackend) SetShareMuted(_ uint8, m bool) {
	f.mu.Lock()
	f.muteSet = append(f.muteSet, m)
	f.audio.Muted = m
	f.mu.Unlock()
}
func (f *fakeBackend) VideoFrame(uint8) (*image.RGBA, share.ViewerStats, uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vcalls++
	return f.frame, f.vstats, f.vgen
}

func roomSnap() engine.Snapshot {
	return engine.Snapshot{
		Phase: engine.PhaseConnected, Hosting: true, AudioRunning: true, MicLevelDB: -38, MicPeakDB: -30,
		ThresholdDB: -52,
		Data:        engine.DataView{UpKbps: 51.2, DownKbps: 102.4, UpBytes: 6_100_000, DownBytes: 6_200_000},
		Users: []engine.UserView{
			{ID: 1, Name: "Alex", Self: true, Host: true, PingMs: 1, Speaking: true, UpLossPct: -1, DownLossPct: -1},
			{ID: 2, Name: "Sara", PingMs: 34, VolumePct: 100, Speaking: true},
			{ID: 3, Name: "علی رضایی", PingMs: 61, LossPct: 2, VolumePct: 140},
			{ID: 4, Name: "Mehdi", Muted: true, PingMs: 48, VolumePct: 100},
			{ID: 5, Name: "Nima", Deafened: true, Muted: true, PingMs: 90, LossPct: 12, VolumePct: 100},
			{ID: 6, Name: "Parisa", ServerMuted: true, PingMs: 40, VolumePct: 60, LocalMuted: true},
		},
	}
}

func hostView() *engine.HostView {
	var key [32]byte
	key[0] = 9
	return &engine.HostView{
		Pending: []server.PendingInfo{{ID: 7, Name: "Sara", SafetyCode: "K3QD-8M2V", Fingerprint: "A1B2-C3D4-E5F6", DuplicateName: true},
			{ID: 8, Name: "Other"}},
		Invites: []invite.Info{
			{ID: [8]byte{1}, Expires: time.Now().Add(52 * time.Minute), Uses: 1, UsesLeft: 1},
			{ID: [8]byte{2}, Expires: time.Now().Add(23 * time.Hour), Uses: 5, UsesLeft: 3, Reserved: true},
		},
		Members: []server.MemberInfo{{Key: key, Name: "Reza", Fingerprint: "11AA-22BB", Online: true}, {Key: [32]byte{3}, Name: "علی رضایی", Fingerprint: "33CC-44DD"}},
		Network: server.NetworkStatus{PortMap: server.PortMapFailed, PortMapError: "The router did not answer.",
			STUNAddr: netip.MustParseAddrPort("203.0.113.5:7788"), Listen: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:7788")}},
	}
}

// layouter is what the screenshot helpers draw: the main window or a viewer.
type layouter interface{ Layout(gtx C) D }

func shot(t *testing.T, dir, name string, w, h int, a layouter) { shotCrop(t, dir, name, w, h, 0, a) }

// shotCrop is shot with the picture cut to cropH dp from the top (0 = no crop).
func shotCrop(t *testing.T, dir, name string, w, h, cropH int, a layouter) {
	t.Helper()
	win, err := headless.NewWindow(w*3/2, h*3/2)
	if err != nil {
		t.Skipf("no headless GPU: %v", err)
	}
	defer win.Release()
	var ops op.Ops
	size := image.Pt(w*3/2, h*3/2)
	for i := 0; i < 3; i++ {
		ops.Reset()
		gtx := layout.Context{
			Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1.5, PxPerSp: 1.5},
			Constraints: layout.Exact(size),
		}
		a.Layout(gtx)
		if err := win.Frame(&ops); err != nil {
			t.Fatal(err)
		}
	}
	img := image.NewRGBA(image.Rectangle{Max: size})
	if err := win.Screenshot(img); err != nil {
		t.Fatal(err)
	}
	var out image.Image = img
	if cropH > 0 && cropH*3/2 < size.Y {
		out = img.SubImage(image.Rect(0, 0, size.X, cropH*3/2))
	}
	f, err := os.Create(filepath.Join(dir, name+".png"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(f, out); err != nil {
		t.Fatal(err)
	}
}

func newShotApp(fb *fakeBackend) *App {
	cfg := config.Open("")
	cfg.Update(func(s *config.Settings) { s.Name = "Alex" })
	return New(Options{Backend: fb, Config: cfg, Devices: func(audio.Flow) ([]audio.DeviceInfo, error) { return nil, nil }})
}

type scenario struct {
	name string
	w, h int
	app  *App
	// view replaces app for scenarios that are not the main window.
	view layouter
	// crop cuts the picture to this many dp from the top (0 = whole).
	crop int
}

func (sc scenario) layouter() layouter {
	if sc.view != nil {
		return sc.view
	}
	return sc.app
}

func scenarios() []scenario {
	rooms := []client.Room{
		{HostKey: [32]byte{1}, Label: "Reza's room", LastJoined: time.Now().Add(-3 * time.Hour)},
		{HostKey: [32]byte{2}, Label: "علی's room", LastJoined: time.Now().Add(-5 * 24 * time.Hour)},
	}
	var out []scenario
	add := func(name string, w, h int, a *App) { out = append(out, scenario{name: name, w: w, h: h, app: a}) }

	a := newShotApp(&fakeBackend{rooms: rooms})
	a.home.join.SetText("SQ1-ABCDEFGHJKMNPQRSTVWXYZ0123456789")
	add("01-home", 420, 640, a)

	a = newShotApp(&fakeBackend{snap: engine.Snapshot{EndReason: client.ReasonDenied, EndText: engine.ReasonText(client.ReasonDenied),
		AudioError: "Microphone: access to the audio device was denied (check the Windows microphone privacy settings)"}})
	a.errMsg = "That invite code is not valid."
	add("02-home-errors", 420, 640, a)

	add("03-waiting", 420, 640, newShotApp(&fakeBackend{snap: engine.Snapshot{Phase: engine.PhaseWaiting, SafetyCode: "K3QD-8M2V"}}))

	host := &fakeBackend{snap: roomSnap()}
	host.snap.Host = hostView()
	a = newShotApp(host)
	add("04-room-host-request", 420, 640, a)

	a = newShotApp(quiet0())
	a.room.hostOpen = true
	add("05-host-panel", 420, 900, a)

	a = newShotApp(host)
	a.inviteUI.open = true
	add("06-invite-dialog", 420, 640, a)

	quiet := &fakeBackend{snap: roomSnap()}
	quiet.snap.Host = hostView()
	quiet.snap.Host.Pending = nil
	a = newShotApp(quiet)
	a.room.sheet.id = 3
	a.room.users[3] = &userRow{confirm: true, confirmUntil: time.Now().Add(time.Hour)}
	add("08-user-sheet-kick-confirm", 420, 640, a)

	g := roomSnap()
	g.Hosting, g.Host, g.Phase = false, nil, engine.PhaseReconnecting
	g.Muted = true
	g.Users[0].Host = false
	g.Users[1].Host = true
	g.Users[0].LinkKnown, g.Users[0].PingMs = true, 41 // loss figures not known yet
	g.AudioError = "Microphone: no audio device available"
	add("09-room-guest-reconnecting", 420, 640, newShotApp(&fakeBackend{snap: g}))

	circle := func(name string, host bool, mod func(*engine.Snapshot), inner, outer float64) {
		sn := roomSnap()
		if host {
			sn.Host = hostView()
			sn.Host.Pending = nil
		} else {
			sn.Hosting, sn.Users[0].Host, sn.Users[1].Host = false, false, true
			// a guest sees its own connection: ping, upload and download loss
			sn.Users[0].LinkKnown, sn.Users[0].PingMs = true, 23
			sn.Users[0].UpLossPct, sn.Users[0].DownLossPct = 0, 2
		}
		mod(&sn)
		ap := newShotApp(&fakeBackend{snap: sn})
		ap.pulse = pulse{inner: inner, outer: outer, last: time.Now()}
		add(name, 420, 640, ap)
	}
	circle("11-circle-quiet-host", true, func(s *engine.Snapshot) { s.MicLevelDB, s.Talking = -75, false }, 0, 0)
	circle("12-circle-mid-guest", false, func(s *engine.Snapshot) { s.MicLevelDB, s.Talking = -35, true }, 0.5, 0.38)
	circle("13-circle-loud-host", true, func(s *engine.Snapshot) { s.MicLevelDB, s.Talking = -11, true }, 1, 0.9)
	circle("14-circle-muted-guest", false, func(s *engine.Snapshot) { s.Muted, s.Users[0].Muted = true, true }, 0, 0)
	circle("15-circle-servermuted-host", true, func(s *engine.Snapshot) { s.Self.ServerMuted = true }, 0, 0)
	circle("16-circle-quiet-below-gate", false, func(s *engine.Snapshot) { s.MicLevelDB = -48 }, 0.2, 0.12)
	add("10-connecting", 340, 480, newShotApp(&fakeBackend{snap: engine.Snapshot{Phase: engine.PhaseConnecting}}))
	out = append(out, settingsScenarios()...)
	out = append(out, shareScenarios()...)
	out = append(out, musicScenarios()...)
	out = append(out, updateScenarios()...)
	out = append(out, roomScenarios()...)
	out = append(out, roomScreens()...)
	return append(out, relayScenarios()...)
}

// TestLayoutAllScreens lays out every screen without a GPU, to catch panics
// and constraint errors.
func TestLayoutAllScreens(t *testing.T) {
	for _, sc := range scenarios() {
		var ops op.Ops
		size := image.Pt(sc.w, sc.h)
		for i := 0; i < 2; i++ {
			ops.Reset()
			gtx := layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(size)}
			if d := sc.layouter().Layout(gtx); d.Size.X <= 0 || d.Size.Y <= 0 {
				t.Fatalf("%s: empty layout %v", sc.name, d.Size)
			}
		}
	}
}

// TestScreenshots renders the main screens to PNG files for visual review.
// Run with SQUADVOICE_SHOTS=<dir>.
func TestScreenshots(t *testing.T) {
	dir := os.Getenv("SQUADVOICE_SHOTS")
	if dir == "" {
		t.Skip("set SQUADVOICE_SHOTS=<dir> to render screenshots")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, sc := range scenarios() {
		shotCrop(t, dir, sc.name, sc.w, sc.h, sc.crop, sc.layouter())
	}
}

// quiet0 is a host backend with no pending join requests.
func quiet0() *fakeBackend {
	b := &fakeBackend{snap: roomSnap()}
	b.snap.Host = hostView()
	b.snap.Host.Pending = nil
	return b
}

// The documentation pictures use made-up people, apps and pictures only.

// docScene is a pleasant synthetic picture: a sky gradient, a sun and layered
// hills; hue shifts the palette.
func docScene(w, h int, hue float64) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	mix := func(a, b color.RGBA, t float64) color.RGBA {
		t = math.Max(0, math.Min(1, t))
		f := func(x, y uint8) uint8 { return uint8(float64(x)*(1-t) + float64(y)*t) }
		return color.RGBA{f(a.R, b.R), f(a.G, b.G), f(a.B, b.B), 255}
	}
	pal := [][2]color.RGBA{
		{{250, 170, 110, 255}, {70, 60, 150, 255}},
		{{140, 220, 230, 255}, {40, 80, 160, 255}},
		{{250, 200, 120, 255}, {190, 70, 110, 255}},
		{{170, 230, 180, 255}, {30, 110, 120, 255}},
	}
	p := pal[int(hue)%len(pal)]
	sx, sy, sr := float64(w)*(0.3+0.1*hue), float64(h)*0.42, float64(h)*0.13
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			fx, fy := float64(x)/float64(w), float64(y)/float64(h)
			c := mix(p[0], p[1], fy*1.1)
			if d := math.Hypot(float64(x)-sx, float64(y)-sy); d < sr {
				c = mix(c, color.RGBA{255, 244, 214, 255}, 0.95)
			} else if d < sr*1.6 {
				c = mix(c, color.RGBA{255, 244, 214, 255}, 0.25*(1-(d-sr)/(sr*0.6)))
			}
			for i, base := range []float64{0.62, 0.74, 0.86} {
				ridge := base + 0.05*math.Sin(fx*(5+float64(i)*2)+hue+float64(i)*1.7) + 0.02*math.Sin(fx*17+float64(i))
				if fy > ridge {
					c = mix(p[1], color.RGBA{14, 20, 40, 255}, 0.25+0.25*float64(i))
				}
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

// docThumb is a preview picture with a rounded "window" feel.
func docThumb(hue float64) *image.RGBA { return docScene(320, 180, hue) }

// docCoverImage is a synthetic album cover: gradient, a big disc and stripes.
func docCoverImage() *image.RGBA {
	const n = 96
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			t := float64(x+y) / (2 * n)
			c := color.RGBA{R: uint8(250 - 150*t), G: uint8(110 + 20*t), B: uint8(90 + 150*t), A: 255}
			dx, dy := float64(x)-60, float64(y)-38
			d := math.Hypot(dx, dy)
			switch {
			case d < 7:
				c = color.RGBA{255, 247, 222, 255}
			case d < 22:
				c = color.RGBA{255, 214, 120, 255}
			}
			if y > 62 && (y/6)%2 == 0 {
				c = color.RGBA{R: c.R / 2, G: c.G / 2, B: uint8(int(c.B)/2 + 40), A: 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func docCover() []byte {
	var b bytes.Buffer
	_ = jpeg.Encode(&b, docCoverImage(), &jpeg.Options{Quality: 88})
	return b.Bytes()
}

// docRoom is a friendly room: five people besides you, one of them sharing.
func docRoom(host bool) engine.Snapshot {
	sn := shareRoom(host)
	names := []string{"Alex", "Sara", "Nima", "Mehdi", "Parisa", "Dara"}
	for i := range sn.Users {
		sn.Users[i].Name = names[i]
		sn.Users[i].LossPct = 0
		sn.Users[i].PingMs = 22 + 9*i
		if sn.Users[i].Self {
			sn.Users[i].PingMs = 0
		}
	}
	sn.Users[0].Speaking = false
	sn.Users[4].Muted, sn.Users[4].Deafened = true, false
	sn.Users[5].Muted, sn.Users[5].Deafened = false, false
	sn.Users[5].ServerMuted, sn.Users[5].LocalMuted = false, false
	sn.Users[3].Muted = false
	sn.Users[3].Speaking = false
	sn.Users[2].Sharing = true
	sn.MicLevelDB, sn.Talking = -35, true
	return sn
}

func docHostView() *engine.HostView {
	h := hostView()
	h.Members = []server.MemberInfo{{Key: [32]byte{9}, Name: "Mehdi", Fingerprint: "11AA-22BB", Online: true},
		{Key: [32]byte{3}, Name: "Nima", Fingerprint: "33CC-44DD"}}
	h.Pending = []server.PendingInfo{{ID: 7, Name: "Dara", SafetyCode: "K3QD-8M2V", Fingerprint: "A1B2-C3D4-E5F6"}}
	return h
}

func docMusic(m *engine.MusicView) {
	m.Title, m.Artist, m.Art, m.ArtVersion = "Golden Hour Drive", "Neon Harbor", docCover(), 7
}

func docApps() []engine.MusicApp {
	return []engine.MusicApp{
		{PID: 4242, Exe: "Spotify.exe", Name: "Spotify", Active: true},
		{PID: 5150, Exe: "chrome.exe", Name: "Google Chrome", Active: true},
		{PID: 6001, Exe: "vlc.exe", Name: "VLC media player"},
		{PID: 6002, Exe: "foobar2000.exe", Name: "foobar2000"},
	}
}

func docIcons() map[uint32]*image.RGBA {
	m := fakeAppIcons()
	m[6002] = synthIcon(color.RGBA{R: 0x4a, G: 0x6c, B: 0xe8, A: 255})
	return m
}

func docSources() []engine.ShareSource {
	return []engine.ShareSource{
		{ID: "win:1", Window: true, Name: "Rocket League (64-bit, DX11)", Exe: "RocketLeague.exe", W: 1920, H: 1080},
		{ID: "win:2", Window: true, Name: "Trip plan - Notepad", Exe: "notepad.exe", W: 1280, H: 720},
		{ID: "win:3", Window: true, Name: "game-voice-chat - Visual Studio Code", Exe: "Code.exe", W: 1600, H: 900},
		{ID: "win:4", Window: true, Name: "Telegram", Exe: "Telegram.exe", W: 1280, H: 720},
		{ID: "win:5", Window: true, Name: "Discord", Exe: "Discord.exe", W: 1280, H: 720},
		{ID: "mon:1", Name: "Screen 1 (main), 1920x1080", Primary: true, W: 1920, H: 1080},
	}
}

func docThumbs() map[string]*thumb {
	t := map[string]*thumb{}
	for i, s := range docSources() {
		t[s.ID] = &thumb{img: docThumb(float64(i))}
	}
	return t
}

// docApp builds a room app over a fake backend with the documentation sources
// and music apps.
func docApp(sn engine.Snapshot) *App {
	fb := &fakeBackend{snap: sn, sources: docSources()}
	fb.music.apps, fb.music.icons = docApps(), docIcons()
	return newShotApp(fb)
}

// docSettings is the settings screen in a room with some of everything used.
func docSettings(tab settingsPage, host bool) *App {
	sn := docRoom(host)
	sn.Music = engine.MusicView{Supported: true, MayPlay: true, CaptureOK: true, Percent: 100}
	d := dataFor(host, true)
	d.MusicUpKbps, d.MusicDownKbps, d.MusicUpBytes, d.MusicDownBytes = 97, 96, 11_800_000, 11_500_000
	d.UpKbps += d.MusicUpKbps
	d.DownKbps += d.MusicDownKbps
	d.UpBytes += d.MusicUpBytes
	d.DownBytes += d.MusicDownBytes
	d.VoiceUpKbps, d.VoiceDownKbps = 51.2, 102.4
	sn.Data = d
	if host {
		sn.Host.MusicPolicy, sn.Host.SharePolicy, sn.Host.ShareUploadLimitKbps = config.PolicyHost, config.PolicyEveryone, 6000
	}
	a := newShotApp(&fakeBackend{snap: sn})
	a.devCap = []audio.DeviceInfo{{ID: "a", Name: "Microphone (Realtek Audio)", IsDefault: true}, {ID: "b", Name: "Headset Mic (USB)"}}
	a.devRen = a.devCap
	a.settings.open, a.settings.page = true, tab
	return a
}

// TestDocScreenshots renders the pictures used in the documentation. Run with
// SQUADVOICE_DOC_IMAGES=docs/images (an absolute path is safest).
func TestDocScreenshots(t *testing.T) {
	dir := os.Getenv("SQUADVOICE_DOC_IMAGES")
	if dir == "" {
		t.Skip("set SQUADVOICE_DOC_IMAGES=<dir> to render the documentation images")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Home: the rooms of a relay, this PC and a friend's room.
	hb := &fakeBackend{rooms: []client.Room{
		{HostKey: [32]byte{1}, Label: "Mehdi's room", LastJoined: time.Now().Add(-3 * time.Hour)},
	}}
	hb.relays = []engine.RelayView{{ID: "r1", Label: "Home relay"}}
	hb.relayViews = map[string][]engine.RoomView{"r1": threeRooms()}
	hb.relayViews["r1"][2].Waiting = 1
	home := newShotApp(hb)
	home.cfg.Update(func(s *config.Settings) { s.HostOn, s.HostRoom = "r1", hexID(gamesID) })
	shotCrop(t, dir, "home", 420, 700, 0, home)

	// Room: speakers, one sharing, music playing.
	sn := docRoom(false)
	sn.Music = engine.MusicView{Supported: true, MayPlay: true, CaptureOK: true, Percent: 100}
	listening(&sn.Music)
	docMusic(&sn.Music)
	sn.Users[1].Host, sn.Users[0].Host = true, false
	shotCrop(t, dir, "room", 420, 760, 0, docApp(sn))

	// A person's sheet.
	us := docRoom(false)
	us.Users[1].Host, us.Users[0].Host = true, false
	us.Users[2].VolumePct, us.Users[2].PingMs = 140, 47
	ua := docApp(us)
	ua.room.sheet.id = int(us.Users[2].ID)
	shotCrop(t, dir, "user-sheet", 420, 640, 0, ua)

	// Host panel.
	hs := docRoom(true)
	hs.Host = docHostView()
	hs.Host.Pending = nil
	ha := newShotApp(&fakeBackend{snap: hs})
	ha.room.hostOpen = true
	shotCrop(t, dir, "host", 420, 900, 0, ha)

	shotCrop(t, dir, "waiting", 420, 640, 0, newShotApp(&fakeBackend{snap: engine.Snapshot{Phase: engine.PhaseWaiting, SafetyCode: "K3QD-8M2V"}}))

	shotCrop(t, dir, "settings", 420, 700, 0, docSettings(pageHome, false))

	// Share picker: Windows tab with a card selected.
	pa := docApp(docRoom(false))
	pa.share.sheet, pa.share.tab = sheetPicker, 0
	pa.share.sources, pa.share.loaded, pa.share.sel = docSources(), true, "win:1"
	pa.share.thumbs = docThumbs()
	shotCrop(t, dir, "share-picker", 420, 700, 0, pa)

	// Viewer: live, bar visible, sound on.
	fb := &fakeBackend{snap: docRoom(false), frame: docScene(1280, 720, 0), vgen: 1,
		vstats: share.ViewerStats{State: share.ViewerLive, W: 1280, H: 720, FPS: 30, Kbps: 2480},
		audio:  engine.ShareAudioView{Present: true, Percent: 100, Playing: true}}
	v := newViewerWin(newShotApp(fb), 4, "Mehdi")
	v.hide = autoHide{}
	v.hide.touch(time.Now().Add(time.Hour))
	v.vol.Value = 0.5
	shotCrop(t, dir, "viewer", 800, 450, 0, v)

	// Music: the strip above the voice bar, with the volume row open.
	ms := docRoom(false)
	ms.Music = engine.MusicView{Supported: true, MayPlay: true, CaptureOK: true, Percent: 100}
	listening(&ms.Music)
	docMusic(&ms.Music)
	ma := docApp(ms)
	ma.music.strip.expanded = true
	shotCrop(t, dir, "music", 420, 640, 0, ma)

	// Music picker.
	mn := docRoom(false)
	mn.Music = engine.MusicView{Supported: true, MayPlay: true, CaptureOK: true, Percent: 100}
	mp := docApp(mn)
	mp.share.sheet = sheetMusic
	mp.music.apps, mp.music.loaded, mp.music.sel, mp.music.icons = docApps(), true, 4242, docIcons()
	shotCrop(t, dir, "music-picker", 420, 640, 0, mp)

	docRelayShots(t, dir)

	shotCrop(t, dir, "settings-microphone", 420, 760, 0, docSettings(pageMic, false))
	shotCrop(t, dir, "settings-music", 420, 230, 0, docSettings(pageMusic, false))
}
