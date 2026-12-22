package engine

import (
	"math"
	"net"
	"net/netip"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/audio"
	"squadvoice/internal/client"
	"squadvoice/internal/codec"
	"squadvoice/internal/config"
	"squadvoice/internal/jitter"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/server"
)

// fakeCap feeds a test tone into the engine every 20 ms.
type fakeCap struct {
	onFrame func([]float32)
	amp     atomic.Uint64 // float64 bits
	running atomic.Bool
	stop    chan struct{}
	done    chan struct{}
	phase   float64
	// script, if set, replaces the tone: its samples are played once, then
	// silence. Only the capture goroutine advances pos.
	script atomic.Pointer[scriptSrc]
	// tick, set before Start, runs on the capture goroutine in front of every
	// frame with the script that frame is taken from (nil: the tone). It is how
	// a fake loopback shares the capture's clock (see echoFake).
	tick func(*scriptSrc)
}

type scriptSrc struct {
	data []float32
	pos  int
	// played is the number of samples handed out so far (readable from any
	// goroutine; pos is the capture goroutine's own).
	played atomic.Int64
}

// setScript starts playing x from its first sample at the next frame.
func (c *fakeCap) setScript(x []float32) { c.script.Store(&scriptSrc{data: x}) }

func (c *fakeCap) setAmp(a float64) { c.amp.Store(math.Float64bits(a)) }

func (c *fakeCap) Start(string) {
	if c.running.Swap(true) {
		return
	}
	c.stop, c.done = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(c.done)
		tk := time.NewTicker(20 * time.Millisecond)
		defer tk.Stop()
		buf := make([]float32, audio.FrameSamples)
		for {
			select {
			case <-c.stop:
				return
			case <-tk.C:
			}
			s := c.script.Load()
			if c.tick != nil {
				c.tick(s)
			}
			if s != nil {
				clear(buf)
				if s.pos < len(s.data) {
					copy(buf, s.data[s.pos:])
				}
				s.pos += len(buf)
				s.played.Store(int64(s.pos))
				c.onFrame(buf)
				continue
			}
			a := math.Float64frombits(c.amp.Load())
			for i := range buf {
				buf[i] = float32(a * math.Sin(c.phase))
				c.phase += 2 * math.Pi * 440 / audio.SampleRate
			}
			c.onFrame(buf)
		}
	}()
}
func (c *fakeCap) SetDevice(string)   {}
func (c *fakeCap) State() audio.State { return audio.State{} }
func (c *fakeCap) Stop() {
	if c.running.Swap(false) {
		close(c.stop)
		<-c.done
	}
}

// fakeRen drives the render callback and records what comes out.
type fakeRen struct {
	fill func([]float32)
	// stereo, set by the engine like it does for WASAPI, replaces fill; while
	// recording, the left and right samples are kept.
	stereo     func(l, r []float32)
	rec        bool
	recL, recR []float32
	running    atomic.Bool
	stop       chan struct{}
	done       chan struct{}
	mu         sync.Mutex
	rms        []float64
	// settle, in a bubble, lets the frame due at this instant be played before
	// a window of frames is read, so that a window holds exactly its frames.
	settle func()
}

func (r *fakeRen) Start(string) {
	if r.running.Swap(true) {
		return
	}
	r.stop, r.done = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(r.done)
		tk := time.NewTicker(20 * time.Millisecond)
		defer tk.Stop()
		buf := make([]float32, audio.FrameSamples)
		l, rt := make([]float32, audio.FrameSamples), make([]float32, audio.FrameSamples)
		for {
			select {
			case <-r.stop:
				return
			case <-tk.C:
			}
			var s float64
			if r.stereo != nil {
				clear(l)
				clear(rt)
				r.stereo(l, rt)
				for i := range l {
					s += (float64(l[i])*float64(l[i]) + float64(rt[i])*float64(rt[i])) / 2
				}
			} else {
				r.fill(buf)
				for _, v := range buf {
					s += float64(v) * float64(v)
				}
			}
			r.mu.Lock()
			r.rms = append(r.rms, math.Sqrt(s/float64(len(buf))))
			if r.rec && r.stereo != nil {
				r.recL = append(r.recL, l...)
				r.recR = append(r.recR, rt...)
			}
			r.mu.Unlock()
		}
	}()
}
func (r *fakeRen) SetStereoFill(f func(l, rt []float32)) { r.stereo = f }

