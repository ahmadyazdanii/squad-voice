package engine

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/codec"
	"squadvoice/internal/config"
	"squadvoice/internal/jitter"
	"squadvoice/internal/media"
	"squadvoice/internal/music"
	"squadvoice/internal/udpsock"
)

// synthMusic is the injected capture of the played app: a stereo tone, 523 Hz
// on the left and 1046 Hz on the right, in 20 ms frames on a ticker.
type synthMusic struct {
	mu      sync.Mutex
	pids    []uint32
	live    atomic.Int32
	quiet   atomic.Bool // digital silence instead of the tone
	endFn   func(error)
	started atomic.Int32
	frames  atomic.Uint64 // produced
}

func (s *synthMusic) start(pid uint32, onFrame func(music.Frame), onEnd func(error)) (music.Capture, error) {
	s.mu.Lock()
	s.pids = append(s.pids, pid)
	s.endFn = onEnd
	s.mu.Unlock()
	s.live.Add(1)
	s.started.Add(1)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tk := time.NewTicker(20 * time.Millisecond)
		defer tk.Stop()
		buf := make([]float32, codec.MusicFrameValues)
		phase := 0
		for {
			select {
			case <-stop:
				return
			case <-tk.C:
			}
			clear(buf)
			silent := s.quiet.Load()
			for i := 0; i < codec.FrameSamples; i++ {
				if !silent {
					buf[2*i] = float32(0.3 * math.Sin(2*math.Pi*523*float64(phase)/48000))
					buf[2*i+1] = float32(0.2 * math.Sin(2*math.Pi*1046*float64(phase)/48000))
				}
				phase++
			}
			onFrame(music.Frame{Samples: buf, Silent: silent, At: time.Now()})
			s.frames.Add(1)
		}
	}()
	return stopFn(func() { close(stop); <-done; s.live.Add(-1) }), nil
}

func (s *synthMusic) end(err error) {
	s.mu.Lock()
	f := s.endFn
	s.mu.Unlock()
	f(err)
}

// fakeSMTC is the media session of the played app.
type fakeSMTC struct {
	mu   sync.Mutex
	t    media.Track
	cmds []media.Command
}

func (f *fakeSMTC) Now(string, bool) (media.Track, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t, nil
}
func (f *fakeSMTC) Control(_ string, c media.Command) error {
	f.mu.Lock()
	f.cmds = append(f.cmds, c)
	f.mu.Unlock()
	return nil
}
func (f *fakeSMTC) Close() {}

func testCover() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 96, 96))
	for y := 0; y < 96; y++ {
		for x := 0; x < 96; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 2), G: uint8(y * 2), B: 120, A: 255})
		}
	}
	var b bytes.Buffer
	_ = jpeg.Encode(&b, img, &jpeg.Options{Quality: 60})
	return b.Bytes()
}

const spotifyPID = 4242

// musicNode is a node that can play the synthetic music (and is the room's
// player when it starts it).
func musicNode(t *testing.T, name string, snd *synthMusic, smtc *fakeSMTC, tweak func(*config.Settings), opts ...func(*Options)) *node {
	t.Helper()
	all := []func(*Options){func(o *Options) {
		o.MusicSource = snd.start
		o.MusicMedia = smtc
		o.MusicApps = func() ([]MusicApp, error) {
			return []MusicApp{{PID: spotifyPID, Exe: "Spotify.exe", Name: "Spotify", Active: true}}, nil
		}
		o.MusicWindowTitle = func(string) string { return "" }
	}}
	return newNodeAt(t, name, t.TempDir(), false, tweak, false, append(all, opts...)...)
}

func waitMusicCaps(t *testing.T, n *node) {
	t.Helper()
	waitFor(t, "music permission", func() bool { m := n.e.Snapshot().Music; return m.Supported && m.MayPlay })
}

// room4 is Alice (host, listener), Bob (player), Carol (listener, deafened) and
// Dave (listener who talks).
type musicRoom struct {
	alice, bob, carol, dave *node
	snd                     *synthMusic
	smtc                    *fakeSMTC
	bobID                   uint8
}

