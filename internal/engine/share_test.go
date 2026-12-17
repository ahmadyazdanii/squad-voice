package engine

import (
	"math/rand"
	"net"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/config"
	"squadvoice/internal/hotkey"
	"squadvoice/internal/screen"
	"squadvoice/internal/server"
	"squadvoice/internal/share"
	"squadvoice/internal/vcodec"
)

// requireVideo skips the test when Media Foundation has no H.264 encoder or
// decoder (a CI runner without them).
func requireVideo(t *testing.T) {
	t.Helper()
	enc, err := vcodec.NewEncoder(vcodec.EncoderConfig{Width: 320, Height: 180, FPS: 30, Bitrate: 500_000})
	if err != nil {
		t.Skipf("no H.264 encoder: %v", err)
	}
	enc.Close()
	dec, err := vcodec.NewDecoder()
	if err != nil {
		t.Skipf("no H.264 decoder: %v", err)
	}
	dec.Close()
}

const testW, testH = 640, 360

func synthBackend() (*share.SyntheticBackend, *atomic.Pointer[share.SyntheticSource]) {
	var last atomic.Pointer[share.SyntheticSource]
	return &share.SyntheticBackend{
		Infos: []share.SourceInfo{{ID: "s1", Kind: share.KindScreen, Name: "Test pattern", W: testW, H: testH}},
		Hook:  func(s *share.SyntheticSource) { last.Store(s) },
	}, &last
}

func withBackend(b share.Backend) func(*Options) {
	return func(o *Options) { o.ShareBackend = b }
}

// newShareNode is a node whose share backend is the synthetic source.
func newShareNode(t *testing.T, name string, tweak func(*config.Settings), opts ...func(*Options)) *node {
	t.Helper()
	b, _ := synthBackend()
	opts = append([]func(*Options){withBackend(b)}, opts...)
	return newNodeAt(t, name, t.TempDir(), false, tweak, false, opts...)
}

func (n *node) sharerOf() *share.Sharer { return n.e.sh.cur.Load() }

func (n *node) uid(name string) uint8 {
	n.t.Helper()
	// The roster arrives asynchronously after join; wait for it.
	var u UserView
	waitFor(n.t, "user "+name, func() bool {
		var ok bool
		u, ok = n.userByName(name)
		return ok
	})
	return u.ID
}

func waitCaps(t *testing.T, n *node) {
	t.Helper()
	waitFor(t, "share permission", func() bool {
		c := n.e.Snapshot().ShareCaps
		return c.Supported && c.MayShare
	})
}