// record returns the left and right samples played during the next d.
func (r *fakeRen) record(d time.Duration) (l, rt []float32) {
	r.mu.Lock()
	r.rec, r.recL, r.recR = true, nil, nil
	r.mu.Unlock()
	time.Sleep(d)
	r.settle()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rec = false
	return r.recL, r.recR
}

func (r *fakeRen) SetDevice(string)   {}
func (r *fakeRen) State() audio.State { return audio.State{} }
func (r *fakeRen) Stop() {
	if r.running.Swap(false) {
		close(r.stop)
		<-r.done
	}
}

// avg returns the mean RMS over the frames played during the next d.
func (r *fakeRen) avg(d time.Duration) float64 {
	r.mu.Lock()
	start := len(r.rms)
	r.mu.Unlock()
	time.Sleep(d)
	r.settle()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.rms) == start {
		return 0
	}
	var s float64
	for _, v := range r.rms[start:] {
		s += v
	}
	return s / float64(len(r.rms)-start)
}

type fakeFactory struct {
	mu  sync.Mutex
	cap *fakeCap
	ren *fakeRen
	// amp0 is the loudness of the tone from the very first frame of every new
	// capture stream (0: silence until a test calls setAmp).
	amp0 float64
	// settle is handed to every render stream (see fakeRen.settle).
	settle func()
}

func (f *fakeFactory) NewCapture(on func([]float32), _ func(audio.State)) audio.CaptureStream {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cap = &fakeCap{onFrame: on}
	f.cap.setAmp(f.amp0)
	return f.cap
}
func (f *fakeFactory) NewRender(fill func([]float32), _ func(audio.State)) audio.RenderStream {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ren = &fakeRen{fill: fill, settle: f.settle}
	return f.ren
}
func (f *fakeFactory) c() *fakeCap { f.mu.Lock(); defer f.mu.Unlock(); return f.cap }
func (f *fakeFactory) r() *fakeRen { f.mu.Lock(); defer f.mu.Unlock(); return f.ren }

type node struct {
	t   *testing.T
	e   *Engine
	fac *fakeFactory
	cfg *config.Store
	ptt atomic.Bool

	tapMu sync.Mutex
	sizes []int // Opus sizes of the voice packets received, in order
	pkts  []tapPacket
}

type tapPacket struct {
	user  uint8
	seq   uint16
	flags byte
	at    time.Time
}

func (n *node) tap(user uint8, seq uint16, flags byte, size int) {
	n.tapMu.Lock()
	n.sizes = append(n.sizes, size)
	n.pkts = append(n.pkts, tapPacket{user, seq, flags, time.Now()})
	n.tapMu.Unlock()
}

// lastSizes returns the sizes of the last k packets received (fewer if less arrived).
func (n *node) lastSizes(k int) []int {
	n.tapMu.Lock()
	defer n.tapMu.Unlock()
	return append([]int(nil), n.sizes[max(0, len(n.sizes)-k):]...)
}

func (n *node) sizeCount() int {
	n.tapMu.Lock()
	defer n.tapMu.Unlock()
	return len(n.sizes)
}

func newNode(t *testing.T, name string, tweak func(*config.Settings)) *node {
	t.Helper()
	return newNodeWith(t, name, tweak, false)
}

func newNodeWith(t *testing.T, name string, tweak func(*config.Settings), realAudio bool) *node {
	t.Helper()
	return newNodeAt(t, name, filepath.Join(t.TempDir(), name), false, tweak, realAudio)
}