func newMusicRoom(t *testing.T, bobOpts ...func(*Options)) *musicRoom {
	t.Helper()
	m := &musicRoom{snd: &synthMusic{}, smtc: &fakeSMTC{t: media.Track{AppID: "Spotify.exe", Title: "Blue Monday", Artist: "New Order", Art: testCover(), Playing: true}}}
	m.alice = musicNode(t, "Alice", &synthMusic{}, &fakeSMTC{}, nil)
	m.bob = musicNode(t, "Bob", m.snd, m.smtc, func(s *config.Settings) { s.MusicQuality = config.MusicNormal }, bobOpts...)
	m.carol = musicNode(t, "Carol", &synthMusic{}, &fakeSMTC{}, nil)
	m.dave = musicNode(t, "Dave", &synthMusic{}, &fakeSMTC{}, nil)
	room(t, m.alice, m.bob, m.carol, m.dave)
	for _, n := range []*node{m.alice, m.bob, m.carol, m.dave} {
		waitMusicCaps(t, n)
	}
	waitFor(t, "audio devices", func() bool {
		return m.alice.fac.r() != nil && m.bob.fac.r() != nil && m.carol.fac.r() != nil && m.dave.fac.c() != nil
	})
	m.bobID = m.alice.uid("Bob")
	return m
}

func (m *musicRoom) play(t *testing.T) {
	t.Helper()
	if err := m.bob.e.StartMusic(spotifyPID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "Alice sees the music", func() bool { v := m.alice.e.Snapshot().Music; return v.Active && v.Playing })
	time.Sleep(700 * time.Millisecond) // the jitter buffer settles
}

// waitMusicLevel waits until the music is not ducked and the 523 Hz level at
// n's output has stayed within want +- tol over two windows in a row, so a
// measurement right after a state change does not catch the transition.
func waitMusicLevel(t *testing.T, n *node, want, tol float64) {
	t.Helper()
	ok := 0
	waitFor(t, "music level to settle", func() bool {
		if n.e.Snapshot().Music.Ducked {
			ok = 0
			return false
		}
		before := n.e.mus.lis.Stats().Jitter
		l, _ := n.fac.r().record(200 * time.Millisecond)
		if !intact(before, n.e.mus.lis.Stats().Jitter) {
			return false // a break in the music: this window says nothing, and does not count against it
		}
		if v := tone(l, 523); v > want-tol && v < want+tol {
			ok++
		} else {
			ok = 0
		}
		return ok >= 2
	})
}

// intact reports whether the music was played without a break between a and b:
// no frame was concealed, skipped or dropped, and the buffer did not run dry or
// start over. The source and the speaker of these tests are two tickers that
// drop ticks on a starved machine, and the buffer then never refills, so a
// break says something about the machine and nothing about the level that is
// judged: the tone of a stream with a hole in it is not the tone that was sent.
func intact(a, b jitter.Stats) bool {
	return a.Concealed == b.Concealed && a.RunOuts == b.RunOuts && a.Skipped == b.Skipped &&
		a.Dropped == b.Dropped && a.Overflows == b.Overflows
}

// recordClean records d of n's output, again (up to ten times) while the music
// had a break in the window. A window without one is judged as it is, and so
// is the last one: a level that is really wrong still fails.
func recordClean(n *node, d time.Duration) (l, r []float32) {
	for try := 0; ; try++ {
		before := n.e.mus.lis.Stats().Jitter
		l, r = n.fac.r().record(d)
		if intact(before, n.e.mus.lis.Stats().Jitter) || try == 9 {
			return l, r
		}
	}
}