func TestShareEndToEnd(t *testing.T) {
	requireVideo(t)
	start := time.Now()
	alice := newShareNode(t, "Alice", nil) // host, watches
	bob := newShareNode(t, "Bob", nil)     // shares
	room(t, alice, bob)
	waitCaps(t, bob)
	if bob.e.Snapshot().MyShare.Active {
		t.Fatal("share active before start")
	}

	srcs, err := bob.e.ShareSources()
	if err != nil || len(srcs) != 1 || srcs[0].ID != "s1" || srcs[0].W != testW {
		t.Fatalf("sources: %+v %v", srcs, err)
	}
	if err := bob.e.StartShare("nope", "auto", true); err != ErrShareSource {
		t.Fatalf("unknown source: %v", err)
	}
	if err := bob.e.StartShare("s1", "auto", true); err != nil {
		t.Fatal(err)
	}
	if err := bob.e.StartShare("s1", "auto", true); err != ErrAlreadySharing {
		t.Fatalf("second start: %v", err)
	}
	bobID := alice.uid("Bob")
	waitFor(t, "Bob shows as sharing", func() bool { u, _ := alice.userByName("Bob"); return u.Sharing && !u.SharePaused })

	// Nothing is decoded until the user chooses to watch.
	if img, st, gen := alice.e.VideoFrame(bobID); img != nil || gen != 0 || st.State != share.ViewerEnded {
		t.Fatalf("frame without viewer: %v %+v %d", img != nil, st, gen)
	}
	if err := alice.e.Watch(bobID, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "first picture", func() bool { img, _, _ := alice.e.VideoFrame(bobID); return img != nil })
	img, st, gen := alice.e.VideoFrame(bobID)
	if b := img.Bounds(); b.Dx() != testW || b.Dy() != testH {
		t.Fatalf("picture %v, want %dx%d", b, testW, testH)
	}
	if st.W != testW || st.H != testH {
		t.Fatalf("stats size %dx%d", st.W, st.H)
	}
	waitFor(t, "live", func() bool { _, st, _ := alice.e.VideoFrame(bobID); return st.State == share.ViewerLive && st.FPS > 5 })
	if !hasContrast(img.Pix) {
		t.Fatal("picture is flat")
	}
	waitFor(t, "newer generation", func() bool { _, _, g := alice.e.VideoFrame(bobID); return g > gen })

	// Roster flags and snapshot fields on both sides.
	waitFor(t, "Bob sees Alice watching", func() bool { u, _ := bob.userByName("Alice"); return u.Watching })
	waitFor(t, "Alice sees Bob viewing and sharing", func() bool { u, _ := alice.userByName("Bob"); return u.Viewing && u.Sharing })
	waitFor(t, "MyShare filled", func() bool {
		m := bob.e.Snapshot().MyShare
		return m.Active && m.Viewers == 1 && m.Kbps > 0 && m.W == testW && m.H == testH && m.FPS > 0
	})
	m := bob.e.Snapshot().MyShare
	if m.Kind != screen.KindMonitor {
		t.Fatalf("MyShare.Kind = %v, want the monitor of the synthetic screen source", m.Kind)
	}
	if m.SourceName != "Test pattern" || m.Encoder == "" || m.Quality != "auto" || m.Paused || m.EndReason != "" {
		t.Fatalf("MyShare %+v", m)
	}
	// The session's own video counters include loopback (everyone here is on
	// this machine); the meter-based Data figures do not, see
	// TestHostRelayVideoAccounting.
	waitFor(t, "video bytes counted", func() bool {
		_, down := alice.e.sess.VideoBytes()
		up, _ := bob.e.sess.VideoBytes()
		return down > 10_000 && up > 10_000
	})
	if _, down := bob.e.sess.VideoBytes(); down != 0 {
		t.Fatalf("sharer received video: %d", down)
	}
	if d := bob.e.Snapshot().Data; d.VideoUpBytes != 0 || d.VideoDownBytes != 0 {
		t.Fatalf("loopback video was counted as network use: %+v", d)
	}

	// The viewer size bounds the picture.
	alice.e.SetViewerSize(bobID, 320, 240)
	waitFor(t, "scaled picture", func() bool {
		img, _, _ := alice.e.VideoFrame(bobID)
		return img != nil && img.Bounds().Dx() == 320 && img.Bounds().Dy() == 180
	})

	// Pause: no more video, viewers see it; resuming brings video back.
	bob.e.SetSharePaused(true)
	waitFor(t, "paused flag", func() bool { u, _ := alice.userByName("Bob"); return u.SharePaused })
	waitFor(t, "viewer paused", func() bool { _, st, _ := alice.e.VideoFrame(bobID); return st.State == share.ViewerPaused })
	if !bob.e.Snapshot().MyShare.Paused {
		t.Fatal("MyShare.Paused")
	}
	time.Sleep(200 * time.Millisecond) // in-flight packets
	up0, _ := bob.e.sess.VideoBytes()
	time.Sleep(700 * time.Millisecond)
	up1, _ := bob.e.sess.VideoBytes()
	if grew := up1 - up0; grew > 0 {
		t.Fatalf("paused share sent %d video bytes", grew)
	}
	bob.e.SetSharePaused(false)
	waitFor(t, "video again", func() bool {
		u, _ := alice.userByName("Bob")
		_, st, _ := alice.e.VideoFrame(bobID)
		return !u.SharePaused && st.State == share.ViewerLive
	})

	// Stop clears the flags everywhere.
	bob.e.StopShare()
	if bob.e.Snapshot().MyShare.Active || bob.e.IsSharing() {
		t.Fatal("still sharing after StopShare")
	}
	waitFor(t, "Bob no longer sharing", func() bool { u, _ := alice.userByName("Bob"); return !u.Sharing })
	waitFor(t, "viewer ended", func() bool { _, st, _ := alice.e.VideoFrame(bobID); return st.State == share.ViewerEnded })
	if err := alice.e.Watch(bobID, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "Alice stopped watching", func() bool { u, _ := bob.userByName("Alice"); return !u.Watching })
	if u, _ := alice.userByName("Bob"); u.Viewing {
		t.Fatal("still viewing")
	}
	t.Logf("end-to-end share test took %v", time.Since(start).Round(time.Millisecond))
}