// newNodeAt builds a node whose data directory is dir. With persist the
// settings are read from and saved to dir, so a second node on the same dir
// behaves like an app restart.
// newRelay starts a harness relay with the product's timings, on the network of
// the bubble the test runs in. A second relay of one test needs a Listen of its
// own.
func newRelay(t *testing.T, o relaytest.Options) *relaytest.Relay {
	t.Helper()
	if n := netOf(t); n != nil {
		o.Net = n.nw
	}
	return relaytest.New(t, o)
}

// newNodeAt builds a node whose data directory is dir. With persist the
// settings are read from and saved to dir, so a second node on the same dir
// behaves like an app restart. In a bubble the node is on the in-memory network
// (testNet.options), else on real sockets over loopback; the timings are the
// product's either way.
func newNodeAt(t *testing.T, name, dir string, persist bool, tweak func(*config.Settings), realAudio bool, optFns ...func(*Options)) *node {
	t.Helper()
	n := &node{t: t, fac: &fakeFactory{settle: func() { settled(t) }}}
	cfgPath := ""
	if persist {
		cfgPath = filepath.Join(dir, "config.json")
	}
	n.cfg = config.Open(cfgPath)
	if persist {
		t.Cleanup(func() { _ = n.cfg.Close() }) // runs after the engine is closed, before the directory goes
	}
	n.cfg.Update(func(s *config.Settings) {
		s.Name = name
		s.NoiseMode, s.AutoGain, s.Sounds = config.NoiseOff, false, false
		if tweak != nil {
			tweak(s)
		}
	})
	opts := Options{
		DataDir: dir, Config: n.cfg, Audio: audioFor(n, realAudio),
		VoiceTap:    n.tap,
		KeyState:    func(vk uint8) bool { return vk == 5 && n.ptt.Load() },
		ClientBind4: "127.0.0.1:0",
		ServerHook: func(c *server.Config) {
			l, err := net.ListenPacket("udp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := l.LocalAddr().(*net.UDPAddr).AddrPort()
			l.Close()
			c.Listen4, c.DisableIPv6 = addr.String(), true
			c.Candidates = []netip.AddrPort{addr}
			c.NAT = server.NATConfig{DisableSTUN: true}
		},
	}
	if tn := netOf(t); tn != nil {
		tn.options(dir)(&opts)
	}
	for _, f := range optFns {
		f(&opts)
	}
	e, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	n.e = e
	t.Cleanup(e.Close)
	return n
}

// waitFor waits until f holds, at most 15 s (of virtual time in a bubble).
func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	waitWithin(t, 15*time.Second, what, f)
}

func (n *node) waitPhase(p Phase) {
	n.t.Helper()
	waitFor(n.t, "phase", func() bool { return n.e.Snapshot().Phase == p })
}

func (n *node) userByName(name string) (UserView, bool) {
	for _, u := range n.e.Snapshot().Users {
		if u.Name == name {
			return u, true
		}
	}
	return UserView{}, false
}