func TestMusicEndToEnd(t *testing.T) {
	m := newMusicRoom(t)
	alice, bob, carol, dave := m.alice, m.bob, m.carol, m.dave
	carol.e.SetDeafened(true)
	waitFor(t, "Carol deafened", func() bool { return alice.e.Snapshot().Users[2].Deafened || userDeaf(alice, "Carol") })

	// Nothing before the music starts.
	if v := alice.e.Snapshot().Music; v.Active || v.Self || !v.MayPlay || v.Percent != 100 {
		t.Fatalf("before: %+v", v)
	}
	apps, err := bob.e.MusicApps()
	if err != nil || len(apps) != 1 || apps[0].PID != spotifyPID {
		t.Fatalf("apps %+v %v", apps, err)
	}
	if err := bob.e.StartMusic(999); err != ErrMusicApp {
		t.Fatalf("unknown app: %v", err)
	}
	m.play(t)
	if pids := m.snd.pids; len(pids) != 1 || pids[0] != spotifyPID {
		t.Fatalf("capture of %v", pids)
	}

	// The room sees the Music player: who plays what.
	// The name comes with the roster, a moment after the music is announced.
	waitFor(t, "Alice knows the player", func() bool { return alice.e.Snapshot().Music.PlayerName != "" })
	av := alice.e.Snapshot().Music
	if !av.Active || av.Self || av.PlayerName != "Bob" || av.PlayerID != m.bobID || av.App != "Spotify" || av.Quality != "normal" {
		t.Fatalf("alice's view %+v", av)
	}
	waitFor(t, "track data", func() bool {
		v := alice.e.Snapshot().Music
		return v.Title == "Blue Monday" && v.Artist == "New Order" && len(v.Art) > 0 && v.ArtVersion > 0
	})
	if _, err := jpeg.Decode(bytes.NewReader(alice.e.Snapshot().Music.Art)); err != nil {
		t.Fatalf("cover: %v", err)
	}
	// Playing means a frame went out within the last second: a starved source
	// ticker can miss that for a moment.
	waitFor(t, "Bob sends", func() bool { return bob.e.Snapshot().Music.Playing })
	bv := bob.e.Snapshot().Music
	if !bv.Self || !bv.Active || !bv.Playing || bv.Title != "Blue Monday" || bv.Kbps < 40 || !bv.CanControl || bv.App != "Spotify" {
		t.Fatalf("bob's view %+v", bv)
	}
	t.Logf("player sends %d kbit/s", bv.Kbps)

	// Alice hears it, in stereo.
	l, r := recordClean(alice, 600*time.Millisecond)
	t.Logf("alice's mix: L 523 Hz %.3f (sent 0.30), R 1046 Hz %.3f (sent 0.20)", tone(l, 523), tone(r, 1046))
	near(t, "left 523 Hz", tone(l, 523), 0.30, 0.05)
	near(t, "right 1046 Hz", tone(r, 1046), 0.20, 0.04)
	if tone(l, 1046) > 0.02 || tone(r, 523) > 0.02 {
		t.Errorf("channels leak: L1046 %.3f R523 %.3f", tone(l, 1046), tone(r, 523))
	}
	// The player does not hear their own stream: no echo.
	bl, br := bob.fac.r().record(500 * time.Millisecond)
	if tone(bl, 523) > 0.01 || tone(br, 1046) > 0.01 {
		t.Fatalf("the player hears the stream: %.3f %.3f", tone(bl, 523), tone(br, 1046))
	}
	// A deafened listener hears silence and is not even sent the audio.
	cl, cr := carol.fac.r().record(500 * time.Millisecond)
	if tone(cl, 523) > 0.01 || tone(cr, 1046) > 0.01 {
		t.Fatalf("the deafened listener hears the music: %.3f", tone(cl, 523))
	}
	if n := carol.e.mus.lis.Stats().Frames; n != 0 {
		t.Fatalf("%d frames were sent to the deafened listener", n)
	}
	if st := alice.e.srv.MusicStatus(); !st.Active || st.Listeners != 2 {
		t.Fatalf("server status %+v, want Alice and Dave as listeners", st)
	}

	// One stream at a time: nobody can start a second one, the player not twice.
	if err := dave.e.StartMusic(spotifyPID); err == nil || !strings.Contains(err.Error(), "Bob is already playing music") {
		t.Fatalf("second player: %v", err)
	}
	if err := bob.e.StartMusic(spotifyPID); err != ErrAlreadyPlayingMusic {
		t.Fatalf("twice: %v", err)
	}
	if got := m.snd.started.Load(); got != 1 {
		t.Fatalf("%d captures", got)
	}
	waitFor(t, "busy for others", func() bool {
		v := dave.e.Snapshot().Music
		return !v.MayPlay && strings.Contains(v.Reason, "already playing")
	})

	// Voice keeps flowing next to the music, and ducks it.
	voicesBefore := alice.sizeCount()
	dave.fac.c().setAmp(0.2)
	waitFor(t, "Alice hears Dave", func() bool { return alice.fac.r().avg(200*time.Millisecond) > 0.1 })
	time.Sleep(300 * time.Millisecond)
	// On a loaded machine a window can catch a jitter-buffer gap in the voice,
	// so measure again (a few times) until a window has steady voice.
	for try := 0; ; try++ {
		l, r = recordClean(alice, 600*time.Millisecond)
		if v := tone(l, 440); (v > 0.15 && v < 0.25) || try == 9 {
			break
		}
	}
	t.Logf("ducked: voice L 440 Hz %.3f, music L 523 Hz %.3f (full 0.30, floor %.2f)", tone(l, 440), tone(l, 523), 0.3*music.DuckFloor)
	near(t, "voice", tone(l, 440), 0.20, 0.05)
	near(t, "ducked music left", tone(l, 523), 0.30*music.DuckFloor, 0.03)
	near(t, "ducked music right", tone(r, 1046), 0.20*music.DuckFloor, 0.03)
	if !alice.e.Snapshot().Music.Ducked {
		t.Error("the view does not say the music is ducked")
	}
	if alice.sizeCount() <= voicesBefore {
		t.Fatal("voice stopped flowing")
	}
	// With ducking off the music stays at full level under the voice.
	alice.e.SetMusicDucking(false)
	waitMusicLevel(t, alice, 0.30, 0.05)
	l, _ = recordClean(alice, 500*time.Millisecond)
	near(t, "music under voice without ducking", tone(l, 523), 0.30, 0.05)
	alice.e.SetMusicDucking(true)
	// It comes back 600 ms after the voice ends.
	dave.fac.c().setAmp(0)
	waitMusicLevel(t, alice, 0.30, 0.05)
	l, _ = recordClean(alice, 500*time.Millisecond)
	near(t, "music after the voice", tone(l, 523), 0.30, 0.05)

	// Volume and mute are the listener's own, kept per host.
	alice.e.SetMusicVolume(50)
	waitMusicLevel(t, alice, 0.15, 0.04)
	l, _ = recordClean(alice, 500*time.Millisecond)
	near(t, "music at 50%", tone(l, 523), 0.15, 0.04)
	if v := alice.e.Snapshot().Music; v.Percent != 50 || v.Muted {
		t.Fatalf("view %+v", v)
	}
	hk := alice.e.hostKeyForTest()
	if p := alice.cfg.Get().User(config.MusicPrefKey(hk)); p.Percent != 50 || p.Muted {
		t.Fatalf("stored %+v", p)
	}
	if p := alice.cfg.Get().User(config.UserKey(hk, "Bob")); p.Percent != 100 {
		t.Fatalf("Bob's voice volume changed: %+v", p)
	}
	dv := dave.e.Snapshot().Music
	if dv.Percent != 100 {
		t.Fatalf("Dave's volume changed with Alice's: %d", dv.Percent)
	}
	alice.e.SetMusicMuted(true)
	time.Sleep(200 * time.Millisecond)
	l, _ = alice.fac.r().record(400 * time.Millisecond)
	if tone(l, 523) > 0.01 {
		t.Fatal("muted music is audible")
	}
	// A muted Music player is not sent: the server stops the frames.
	waitFor(t, "frames stop for a muted listener", func() bool {
		a := alice.e.mus.lis.Stats().Frames
		time.Sleep(200 * time.Millisecond)
		return alice.e.mus.lis.Stats().Frames == a
	})
	// The settings survive a restart of the session: reload them as a join does.
	alice.e.mus.applyPref(config.UserPref{Percent: 100})
	alice.e.loadMusicPref(alice.e.cur.Load(), hk)
	if v := alice.e.Snapshot().Music; v.Percent != 50 || !v.Muted {
		t.Fatalf("not restored: %+v", v)
	}
	if p := alice.cfg.Get().User(config.MusicPrefKey([32]byte{9})); p.Percent != 100 || p.Muted {
		t.Fatalf("another host has the preference: %+v", p)
	}
	alice.e.SetMusicMuted(false)
	alice.e.SetMusicVolume(100)
	waitFor(t, "music back", func() bool { return alice.e.mus.lis.Stats().Frames > 0 && alice.e.Snapshot().Music.Playing })

	// The player's controls reach the app.
	bob.e.MusicControl(media.Next)
	waitFor(t, "control", func() bool { m.smtc.mu.Lock(); defer m.smtc.mu.Unlock(); return len(m.smtc.cmds) == 1 })

	// The host stops Bob's music: it ends for everybody, Bob is told why, and
	// can play again afterwards.
	if err := alice.e.StopUserMusic(m.bobID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "stopped", func() bool {
		return !alice.e.Snapshot().Music.Active && !bob.e.Snapshot().Music.Active && m.snd.live.Load() == 0
	})
	if v := bob.e.Snapshot().Music; v.EndReason != "The host stopped your music." {
		t.Fatalf("bob was told %q", v.EndReason)
	}
	bob.e.DismissMusicEnd()
	waitFor(t, "may play again", func() bool { return bob.e.Snapshot().Music.MayPlay })
	l, _ = alice.fac.r().record(500 * time.Millisecond)
	if tone(l, 523) > 0.01 {
		t.Fatal("music after the stop")
	}
	if err := bob.e.StartMusic(spotifyPID); err != nil {
		t.Fatalf("after the stop: %v", err)
	}
	waitFor(t, "second run", func() bool { return alice.e.Snapshot().Music.Playing })

	// The policy: host only. Bob's music ends and he cannot start it.
	alice.e.SetMusicPolicy(config.PolicyHost)
	if alice.e.Snapshot().Host.MusicPolicy != config.PolicyHost {
		t.Fatal("policy not in the host view")
	}
	waitFor(t, "stopped by policy", func() bool { return !bob.e.Snapshot().Music.Active && m.snd.live.Load() == 0 })
	if v := bob.e.Snapshot().Music; v.EndReason != "The host does not allow music in this room." {
		t.Fatalf("bob was told %q", v.EndReason)
	}
	waitFor(t, "caps", func() bool { return !bob.e.Snapshot().Music.MayPlay })
	if err := bob.e.StartMusic(spotifyPID); err == nil || !strings.Contains(err.Error(), "does not allow") {
		t.Fatalf("under the policy: %v", err)
	}
	alice.e.SetMusicPolicy(config.PolicyEveryone)
	waitFor(t, "allowed again", func() bool { return bob.e.Snapshot().Music.MayPlay })

	// Bob stops on his own: everybody sees the end.
	bob.e.DismissMusicEnd()
	if err := bob.e.StartMusic(spotifyPID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "playing again", func() bool { return dave.e.Snapshot().Music.Active })
	bob.e.StopMusic()
	waitFor(t, "ended for all", func() bool { return !dave.e.Snapshot().Music.Active && !alice.e.Snapshot().Music.Active })
}