func hasContrast(rgba []byte) bool {
	lo, hi := byte(255), byte(0)
	for i := 0; i < len(rgba); i += 4 * 97 {
		lo, hi = min(lo, rgba[i]), max(hi, rgba[i])
	}
	return hi-lo > 40
}

// lossy returns a drop function with the given probability (and a switch that
// drops everything).
type lossy struct {
	mu   sync.Mutex
	rng  *rand.Rand
	p    float64
	all  atomic.Bool
	seen atomic.Int64
	lost atomic.Int64
}

func newLossy(p float64) *lossy { return &lossy{rng: rand.New(rand.NewSource(7)), p: p} }

func (l *lossy) drop() bool {
	l.seen.Add(1)
	if l.all.Load() {
		l.lost.Add(1)
		return true
	}
	l.mu.Lock()
	d := l.rng.Float64() < l.p
	l.mu.Unlock()
	if d {
		l.lost.Add(1)
	}
	return d
}

func TestShareRepairsLossAndRecoversFromBreak(t *testing.T) {
	requireVideo(t)
	in := newLossy(0.05)
	alice := newShareNode(t, "Alice", nil, func(o *Options) { o.VideoDropIn = in.drop })
	bob := newShareNode(t, "Bob", nil)
	room(t, bob, alice) // Bob hosts and shares; Alice joins and watches with loss on her receive path
	waitCaps(t, bob)
	if err := bob.e.StartShare("s1", "auto", true); err != nil {
		t.Fatal(err)
	}
	bobID := alice.uid("Bob")
	if err := alice.e.Watch(bobID, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "first picture", func() bool { img, _, _ := alice.e.VideoFrame(bobID); return img != nil })

	// 5% loss for a few seconds: frames keep flowing and NACKs repaired packets.
	_, s0, _ := alice.e.VideoFrame(bobID)
	time.Sleep(3 * time.Second)
	_, s1, _ := alice.e.VideoFrame(bobID)
	got := s1.Frames - s0.Frames
	if got < 45 { // 3 s at 30 fps is 90; the loss tolerance is generous
		t.Fatalf("only %d frames in 3 s with 5%% loss (stats %+v)", got, s1)
	}
	if s1.Repaired == 0 {
		t.Fatalf("no packet was repaired although %d of %d were dropped", in.lost.Load(), in.seen.Load())
	}
	if s1.State != share.ViewerLive {
		t.Fatalf("state %v with loss %d%%", s1.State, s1.LossPct)
	}
	t.Logf("5%% loss: %d frames in 3 s, repaired %d, lost %d, dropped %d/%d packets, loss before repair %d%%",
		got, s1.Repaired, s1.PacketsLost, in.lost.Load(), in.seen.Load(), s1.LossPct)

	// A forced break (every packet dropped for a while) cannot be repaired: the
	// viewer must ask for a keyframe and pictures must resume.
	sh := bob.sharerOf()
	k0, req0 := sh.Stats().Keyframes, s1.KeyframeRequests
	frames0 := s1.Frames
	in.all.Store(true)
	time.Sleep(600 * time.Millisecond)
	in.all.Store(false)
	waitFor(t, "recovery after the break", func() bool {
		_, st, _ := alice.e.VideoFrame(bobID)
		return st.Frames > frames0+10 && st.KeyframeRequests > req0 && sh.Stats().Keyframes > k0
	})
	_, s2, _ := alice.e.VideoFrame(bobID)
	t.Logf("break: keyframe requests %d -> %d, keyframes sent %d -> %d", req0, s2.KeyframeRequests, k0, sh.Stats().Keyframes)
}