// room starts a host and joins the named guests, approving each.
func room(t *testing.T, host *node, guests ...*node) {
	t.Helper()
	if err := host.e.Host(); err != nil {
		t.Fatal(err)
	}
	host.waitPhase(PhaseConnected)
	for _, g := range guests {
		code, err := host.e.CreateInvite(time.Hour, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := g.e.Join(code); err != nil {
			t.Fatal(err)
		}
		g.waitPhase(PhaseWaiting)
		waitFor(t, "pending", func() bool { return len(host.e.Snapshot().Host.Pending) == 1 })
		p := host.e.Snapshot().Host.Pending[0]
		if p.SafetyCode == "" || p.SafetyCode != g.e.Snapshot().SafetyCode {
			t.Fatalf("safety codes differ: %q vs %q", p.SafetyCode, g.e.Snapshot().SafetyCode)
		}
		if err := host.e.Allow(p.ID, false); err != nil {
			t.Fatal(err)
		}
		g.waitPhase(PhaseConnected)
	}
	waitFor(t, "roster", func() bool {
		if len(host.e.Snapshot().Users) != 1+len(guests) {
			return false
		}
		for _, g := range guests {
			if len(g.e.Snapshot().Users) != 1+len(guests) {
				return false
			}
		}
		return true
	})
	// The audio streams start a moment after the phase changes.
	for _, n := range append([]*node{host}, guests...) {
		n := n
		waitFor(t, "audio streams", func() bool { return n.fac.r() != nil && n.fac.c() != nil })
	}
}

func TestVoiceFanOutAndNoEcho(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		b := newNode(t, "Bob", nil)
		c := newNode(t, "Carol", nil)
		room(t, a, b, c)
		waitFor(t, "audio", func() bool { return a.fac.c() != nil && b.fac.r() != nil && c.fac.r() != nil })

		a.fac.c().setAmp(0.3)
		waitFor(t, "B hears A", func() bool { return b.fac.r().avg(200*time.Millisecond) > 0.03 })
		waitFor(t, "C hears A", func() bool { return c.fac.r().avg(200*time.Millisecond) > 0.03 })
		if v := a.fac.r().avg(400 * time.Millisecond); v > 0.001 {
			t.Fatalf("A hears itself: %v", v)
		}
		waitFor(t, "B sees Alice speaking", func() bool { u, ok := b.userByName("Alice"); return ok && u.Speaking && u.Host })
		waitFor(t, "self speaking indicator", func() bool { return a.e.Snapshot().Self.Speaking })

		// A guest talking reaches the host and the other guest, not itself.
		a.fac.c().setAmp(0)
		b.fac.c().setAmp(0.3)
		waitFor(t, "A hears B", func() bool { return a.fac.r().avg(200*time.Millisecond) > 0.03 })
		waitFor(t, "C hears B", func() bool { return c.fac.r().avg(200*time.Millisecond) > 0.03 })
		if v := b.fac.r().avg(400 * time.Millisecond); v > 0.001 {
			t.Fatalf("B hears itself: %v", v)
		}
	})
}

func TestMuteSendsLastFrame(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		b := newNode(t, "Bob", nil)
		room(t, a, b)
		a.fac.c().setAmp(0.3)
		waitFor(t, "B hears A", func() bool { return b.fac.r().avg(200*time.Millisecond) > 0.03 })
		aliceID := a.e.Snapshot().Self.ID
		rm := b.e.remoteByID(aliceID)
		if rm == nil {
			t.Fatal("no remote for Alice at B")
		}
		before := rm.buf.Stats()

		a.e.SetMuted(true)
		waitFor(t, "silence", func() bool { return b.fac.r().avg(100*time.Millisecond) < 0.001 })
		waitFor(t, "B sees mute", func() bool { u, _ := b.userByName("Alice"); return u.Muted })
		st := rm.buf.Stats()
		// A run-out needs 5 concealed frames in a row; the last frame ends the
		// talkspurt without one. A late frame on a loaded machine may still be
		// concealed once or twice mid-talkspurt, which is not what is tested.
		if st.RunOuts != before.RunOuts || st.Concealed-before.Concealed >= 5 {
			t.Fatalf("talkspurt must end with a last frame, not PLC run-out: before %+v after %+v", before, st)
		}
		waitFor(t, "speaking indicator off", func() bool { u, _ := b.userByName("Alice"); return !u.Speaking })

		a.e.SetMuted(false)
		waitFor(t, "voice returns", func() bool { return b.fac.r().avg(200*time.Millisecond) > 0.03 })
	})
}

