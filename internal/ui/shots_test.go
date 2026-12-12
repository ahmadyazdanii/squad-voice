package ui

import (
	"errors"
	"fmt"
	"image"
	"image/png"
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

	// Picker previews by source id; a missing one fails.
	thumbs, icons map[string]*image.RGBA

	music musicFake

	// Share sound of the watched sharers.
	audio   engine.ShareAudioView
	volSet  []int
	muteSet []bool
}

func (f *fakeBackend) Snapshot() engine.Snapshot                       { return f.snap }
func (f *fakeBackend) Activity() uint64                                { return 0 }
func (f *fakeBackend) SetMeterDetail(on bool)                          { f.detail = on }
func (f *fakeBackend) Changes() <-chan struct{}                        { return nil }
func (f *fakeBackend) Rooms() []client.Room                            { return f.rooms }
func (f *fakeBackend) Host() error                                     { return nil }
func (f *fakeBackend) Join(string) error                               { return nil }
func (f *fakeBackend) JoinRoom(string) error                           { return nil }
func (f *fakeBackend) RemoveRoom(string)                               {}
func (f *fakeBackend) Leave()                                          {}
func (f *fakeBackend) DismissEnded()                                   {}
func (f *fakeBackend) SetMuted(bool)                                   {}
func (f *fakeBackend) SetDeafened(bool)                                {}
func (f *fakeBackend) SetMicTest(bool)                                 {}
func (f *fakeBackend) SetUserVolume(uint8, int)                        {}
func (f *fakeBackend) SetUserMuted(uint8, bool)                        {}
func (f *fakeBackend) CreateInvite(time.Duration, int) (string, error) { return "SQ1-X", nil }
func (f *fakeBackend) InviteCode([8]byte) (string, bool)               { return "SQ1-X", true }
func (f *fakeBackend) RevokeInvite([8]byte)                            {}
func (f *fakeBackend) SetLocked(bool)                                  {}
func (f *fakeBackend) Allow(uint32, bool) error                        { return nil }
func (f *fakeBackend) Deny(uint32) error                               { return nil }
func (f *fakeBackend) Kick(uint8) error                                { return nil }
func (f *fakeBackend) SetServerMuted(uint8, bool) error                { return nil }
func (f *fakeBackend) RemoveMember([32]byte) error                     { return nil }
func (f *fakeBackend) ApplyConfig()                                    {}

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
func (f *fakeBackend) StopUserShare(uint8) error         { return nil }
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
		Network: server.NetworkStatus{UPnP: server.UPnPFailed, UPnPError: "no gateway",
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
	if err := png.Encode(f, out); err != nil {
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
	a.room.tab = 1
	add("05-host-panel", 420, 900, a)

	a = newShotApp(host)
	a.inviteUI.open = true
	add("06-invite-dialog", 420, 640, a)

	quiet := &fakeBackend{snap: roomSnap()}
	quiet.snap.Host = hostView()
	quiet.snap.Host.Pending = nil
	a = newShotApp(quiet)
	a.room.expanded = 3
	a.room.users[3] = &userRow{confirm: true, confirmUntil: time.Now().Add(time.Hour)}
	add("08-user-expanded", 420, 640, a)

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
	return append(out, musicScenarios()...)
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
	by := map[string]scenario{}
	for _, sc := range scenarios() {
		by[sc.name] = sc
	}
	pick := func(src, dst string, crop int) {
		sc, ok := by[src]
		if !ok {
			t.Fatalf("no scenario %q", src)
		}
		shotCrop(t, dir, dst, sc.w, sc.h, crop, sc.app)
	}
	home := newShotApp(&fakeBackend{rooms: by["01-home"].app.be.(*fakeBackend).rooms})
	shotCrop(t, dir, "home", 420, 640, 0, home)
	pick("12-circle-mid-guest", "room", 0)
	pick("05-host-panel", "host", 0)
	pick("03-waiting", "waiting", 0)

	shotCrop(t, dir, "settings", 420, 640, 0, settingsApp(tabGeneral, func(s *engine.Snapshot) { *s = roomSnap() }, nil))
}