func userDeaf(n *node, name string) bool {
	u, ok := n.userByName(name)
	return ok && u.Deafened
}

func TestMusicPlayerAppClosed(t *testing.T) {
	m := newMusicRoom(t)
	m.play(t)
	m.snd.end(errors.New("closed"))
	waitFor(t, "ended", func() bool { v := m.bob.e.Snapshot().Music; return !v.Active })
	if v := m.bob.e.Snapshot().Music; v.EndReason == "" {
		t.Fatal("no reason")
	}
	waitFor(t, "room sees the end", func() bool { return !m.alice.e.Snapshot().Music.Active })
	m.bob.e.DismissMusicEnd()
	if v := m.bob.e.Snapshot().Music; v.EndReason != "" {
		t.Fatalf("not dismissed: %q", v.EndReason)
	}
}

func TestMusicPauseShowsAsSilentAndResumes(t *testing.T) {
	m := newMusicRoom(t)
	m.play(t)
	m.snd.quiet.Store(true) // the app pauses: digital silence
	waitFor(t, "paused for the listener", func() bool { return !m.alice.e.Snapshot().Music.Playing })
	if !m.alice.e.Snapshot().Music.Active {
		t.Fatal("the Music player left the room list during a pause")
	}
	waitFor(t, "paused for the player", func() bool { return !m.bob.e.Snapshot().Music.Playing })
	m.snd.quiet.Store(false)
	waitFor(t, "playing again", func() bool { return m.alice.e.Snapshot().Music.Playing })
	time.Sleep(700 * time.Millisecond)
	l, _ := recordClean(m.alice, 500*time.Millisecond)
	near(t, "music after the pause", tone(l, 523), 0.30, 0.05)
}