func TestDeafen(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		b := newNode(t, "Bob", nil)
		room(t, a, b)
		a.fac.c().setAmp(0.3)
		waitFor(t, "B hears A", func() bool { return b.fac.r().avg(200*time.Millisecond) > 0.03 })

		b.e.SetDeafened(true)
		if !b.e.Snapshot().Muted || !b.e.Snapshot().Deafened {
			t.Fatal("deafen must also mute")
		}
		// Audio that was already queued for the speaker when the switch was thrown
		// may still play out for a moment; after that it must stay silent.
		waitFor(t, "silence after the queue ran out", func() bool { return b.fac.r().avg(60*time.Millisecond) == 0 })
		if v := b.fac.r().avg(300 * time.Millisecond); v != 0 {
			t.Fatalf("deafened output must be silence, got %v", v)
		}
		waitFor(t, "A sees B deafened", func() bool { u, _ := a.userByName("Bob"); return u.Deafened && u.Muted })

		// Unmuting while deafened undeafens.
		b.e.SetMuted(false)
		if b.e.Snapshot().Deafened {
			t.Fatal("unmute must undeafen")
		}
		waitFor(t, "B hears again", func() bool { return b.fac.r().avg(200*time.Millisecond) > 0.03 })
	})
}

func TestLocalVolumeAndMute(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		b := newNode(t, "Bob", nil)
		c := newNode(t, "Carol", nil)
		room(t, a, b, c)
		a.fac.c().setAmp(0.3)
		waitFor(t, "B hears A", func() bool { return b.fac.r().avg(200*time.Millisecond) > 0.03 })
		full := b.fac.r().avg(500 * time.Millisecond)
		aliceID := b.uid("Alice")
		b.e.SetUserVolume(aliceID, 50)
		half := b.fac.r().avg(500 * time.Millisecond)
		if half < full*0.35 || half > full*0.65 {
			t.Fatalf("50%% volume: full %v half %v", full, half)
		}
		b.e.SetUserMuted(aliceID, true)
		if v := b.fac.r().avg(300 * time.Millisecond); v > 0.001 {
			t.Fatalf("local mute: %v", v)
		}
		waitFor(t, "snapshot shows local mute and volume", func() bool {
			u, _ := b.userByName("Alice")
			return u.LocalMuted && u.VolumePct == 50
		})
		// Carol is unaffected by Bob's local settings.
		if v := c.fac.r().avg(300 * time.Millisecond); v < 0.03 {
			t.Fatalf("carol should still hear Alice: %v", v)
		}
		// Preferences persist per host key and name.
		found := false
		for _, p := range b.cfg.Get().Users {
			if p.Percent == 50 && p.Muted {
				found = true
			}
		}
		if !found {
			t.Fatal("user preference not stored")
		}
	})
}

func TestWaitingUserIsIsolated(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		d := newNode(t, "Dave", nil)
		room(t, a)
		a.fac.c().setAmp(0.3)
		d.fac.c() // not yet created
		code, err := a.e.CreateInvite(time.Hour, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.e.Join(code); err != nil {
			t.Fatal(err)
		}
		d.waitPhase(PhaseWaiting)
		waitFor(t, "pending", func() bool { return len(a.e.Snapshot().Host.Pending) == 1 })
		if d.fac.c() != nil || d.fac.r() != nil {
			t.Fatal("a waiting user must not open audio streams")
		}
		time.Sleep(400 * time.Millisecond)
		if n := len(a.e.Snapshot().Users); n != 1 {
			t.Fatalf("waiting user must not be in the roster: %d users", n)
		}
		p := a.e.Snapshot().Host.Pending[0]
		if err := a.e.Deny(p.ID); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "denied", func() bool {
			s := d.e.Snapshot()
			return s.Phase == PhaseIdle && s.EndReason == client.ReasonDenied
		})
		if d.e.Snapshot().EndText == "" {
			t.Fatal("end text missing")
		}
		// The idle state can show before teardown finishes; a dismissal made in
		// that window must stay dismissed once teardown completes.
		d.e.DismissEnded()
		if d.e.Snapshot().EndReason != client.ReasonNone {
			t.Fatal("dismiss")
		}
		d.e.opMu.Lock() // teardown holds opMu; once we get it, teardown is done
		d.e.opMu.Unlock()
		time.Sleep(50 * time.Millisecond)
		if d.e.Snapshot().EndReason != client.ReasonNone {
			t.Fatal("dismissed end came back after teardown")
		}
	})
}