func TestShareSendPathLossIsRepairedByUplinkNacks(t *testing.T) {
	requireVideo(t)
	out := newLossy(0.05)
	alice := newShareNode(t, "Alice", nil)
	bob := newShareNode(t, "Bob", nil, func(o *Options) { o.VideoDropOut = out.drop })
	room(t, alice, bob)
	waitCaps(t, bob)
	if err := bob.e.StartShare("s1", "auto", true); err != nil {
		t.Fatal(err)
	}
	bobID := alice.uid("Bob")
	if err := alice.e.Watch(bobID, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "first picture", func() bool { img, _, _ := alice.e.VideoFrame(bobID); return img != nil })
	_, s0, _ := alice.e.VideoFrame(bobID)
	time.Sleep(3 * time.Second)
	_, s1, _ := alice.e.VideoFrame(bobID)
	if got := s1.Frames - s0.Frames; got < 45 {
		t.Fatalf("only %d frames in 3 s with 5%% send loss (%+v)", got, s1)
	}
	if out.lost.Load() == 0 {
		t.Fatal("nothing dropped")
	}
	t.Logf("send loss: %d of %d dropped, %d frames in 3 s, viewer loss %d%%", out.lost.Load(), out.seen.Load(), s1.Frames-s0.Frames, s1.LossPct)
}

func TestSharePolicyAndHostStop(t *testing.T) {
	requireVideo(t)
	alice := newShareNode(t, "Alice", nil)
	bob := newShareNode(t, "Bob", nil)
	room(t, alice, bob)
	waitCaps(t, bob)
	if h := alice.e.Snapshot().Host; h.SharePolicy != config.PolicyEveryone || h.ShareUploadLimitKbps != 0 {
		t.Fatalf("host view %+v", h)
	}

	alice.e.SetSharePolicy(config.PolicyNobody)
	waitFor(t, "Bob may not share", func() bool { return !bob.e.Snapshot().ShareCaps.MayShare })
	c := bob.e.Snapshot().ShareCaps
	if !c.Supported || c.Reason == "" {
		t.Fatalf("caps %+v", c)
	}
	err := bob.e.StartShare("s1", "auto", true)
	if err == nil || !strings.Contains(err.Error(), "host") {
		t.Fatalf("StartShare under policy nobody: %v", err)
	}
	if alice.cfg.Get().SharePolicy != config.PolicyNobody {
		t.Fatal("policy not saved")
	}

	// Policy everyone again; the share runs; policy nobody ends it with a reason.
	alice.e.SetSharePolicy(config.PolicyEveryone)
	waitFor(t, "Bob may share", func() bool { return bob.e.Snapshot().ShareCaps.MayShare })
	if err := bob.e.StartShare("s1", "low", false); err != nil {
		t.Fatal(err)
	}
	if q := bob.e.Snapshot().MyShare.Quality; q != "low" {
		t.Fatalf("quality %q", q)
	}
	waitFor(t, "sharing", func() bool { u, _ := alice.userByName("Bob"); return u.Sharing })
	alice.e.SetSharePolicy(config.PolicyNobody)
	waitFor(t, "share ended by policy", func() bool {
		m := bob.e.Snapshot().MyShare
		return !m.Active && strings.Contains(m.EndReason, "host")
	})
	if bob.e.IsSharing() {
		t.Fatal("sharer still registered")
	}
	waitFor(t, "roster cleared", func() bool { u, _ := alice.userByName("Bob"); return !u.Sharing })
	bob.e.DismissShareEnd()
	if bob.e.Snapshot().MyShare.EndReason != "" {
		t.Fatal("end reason not dismissed")
	}

	// Host stops a share.
	alice.e.SetSharePolicy(config.PolicyEveryone)
	waitFor(t, "Bob may share again", func() bool { return bob.e.Snapshot().ShareCaps.MayShare })
	if err := bob.e.StartShare("s1", "auto", true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "sharing", func() bool { u, _ := alice.userByName("Bob"); return u.Sharing })
	if err := alice.e.StopUserShare(bob.uid2(alice)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "Bob sees why", func() bool {
		m := bob.e.Snapshot().MyShare
		return !m.Active && strings.Contains(m.EndReason, "host stopped")
	})
	// Not sticky: Bob's client told the server it stopped, so he may start again.
	if err := bob.e.StartShare("s1", "auto", true); err != nil {
		t.Fatalf("start after a host stop: %v", err)
	}
	bob.e.StopShare()

	// A guest cannot manage shares.
	if err := bob.e.StopUserShare(1); err != ErrNotHosting {
		t.Fatalf("guest StopUserShare: %v", err)
	}
	// The upload limit is clamped and applied live.
	alice.e.SetShareUploadLimit(6000)
	if h := alice.e.Snapshot().Host; h.ShareUploadLimitKbps != 6000 {
		t.Fatalf("limit %d", h.ShareUploadLimitKbps)
	}
	alice.e.SetShareUploadLimit(1234)
	if h := alice.e.Snapshot().Host; h.ShareUploadLimitKbps != 0 {
		t.Fatalf("limit not clamped: %d", h.ShareUploadLimitKbps)
	}
}