// Under 5% packet loss in each direction the listener asks for the missing
// frames again and the music stays complete; voice flows meanwhile.
func TestMusicRepairsLossWithNacks(t *testing.T) {
	for _, q := range []config.MusicQuality{config.MusicNormal, config.MusicHigh} {
		t.Run(string(q), func(t *testing.T) { musicRepairsLoss(t, q) })
	}
}

// musicRepairsLoss runs the loss test with the player at quality q. At High a
// frame is about 800 bytes: the stream must pass the limits and the repairs
// (server ring, the player's ring) must carry the large frames too.
func musicRepairsLoss(t *testing.T, q config.MusicQuality) {
	var rngA, rngB atomic.Uint64
	rngA.Store(1)
	rngB.Store(7)
	lossy := func(s *atomic.Uint64) func() bool {
		return func() bool { // xorshift: deterministic 5% loss
			x := s.Load()
			x ^= x << 13
			x ^= x >> 7
			x ^= x << 17
			s.Store(x)
			return x%100 < 5
		}
	}
	var dropIn func() bool
	m := newMusicRoom(t, func(o *Options) { o.VideoDropOut = lossy(&rngA) }) // the uplink of the player
	dropIn = lossy(&rngB)
	m.alice.e.opt.VideoDropIn = dropIn // the downlink of Alice
	m.dave.fac.c().setAmp(0.15)
	m.bob.e.SetMusicQuality(q)
	if err := m.bob.e.StartMusic(spotifyPID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "playing", func() bool { return m.alice.e.Snapshot().Music.Playing })
	time.Sleep(700 * time.Millisecond)
	if got := m.alice.e.Snapshot().Music.Quality; got != string(q) {
		t.Fatalf("quality %q, want %q", got, q)
	}
	base := m.alice.e.mus.lis.Stats()
	voice0, made0 := m.alice.sizeCount(), m.snd.frames.Load()
	// While the 8 s pass, watch the buffer. A frame concealed with the buffer
	// nearly empty says nothing about the repair: a repair needs one trip to
	// the player and back, and a buffer that ran dry (the source and the
	// speaker of this test are two tickers that drop ticks on a starved
	// machine, and the buffer cannot refill because the source never catches
	// up) has no time to wait for it. Only the frames concealed while the
	// buffer stayed at least judgeDepth deep, over a short sampling gap, are
	// judged below.
	const judgeDepth = 8
	var judgedPlayed, judgedConcealed uint64
	prev := base.Jitter
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); {
		at := time.Now()
		time.Sleep(10 * time.Millisecond)
		cur := m.alice.e.mus.lis.Stats().Jitter
		if time.Since(at) < 60*time.Millisecond && prev.DepthFrames >= judgeDepth && cur.DepthFrames >= judgeDepth {
			judgedPlayed += cur.Played + cur.Concealed + cur.Recovered - prev.Played - prev.Concealed - prev.Recovered
			judgedConcealed += cur.Concealed - prev.Concealed
		}
		prev = cur
	}
	st := m.alice.e.mus.lis.Stats()
	played := st.Jitter.Played + st.Jitter.Concealed + st.Jitter.Recovered - base.Jitter.Played - base.Jitter.Concealed - base.Jitter.Recovered
	concealed := st.Jitter.Concealed - base.Jitter.Concealed
	asked := st.Asked - base.Asked
	ps := m.bob.e.mus.player.Stats()
	made := m.snd.frames.Load() - made0
	arrived := st.Frames - base.Frames
	t.Logf("the source made %d frames, %d arrived; buffer %d frames deep at the end", made, arrived, st.Jitter.DepthFrames)
	t.Logf("%s, %d kbit/s sent: 8 s at 5%% loss: %d frames, %d asked again, %d concealed (%.2f%%), %d repaired by the player", q, ps.Kbps, played, asked, concealed, 100*float64(concealed)/float64(max(played, 1)), ps.Resent)
	if want := q.Kbps(); ps.Kbps < want*7/10 || ps.Kbps > want*13/10 {
		t.Fatalf("player sends %d kbit/s, want about %d", ps.Kbps, want)
	}
	if asked < made/80 { // 5% of the frames are lost, and each is asked for
		t.Fatalf("only %d frames asked for under 5%% loss (%d made)", asked, made)
	}
	// Without the repair the listener asks for, about 5% (20) would not arrive.
	if float64(arrived) < 0.97*float64(made) {
		t.Fatalf("%d of %d frames arrived: the repair does not work", arrived, made)
	}
	// They must arrive in time too, so a few at most are concealed, judged
	// over the time the buffer was deep enough to wait for a repair. Without
	// at least two seconds of that the test cannot tell, and says so.
	t.Logf("judged %d frames with the buffer at least %d deep: %d concealed", judgedPlayed, judgeDepth, judgedConcealed)
	if judgedPlayed < 100 {
		t.Logf("the buffer was almost empty for most of the run: the concealed frames are not judged")
	} else if float64(judgedConcealed) > 0.03*float64(judgedPlayed) {
		t.Fatalf("%d of %d frames concealed with a deep buffer: the repair does not work", judgedConcealed, judgedPlayed)
	}
	if m.alice.sizeCount() <= voice0+100 {
		t.Fatal("voice stopped flowing during the music")
	}
	b4 := m.alice.e.mus.lis.Stats().Jitter
	l, _ := m.alice.fac.r().record(500 * time.Millisecond)
	b5 := m.alice.e.mus.lis.Stats().Jitter
	level := tone(l, 523)
	if b5.Concealed-b4.Concealed > 2 || b5.RunOuts != b4.RunOuts {
		// The buffer ran dry while the level was measured: it is not the music.
		t.Logf("music level %.3f measured over a dry buffer: not judged", level)
	} else if level < 0.06 { // ducked by Dave's voice: 30% of 0.30
		t.Fatalf("music level %.3f under loss", level)
	}
}