func TestLeaveAndHostClose(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		b := newNode(t, "Bob", nil)
		c := newNode(t, "Carol", nil)
		room(t, a, b, c)
		cr := c.fac.r()
		c.e.Leave()
		if c.e.Snapshot().Phase != PhaseIdle {
			t.Fatal("leave must go idle")
		}
		waitFor(t, "audio stop after leave", func() bool { return !cr.running.Load() })
		waitFor(t, "roster shrinks", func() bool { return len(a.e.Snapshot().Users) == 2 })
		waitFor(t, "remote dropped", func() bool { return b.e.nRemote == 1 })

		a.e.Leave() // host leaves: the server stops and the guest is told
		waitFor(t, "guest ended", func() bool {
			s := b.e.Snapshot()
			return s.Phase == PhaseIdle && s.EndReason == client.ReasonHostClosed
		})
		waitFor(t, "guest audio stop", func() bool { return b.fac.r() == nil || !b.fac.r().running.Load() })
		// The engine can host again afterwards.
		if err := a.e.Host(); err != nil {
			t.Fatal(err)
		}
		a.waitPhase(PhaseConnected)
	})
}

func TestPTT(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", func(s *config.Settings) { s.GateMode = config.GatePTT })
		b := newNode(t, "Bob", nil)
		room(t, a, b)
		a.fac.c().setAmp(0.3)
		if v := b.fac.r().avg(400 * time.Millisecond); v > 0.001 {
			t.Fatalf("PTT not held but audio sent: %v", v)
		}
		a.ptt.Store(true)
		waitFor(t, "audio with PTT", func() bool { return b.fac.r().avg(200*time.Millisecond) > 0.03 })
		a.ptt.Store(false)
		waitFor(t, "silence after release", func() bool { return b.fac.r().avg(200*time.Millisecond) < 0.001 })
	})
}

func TestServerMuteAndKick(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		b := newNode(t, "Bob", nil)
		room(t, a, b)
		bobID := a.uid("Bob")
		b.fac.c().setAmp(0.3)
		waitFor(t, "A hears B", func() bool { return a.fac.r().avg(200*time.Millisecond) > 0.03 })
		if err := a.e.SetServerMuted(bobID, true); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "server mute", func() bool { return a.fac.r().avg(200*time.Millisecond) < 0.001 })
		waitFor(t, "B sees server mute", func() bool { return b.e.Snapshot().Self.ServerMuted })
		if err := a.e.Kick(bobID); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "kicked", func() bool { return b.e.Snapshot().EndReason == client.ReasonKicked })
		if err := b.e.Kick(1); err != ErrNotHosting {
			t.Fatalf("non-host kick: %v", err)
		}
	})
}

func TestMicTestIsLocalOnly(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		b := newNode(t, "Bob", nil)
		room(t, a, b)
		b.e.SetDeafened(true) // silence B so it cannot hear anything but its own test
		b.e.SetDeafened(false)
		b.e.SetMuted(true) // the test works even when muted, and nothing is sent
		b.e.SetMicTest(true)
		b.fac.c().setAmp(0.3)
		waitFor(t, "loopback", func() bool { return b.fac.r().avg(200*time.Millisecond) > 0.03 })
		if v := a.fac.r().avg(400 * time.Millisecond); v > 0.001 {
			t.Fatalf("mic test leaked to the room: %v", v)
		}
		b.e.SetMicTest(false)
		waitFor(t, "loopback off", func() bool { return b.fac.r().avg(200*time.Millisecond) < 0.001 })
	})
}

func TestMicTestWithoutRoom(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		a.e.SetMicTest(true)
		waitFor(t, "streams", func() bool { return a.fac.c() != nil && a.fac.r() != nil })
		a.fac.c().setAmp(0.3)
		waitFor(t, "loopback", func() bool { return a.fac.r().avg(200*time.Millisecond) > 0.03 })
		waitFor(t, "level", func() bool { return a.e.Snapshot().MicLevelDB > -30 })
		a.e.SetMicTest(false)
		if a.fac.c().running.Load() {
			t.Fatal("streams must stop with the test when not in a room")
		}
	})
}