// uid2 returns n's ID as the host h sees it.
func (n *node) uid2(h *node) uint8 { return h.uid(n.e.Snapshot().Self.Name) }

func TestShareHostAppliesConfigOnStart(t *testing.T) {
	alice := newShareNode(t, "Alice", func(s *config.Settings) {
		s.SharePolicy, s.ShareUploadLimitKbps = config.PolicyHost, 10000
	})
	bob := newShareNode(t, "Bob", nil)
	room(t, alice, bob)
	h := alice.e.Snapshot().Host
	if h.SharePolicy != config.PolicyHost || h.ShareUploadLimitKbps != 10000 {
		t.Fatalf("host view %+v", h)
	}
	waitFor(t, "Bob caps", func() bool { return bob.e.Snapshot().ShareCaps.Supported })
	waitFor(t, "Bob denied (host only)", func() bool { return !bob.e.Snapshot().ShareCaps.MayShare })
	// The host itself may share under "host".
	waitCaps(t, alice)
	// Settings changed through the config store and ApplyConfig reach the server too.
	alice.cfg.Update(func(s *config.Settings) { s.SharePolicy = config.PolicyEveryone })
	alice.e.ApplyConfig()
	waitFor(t, "Bob allowed", func() bool { return bob.e.Snapshot().ShareCaps.MayShare })
}

func TestNoShareOutsideRoomAndUnsupportedText(t *testing.T) {
	n := newShareNode(t, "Solo", nil)
	if err := n.e.StartShare("s1", "auto", true); err != ErrNotInRoom {
		t.Fatalf("outside a room: %v", err)
	}
	if err := n.e.Watch(3, true); err != ErrNotInRoom {
		t.Fatalf("watch outside a room: %v", err)
	}
	if c := n.e.Snapshot().ShareCaps; c.Supported || c.MayShare {
		t.Fatalf("caps outside a room: %+v", c)
	}
	n.e.SetSharePaused(true) // no-ops without a share
	n.e.StopShare()
}

func TestShareHotkeyTogglesAndRequestsPicker(t *testing.T) {
	requireVideo(t)
	var down atomic.Bool
	const vk = 0x75
	opt := func(o *Options) {
		o.KeyState = func(k uint8) bool { return k == vk && down.Load() }
	}
	alice := newShareNode(t, "Alice", func(s *config.Settings) { s.Hotkeys.Share = hotkey.Binding{Key: vk} }, opt)
	bob := newShareNode(t, "Bob", nil)
	room(t, alice, bob)
	waitCaps(t, alice)
	press := func() {
		down.Store(true)
		time.Sleep(60 * time.Millisecond)
		down.Store(false)
		time.Sleep(60 * time.Millisecond)
	}
	// Nothing chosen yet: the UI is asked to open the picker.
	before := alice.e.Snapshot().SharePickerRequests
	press()
	waitFor(t, "picker request", func() bool { return alice.e.Snapshot().SharePickerRequests == before+1 })
	if alice.e.IsSharing() {
		t.Fatal("hotkey started a share without a chosen source")
	}
	// After a share of this run, the hotkey stops it and starts the same again.
	if err := alice.e.StartShare("s1", "auto", true); err != nil {
		t.Fatal(err)
	}
	press()
	waitFor(t, "hotkey stops", func() bool { return !alice.e.IsSharing() })
	if alice.e.Snapshot().MyShare.EndReason != "" {
		t.Fatalf("a stop by the user is not an end reason: %q", alice.e.Snapshot().MyShare.EndReason)
	}
	press()
	waitFor(t, "hotkey restarts the last source", func() bool { return alice.e.Snapshot().MyShare.Active })
	if got := alice.e.Snapshot().SharePickerRequests; got != before+1 {
		t.Fatalf("picker requested again: %d", got)
	}
	alice.e.StopShare()
}