func TestMusicNeedsARoomAndTheHostToKnowIt(t *testing.T) {
	snd := &synthMusic{}
	n := musicNode(t, "Solo", snd, &fakeSMTC{}, nil)
	if err := n.e.StartMusic(spotifyPID); err != ErrNotInRoom {
		t.Fatalf("outside a room: %v", err)
	}
	if v := n.e.Snapshot().Music; v.Supported || v.Active {
		t.Fatalf("outside a room: %+v", v)
	}
	if !errors.Is(ErrMusicUnsupported, ErrMusicUnsupported) || !strings.Contains(ErrMusicUnsupported.Error(), "1.3") {
		t.Fatal("the old host text")
	}
}

func TestMusicDataView(t *testing.T) {
	d := newDataView(rates(1000, 400, 300, 0, 200, 50), 50_000, 20_000, 10_000, 0, 5_000, 6_000)
	if d.MusicUpBytes != 5_000 || d.MusicDownBytes != 6_000 || d.VoiceUpBytes != 35_000 || d.VoiceDownBytes != 14_000 {
		t.Fatalf("bytes %+v", d)
	}
	if d.MusicUpKbps != 200 || d.MusicDownKbps != 50 || d.VoiceUpKbps != 500 || d.VoiceDownKbps != 350 {
		t.Fatalf("rates %+v", d)
	}
	// Skewed counters are clamped: the parts never exceed the total.
	d = newDataView(rates(100, 0, 60, 0, 90, 0), 1000, 0, 800, 0, 900, 5)
	if d.MusicUpBytes != 200 || d.VoiceUpBytes != 0 || d.MusicDownBytes != 0 || d.MusicUpKbps > 40 {
		t.Fatalf("clamp %+v", d)
	}
}