func TestRenderDoesNotAllocate(t *testing.T) {
	a := newNode(t, "Alice", nil)
	rm := a.e.addRemote(3, "Bob")
	enc, err := codec.NewEncoder()
	if err != nil {
		t.Fatal(err)
	}
	pcm := make([]float32, audio.FrameSamples)
	pkt := make([]byte, codec.MaxPacketBytes)
	t0 := time.Now().Add(-10 * time.Second)
	for i := 0; i < 200; i++ {
		for j := range pcm {
			pcm[j] = float32(0.3 * math.Sin(float64(i*len(pcm)+j)*2*math.Pi*440/48000))
		}
		n, err := enc.Encode(pcm, pkt)
		if err != nil {
			t.Fatal(err)
		}
		rm.buf.Push(uint16(i), 0, pkt[:n], t0.Add(time.Duration(i)*20*time.Millisecond))
	}
	out := make([]float32, audio.FrameSamples)
	a.e.cueReq.Store(1 << CueJoin)
	if n := testing.AllocsPerRun(100, func() { a.e.onRender(out) }); n != 0 {
		t.Fatalf("render allocates %v per frame", n)
	}
	st := rm.buf.Stats()
	if st.Played == 0 {
		t.Fatalf("nothing was played: %+v", st)
	}
	_ = jitter.FlagLast
}

func TestRemoteReuseOfIDResets(t *testing.T) {
	a := newNode(t, "Alice", nil)
	var hk [32]byte
	rm := a.e.addRemote(5, "Old")
	rosterWith := func(name string) []protoEntry { return []protoEntry{{ID: 5, Name: name}} }
	a.e.reconcileRemotes(a.e.cur.Load(), rosterWith("Old"), 0, hk)
	if a.e.remoteByID(5) != rm {
		t.Fatal("same name must keep the buffer")
	}
	a.e.reconcileRemotes(a.e.cur.Load(), rosterWith("New"), 0, hk)
	if nr := a.e.remoteByID(5); nr == rm || nr.name.get() != "New" {
		t.Fatal("reused ID must get a fresh buffer")
	}
	// Cap at 16 remotes.
	for i := 20; i < 60; i++ {
		a.e.addRemote(uint8(i), "x")
	}
	if a.e.nRemote > MaxRemotes {
		t.Fatalf("remotes: %d", a.e.nRemote)
	}
	a.e.reconcileRemotes(a.e.cur.Load(), nil, 0, hk)
	time.Sleep(10 * time.Millisecond)
}

func TestCloseWhileHostingIsFast(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		b := newNode(t, "Bob", nil)
		room(t, a, b)
		a.e.SetMicTest(true)
		start := time.Now()
		a.e.Close()
		if d := time.Since(start); d > 3*time.Second {
			t.Fatalf("close took %v", d)
		}
		waitFor(t, "guest told", func() bool { return b.e.Snapshot().EndReason == client.ReasonHostClosed })
		if a.fac.r().running.Load() || a.fac.c().running.Load() {
			t.Fatal("audio still running after Close")
		}
	})
}

func TestStateAnnouncedOnNewSession(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		b := newNode(t, "Bob", nil)
		c := newNode(t, "Carol", nil)
		b.e.SetMuted(true) // before any session exists
		c.e.SetDeafened(true)
		room(t, a, b, c)
		waitFor(t, "Bob muted at host", func() bool { u, _ := a.userByName("Bob"); return u.Muted && !u.Deafened })
		waitFor(t, "Carol deafened at host", func() bool { u, _ := a.userByName("Carol"); return u.Deafened })
		// Bob's tone must not be sent while muted from the start.
		b.fac.c().setAmp(0.3)
		if v := a.fac.r().avg(400 * time.Millisecond); v > 0.001 {
			t.Fatalf("muted guest was heard: %v", v)
		}
	})
}

// audioFor returns the fake factory, or nil for the real WASAPI one.
func audioFor(n *node, real bool) AudioFactory {
	if real {
		return nil
	}
	return n.fac
}