func TestVoiceKeepsFlowingWhileVideoRuns(t *testing.T) {
	requireVideo(t)
	alice := newShareNode(t, "Alice", nil) // host: talks and shares
	bob := newShareNode(t, "Bob", nil)     // listens and watches
	room(t, alice, bob)
	waitFor(t, "audio", func() bool { return alice.fac.c() != nil && bob.fac.r() != nil })
	waitCaps(t, alice)
	alice.fac.c().setAmp(0.3)
	waitFor(t, "Bob hears Alice", func() bool { return bob.sizeCount() > 20 })

	aliceID := bob.uid("Alice")
	if err := alice.e.StartShare("s1", "high", true); err != nil {
		t.Fatal(err)
	}
	if err := bob.e.Watch(aliceID, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "video flowing", func() bool { _, st, _ := bob.e.VideoFrame(aliceID); return st.State == share.ViewerLive })

	gaps := func(d time.Duration) (n int, maxGap time.Duration) {
		bob.tapMu.Lock()
		from := len(bob.pkts)
		bob.tapMu.Unlock()
		time.Sleep(d)
		bob.tapMu.Lock()
		defer bob.tapMu.Unlock()
		var prev time.Time
		for _, p := range bob.pkts[from:] {
			if !prev.IsZero() {
				maxGap = max(maxGap, p.at.Sub(prev))
			}
			prev = p.at
			n++
		}
		return n, maxGap
	}
	n, gap := gaps(4 * time.Second)
	_, st, _ := bob.e.VideoFrame(aliceID)
	t.Logf("voice during video: %d packets in 4 s (50/s expected), longest gap %v; video %d kbps, %.0f fps",
		n, gap.Round(time.Millisecond), st.Kbps, st.FPS)
	if n < 4*50*9/10 {
		t.Fatalf("voice packets %d in 4 s", n)
	}
	if gap > 120*time.Millisecond {
		t.Fatalf("voice stalled for %v while video ran", gap)
	}
	if st.Kbps < 100 {
		t.Fatalf("video too thin to prove anything: %d kbps", st.Kbps)
	}
}