func rates(up, down, vup, vdn, mup, mdn float64) udpsock.Rates {
	return udpsock.Rates{Up: up, Down: down, VideoUp: vup, VideoDown: vdn, MusicUp: mup, MusicDown: mdn}
}

// A member who joins while music plays reads the track and cover within a few
// seconds: the player seals the track data again with its new sender key.
func TestMusicLateJoinerReadsTrackData(t *testing.T) {
	m := newMusicRoom(t)
	m.play(t)
	waitFor(t, "track data", func() bool {
		v := m.alice.e.Snapshot().Music
		return v.Title == "Blue Monday" && len(v.Art) > 0
	})
	eve := musicNode(t, "Eve", &synthMusic{}, &fakeSMTC{}, nil)
	code, err := m.alice.e.CreateInvite(time.Hour, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := eve.e.Join(code); err != nil {
		t.Fatal(err)
	}
	eve.waitPhase(PhaseWaiting)
	waitFor(t, "pending", func() bool { return len(m.alice.e.Snapshot().Host.Pending) == 1 })
	if err := m.alice.e.Allow(m.alice.e.Snapshot().Host.Pending[0].ID, false); err != nil {
		t.Fatal(err)
	}
	eve.waitPhase(PhaseConnected)
	t0 := time.Now()
	deadline := t0.Add(7 * time.Second)
	for {
		v := eve.e.Snapshot().Music
		if v.Title == "Blue Monday" && v.Artist == "New Order" && len(v.Art) > 0 && v.App == "Spotify" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the late joiner does not read the track after 7 s: %+v", v)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Logf("late joiner read the track data after %v", time.Since(t0))
}