func TestShareLeaveStopsEverything(t *testing.T) {
	requireVideo(t)
	runtime.GC()
	time.Sleep(200 * time.Millisecond)
	base := runtime.NumGoroutine()
	func() {
		alice := newShareNode(t, "Alice", nil)
		bob := newShareNode(t, "Bob", nil)
		room(t, alice, bob)
		waitCaps(t, bob)
		waitCaps(t, alice)
		if err := bob.e.StartShare("s1", "auto", true); err != nil {
			t.Fatal(err)
		}
		if err := alice.e.StartShare("s1", "auto", true); err != nil {
			t.Fatal(err)
		}
		a, b := alice.uid("Bob"), bob.uid("Alice")
		if err := alice.e.Watch(a, true); err != nil {
			t.Fatal(err)
		}
		if err := bob.e.Watch(b, true); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "pictures both ways", func() bool {
			i1, _, _ := alice.e.VideoFrame(a)
			i2, _, _ := bob.e.VideoFrame(b)
			return i1 != nil && i2 != nil
		})
		bob.e.Leave()
		if bob.e.IsSharing() {
			t.Fatal("Bob still sharing after Leave")
		}
		if img, _, _ := bob.e.VideoFrame(b); img != nil {
			t.Fatal("viewer survived Leave")
		}
		alice.e.Leave()
		alice.e.Close()
		bob.e.Close()
		if s := alice.e.Snapshot(); s.MyShare.Active || s.Phase != PhaseIdle {
			t.Fatalf("Alice after leave: %+v", s.MyShare)
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	var now int
	for time.Now().Before(deadline) {
		runtime.GC()
		if now = runtime.NumGoroutine(); now <= base+1 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	buf := make([]byte, 1<<16)
	buf = buf[:runtime.Stack(buf, true)]
	t.Fatalf("goroutines: %d before, %d after\n%s", base, now, buf)
}

func TestWatchLimitsAndBadUsers(t *testing.T) {
	alice := newShareNode(t, "Alice", nil)
	bob := newShareNode(t, "Bob", nil)
	room(t, alice, bob)
	if err := alice.e.Watch(alice.e.Snapshot().Self.ID, true); err != ErrNoSuchUser {
		t.Fatalf("watching yourself: %v", err)
	}
	if err := alice.e.Watch(200, true); err != ErrNoSuchUser {
		t.Fatalf("watching a stranger: %v", err)
	}
	if err := alice.e.Watch(200, false); err != nil {
		t.Fatal(err)
	}
	// Nothing to see: the viewer exists but waits.
	requireVideo(t)
	id := alice.uid("Bob")
	if err := alice.e.Watch(id, true); err != nil {
		t.Fatal(err)
	}
	if _, st, _ := alice.e.VideoFrame(id); st.State != share.ViewerWaiting && st.State != share.ViewerEnded {
		t.Fatalf("state %v", st.State)
	}
	if err := alice.e.Watch(id, true); err != nil {
		t.Fatalf("watching twice: %v", err)
	}
	if err := alice.e.Watch(id, false); err != nil {
		t.Fatal(err)
	}
	if _, _, g := alice.e.VideoFrame(id); g != 0 {
		t.Fatal("viewer remained")
	}
}

func TestShareConnStateDetectsReconnect(t *testing.T) {
	n := newShareNode(t, "X", nil)
	steps := []struct {
		connected, back bool
	}{
		{false, false}, {true, false}, // first connect is not a reconnect
		{true, false}, {false, false}, {false, false},
		{true, true}, // came back
		{true, false},
	}
	for i, s := range steps {
		if got := n.e.shareConnState(s.connected); got != s.back {
			t.Fatalf("step %d (%v): %v, want %v", i, s.connected, got, s.back)
		}
	}
}

func TestShareUnsupportedHostMeansNoShare(t *testing.T) {
	// A session that never received Caps (an old server) is unsupported; the
	// engine's text for it names the host.
	c := client.ShareCapsFrom(nil)
	if c.Supported || c.MayShare {
		t.Fatal("no caps must mean unsupported")
	}
	if !strings.Contains(reasonText(c), "does not support") {
		t.Fatal(reasonText(c))
	}
}

// A static desktop sends no new pictures; the viewer must not take that for a
// poor connection (the sharer refreshes about once a second).
func TestShareStaticSourceStaysLive(t *testing.T) {
	requireVideo(t)
	b, last := synthBackend()
	alice := newNodeAt(t, "Alice", t.TempDir(), false, nil, false, withBackend(b))
	bob := newShareNode(t, "Bob", nil)
	room(t, alice, bob)
	waitCaps(t, alice)
	if err := alice.e.StartShare("s1", "auto", true); err != nil {
		t.Fatal(err)
	}
	id := bob.uid("Alice")
	if err := bob.e.Watch(id, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "live", func() bool { _, st, _ := bob.e.VideoFrame(id); return st.State == share.ViewerLive })
	last.Load().SetStatic(true)
	for end := time.Now().Add(4 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if _, st, _ := bob.e.VideoFrame(id); st.State != share.ViewerLive {
			t.Fatalf("viewer state %v on a static source", st.State)
		}
	}
}

// lanAddr returns an IPv4 address of this machine that is not loopback and
// carries UDP to itself, or skips: the meter does not count loopback.
func lanAddr(t *testing.T) netip.Addr {
	t.Helper()
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(ipn.IP.To4())
		if !ok || !ip.Is4() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		srv, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 0)))
		if err != nil {
			continue
		}
		cli, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 0)))
		if err != nil {
			srv.Close()
			continue
		}
		_ = srv.SetDeadline(time.Now().Add(500 * time.Millisecond))
		_, werr := cli.WriteToUDPAddrPort([]byte("x"), srv.LocalAddr().(*net.UDPAddr).AddrPort())
		_, _, rerr := srv.ReadFromUDPAddrPort(make([]byte, 4))
		srv.Close()
		cli.Close()
		if werr == nil && rerr == nil {
			return ip
		}
	}
	t.Skip("no non-loopback IPv4 address that carries UDP to this machine")
	return netip.Addr{}
}

// onLAN makes a node's server (as host) and client (as guest) use the LAN
// address, so that the meter sees real network traffic. The host's own client
// still talks to its server over loopback.
func onLAN(lan netip.Addr, host bool) func(*Options) {
	return func(o *Options) {
		prev := o.ServerHook
		o.ServerHook = func(c *server.Config) {
			prev(c)
			port := netip.MustParseAddrPort(c.Listen4).Port()
			c.Listen4 = netip.AddrPortFrom(netip.IPv4Unspecified(), port).String()
			c.Candidates = []netip.AddrPort{netip.AddrPortFrom(lan, port)}
		}
		if !host {
			o.ClientBind4 = netip.AddrPortFrom(lan, 0).String()
		}
	}
}

// The host relays a guest's video to another guest. The host's data usage
// counts that relay as video (in from the sharer, out to the viewer) and not
// as voice; its own client's loopback link is counted nowhere.
func TestHostRelayVideoAccounting(t *testing.T) {
	requireVideo(t)
	lan := lanAddr(t)
	alice := newShareNode(t, "Alice", nil, onLAN(lan, true))  // host, does not watch
	bob := newShareNode(t, "Bob", nil, onLAN(lan, false))     // shares
	carol := newShareNode(t, "Carol", nil, onLAN(lan, false)) // watches
	room(t, alice, bob, carol)
	waitCaps(t, bob)
	if err := bob.e.StartShare("s1", "auto", true); err != nil {
		t.Fatal(err)
	}
	if err := carol.e.Watch(carol.uid("Bob"), true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "picture", func() bool { img, _, _ := carol.e.VideoFrame(carol.uid("Bob")); return img != nil })
	var maxVideoUp float64 // the rate is sampled by polling, as the UI does
	waitFor(t, "relay counted", func() bool {
		d := alice.e.Snapshot().Data
		maxVideoUp = max(maxVideoUp, d.VideoUpKbps)
		return d.VideoUpBytes > 20_000 && d.VideoDownBytes > 20_000
	})
	for i := 0; i < 8; i++ {
		time.Sleep(50 * time.Millisecond)
		maxVideoUp = max(maxVideoUp, alice.e.Snapshot().Data.VideoUpKbps)
	}

	a, b, c := alice.e.Snapshot().Data, bob.e.Snapshot().Data, carol.e.Snapshot().Data
	t.Logf("host:  total up/down %d/%d, video %d/%d, voice %d/%d", a.UpBytes, a.DownBytes, a.VideoUpBytes, a.VideoDownBytes, a.VoiceUpBytes, a.VoiceDownBytes)
	t.Logf("bob:   total up/down %d/%d, video %d/%d", b.UpBytes, b.DownBytes, b.VideoUpBytes, b.VideoDownBytes)
	t.Logf("carol: total up/down %d/%d, video %d/%d", c.UpBytes, c.DownBytes, c.VideoUpBytes, c.VideoDownBytes)
	close := func(x, y uint64) bool {
		lo, hi := min(x, y), max(x, y)
		return float64(hi-lo) <= 0.2*float64(hi)+3000
	}
	// What the sharer sends is what the host receives, and what the host
	// sends is what the viewer receives.
	if !close(a.VideoDownBytes, b.VideoUpBytes) {
		t.Errorf("host got %d video bytes, sharer sent %d", a.VideoDownBytes, b.VideoUpBytes)
	}
	if !close(a.VideoUpBytes, c.VideoDownBytes) {
		t.Errorf("host sent %d video bytes, viewer got %d", a.VideoUpBytes, c.VideoDownBytes)
	}
	// Voice is the rest: it is not inflated by the relayed video.
	if a.VoiceUpBytes != a.UpBytes-a.VideoUpBytes || a.VoiceDownBytes != a.DownBytes-a.VideoDownBytes {
		t.Errorf("voice is not total minus video: %+v", a)
	}
	// The host's voice is what the guests count as voice on their side. The
	// fake microphones keep talking, so voice grows with the length of the
	// run while the video does not: compare it with the guests, not with the
	// video, or a slow run looks inflated.
	guestVoiceDown := (b.DownBytes - b.VideoDownBytes) + (c.DownBytes - c.VideoDownBytes)
	guestVoiceUp := (b.UpBytes - b.VideoUpBytes) + (c.UpBytes - c.VideoUpBytes)
	if !close(a.VoiceUpBytes, guestVoiceDown) || !close(a.VoiceDownBytes, guestVoiceUp) {
		t.Errorf("host voice %d/%d, guests counted %d/%d: relayed video is counted as voice", a.VoiceUpBytes, a.VoiceDownBytes, guestVoiceDown, guestVoiceUp)
	}
	if b.VideoDownBytes != 0 || c.VideoUpBytes != 0 {
		t.Errorf("wrong direction: sharer down %d, viewer up %d", b.VideoDownBytes, c.VideoUpBytes)
	}
	if a.VideoUpKbps > a.UpKbps+0.001 || a.VoiceUpKbps < 0 || a.VoiceDownKbps < 0 {
		t.Errorf("rates %+v", a)
	}
	if maxVideoUp <= 0 {
		t.Error("the host never showed a video rate")
	}
}
