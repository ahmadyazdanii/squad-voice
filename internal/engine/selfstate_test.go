package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/config"
	"squadvoice/internal/media"
	"squadvoice/internal/resume"
	"squadvoice/internal/server"
	"squadvoice/internal/share"
)

// fakeProber is the platform: which processes run and which windows and
// displays exist. A test changes it between the save and the restore.
type fakeProber struct {
	mu      sync.Mutex
	procs   map[uint32]fakeProc
	sources map[string]resume.ShareState // by source id
}

type fakeProc struct {
	image   string
	created uint64
}

func newFakeProber() *fakeProber {
	return &fakeProber{
		procs: map[uint32]fakeProc{spotifyPID: {`C:\Apps\Spotify.exe`, 1000}},
		sources: map[string]resume.ShareState{
			"s1": {Kind: resume.ShareMonitor, Monitor: 77, Device: `\\.\DISPLAY1`, Rect: [4]int32{0, 0, 640, 360}},
			"w1": {Kind: resume.ShareWindow, HWND: 0x1234, PID: 900, Image: `C:\Apps\Editor.exe`, ProcStart: 55, Class: "EditorWnd"},
		},
	}
}

func (f *fakeProber) Process(pid uint32) (string, uint64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.procs[pid]
	return p.image, p.created, ok
}

func (f *fakeProber) DescribeShare(id string) (resume.ShareState, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.sources[id]
	return t, ok
}

func (f *fakeProber) ResolveShare(t resume.ShareState) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, c := range f.sources {
		switch {
		case t.Kind != c.Kind:
		case t.Kind == resume.ShareMonitor && c.Device == t.Device && c.Rect == t.Rect:
			return id, true // the handle is not compared: it may change
		case t.Kind == resume.ShareWindow && c.HWND == t.HWND && c.PID == t.PID &&
			c.Image == t.Image && c.ProcStart == t.ProcStart && c.Class == t.Class:
			return id, true
		}
	}
	return "", false
}

func (f *fakeProber) edit(fn func(*fakeProber)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func withProber(p Prober) func(*Options) { return func(o *Options) { o.Prober = p } }

// shareInfos are the sources of the synthetic backend of these tests.
func shareInfos() *share.SyntheticBackend {
	return &share.SyntheticBackend{Infos: []share.SourceInfo{
		{ID: "s1", Kind: share.KindScreen, Name: "Screen 1", W: testW, H: testH},
		{ID: "w1", Kind: share.KindWindow, Name: "Editor", Exe: "Editor.exe", PID: 900, W: testW, H: testH},
	}}
}

// loudNode is a persistent node (dir) whose microphone is a loud tone from the
// first frame: anything it sends can be heard by the room.
func loudNode(t *testing.T, name, dir string, opts ...func(*Options)) *node {
	t.Helper()
	n := newNodeAt(t, name, dir, true, nil, false, opts...)
	n.fac.amp0 = 0.3
	return n
}

// voiceFrom counts the voice packets the host's server relayed from user id.
func (n *node) voiceFrom(id uint8) int { return n.voiceSince(id, time.Time{}) }

// voiceSince is voiceFrom for the packets that arrived after t.
func (n *node) voiceSince(id uint8, t time.Time) int {
	n.tapMu.Lock()
	defer n.tapMu.Unlock()
	c := 0
	for _, p := range n.pkts {
		if p.user == id && p.at.After(t) {
			c++
		}
	}
	return c
}

// restart saves guest g for an update, closes it and starts the new process on
// the same data directory; opts are the options of the new process.
func restartGuest(t *testing.T, g *node, name, dir string, opts ...func(*Options)) (*node, string) {
	t.Helper()
	token, _ := resume.NewToken()
	if k, err := g.e.PrepareRestart(token); err != nil || k != RestartGuest {
		t.Fatalf("PrepareRestart: %v %v", k, err)
	}
	g.e.CloseForUpdate()
	g.cfg.Close()
	n := loudNode(t, name, dir, opts...)
	if k, err := n.e.ResumeAfterUpdate(token); err != nil || k != RestartGuest {
		t.Fatalf("ResumeAfterUpdate: %v %v", k, err)
	}
	if _, err := os.Stat(resume.Path(dir)); err == nil {
		t.Fatal("resume file kept after load")
	}
	return n, token
}

// The privacy rule: whoever was muted or deafened before the update is still
// muted or deafened, and not one voice packet leaves the new process.
func TestGuestUpdateRestartKeepsMuteAndDeafen(t *testing.T) {
	for _, c := range []struct {
		name        string
		muted, deaf bool
	}{{"muted", true, false}, {"deafened", false, true}, {"both", true, true}} {
		t.Run(c.name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				gdir := filepath.Join(t.TempDir(), "guest")
				alice := newNode(t, "Alice", nil)
				bob := loudNode(t, "Bob", gdir)
				room(t, alice, bob)
				bob.e.SetMuted(c.muted)
				bob.e.SetDeafened(c.deaf)
				waitFor(t, "state at host", func() bool {
					u, _ := alice.userByName("Bob")
					return u.Muted == (c.muted || c.deaf) && u.Deafened == c.deaf
				})
				bobID := alice.uid("Bob")
				time.Sleep(200 * time.Millisecond) // packets of the old process still in flight
				t0 := time.Now()

				bob2, _ := restartGuest(t, bob, "Bob", gdir)
				// Before the room exists the switches are already in place.
				if s := bob2.e.Snapshot(); s.Muted != (c.muted || c.deaf) || s.Deafened != c.deaf {
					t.Fatalf("right after resume: muted=%v deafened=%v", s.Muted, s.Deafened)
				}
				bob2.waitPhase(PhaseConnected)
				waitFor(t, "roster", func() bool { return len(alice.e.Snapshot().Users) == 2 })
				waitFor(t, "state announced", func() bool {
					u, _ := alice.userByName("Bob")
					return u.Muted && u.Deafened == c.deaf
				})
				time.Sleep(700 * time.Millisecond)
				bobID2 := alice.uid("Bob")
				// Nothing was sent since the restart, under either number.
				if n := alice.voiceSince(bobID, t0) + alice.voiceSince(bobID2, t0); n != 0 {
					t.Fatalf("%d voice packets left a muted user", n)
				}
				if v := alice.fac.r().avg(300 * time.Millisecond); v > 0.001 {
					t.Fatalf("host hears %v", v)
				}
				// Unmuting by hand works as always.
				bob2.e.SetMuted(false)
				waitFor(t, "voice returns", func() bool { return alice.voiceFrom(bobID2) > 0 })
			})
		})
	}
}

// Without the saved state the same setup does send (so the test above can fail).
func TestGuestUpdateRestartUnmutedStillTalks(t *testing.T) {
	bubble(t, func(t *testing.T) {
		gdir := filepath.Join(t.TempDir(), "guest")
		alice := newNode(t, "Alice", nil)
		bob := loudNode(t, "Bob", gdir)
		room(t, alice, bob)
		bob2, _ := restartGuest(t, bob, "Bob", gdir)
		bob2.waitPhase(PhaseConnected)
		waitFor(t, "voice", func() bool { return alice.voiceFrom(alice.uid("Bob")) > 0 })
		if s := bob2.e.Snapshot(); s.Muted || s.Deafened {
			t.Fatal("muted without reason")
		}
	})
}

// Muting after PrepareRestart but before the old process exits is kept too.
func TestMuteAfterPrepareRestartIsKept(t *testing.T) {
	bubble(t, func(t *testing.T) {
		gdir := filepath.Join(t.TempDir(), "guest")
		alice := newNode(t, "Alice", nil)
		bob := loudNode(t, "Bob", gdir)
		room(t, alice, bob)
		token, _ := resume.NewToken()
		if _, err := bob.e.PrepareRestart(token); err != nil {
			t.Fatal(err)
		}
		bob.e.SetMuted(true) // while the new program starts
		waitFor(t, "mute at host", func() bool { u, _ := alice.userByName("Bob"); return u.Muted })
		time.Sleep(200 * time.Millisecond)
		t0 := time.Now()
		bob.e.CloseForUpdate()
		bob.cfg.Close()
		bob2 := loudNode(t, "Bob", gdir)
		if _, err := bob2.e.ResumeAfterUpdate(token); err != nil {
			t.Fatal(err)
		}
		if !bob2.e.Snapshot().Muted {
			t.Fatal("mute lost")
		}
		bob2.waitPhase(PhaseConnected)
		time.Sleep(500 * time.Millisecond)
		if n := alice.voiceSince(alice.uid("Bob"), t0); n != 0 {
			t.Fatalf("%d voice packets from a muted user", n)
		}
	})
}

// A cancelled restart leaves nothing to renew.
func TestCancelRestartForgetsTheFile(t *testing.T) {
	bubble(t, func(t *testing.T) {
		gdir := filepath.Join(t.TempDir(), "guest")
		alice := newNode(t, "Alice", nil)
		bob := newNodeAt(t, "Bob", gdir, true, nil, false)
		room(t, alice, bob)
		if _, err := bob.e.PrepareRestart("tok"); err != nil {
			t.Fatal(err)
		}
		bob.e.CancelRestart()
		bob.e.CloseForUpdate()
		if _, err := os.Stat(resume.Path(gdir)); err == nil {
			t.Fatal("a cancelled restart left a resume file")
		}
	})
}

func TestHostUpdateRestartKeepsMute(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "host")
		alice := loudNode(t, "Alice", dir)
		bob := newNodeAt(t, "Bob", filepath.Join(t.TempDir(), "bob"), false, nil, false)
		room(t, alice, bob)
		alice.e.SetMuted(true)
		waitFor(t, "Alice muted at Bob", func() bool { u, _ := bob.userByName("Alice"); return u.Muted })

		addr := hostAddr(alice)
		token, _ := resume.NewToken()
		if k, err := alice.e.PrepareRestart(token); err != nil || k != RestartHost {
			t.Fatalf("%v %v", k, err)
		}
		alice.e.CloseForUpdate()
		alice.cfg.Close()
		alice2 := loudNode(t, "Alice", dir, samePort(addr))
		if _, err := alice2.e.ResumeAfterUpdate(token); err != nil {
			t.Fatal(err)
		}
		if !alice2.e.Snapshot().Muted {
			t.Fatal("host mute lost")
		}
		bob.waitPhase(PhaseConnected)
		alice2.waitPhase(PhaseConnected)
		waitFor(t, "roster", func() bool { return len(alice2.e.Snapshot().Users) == 2 })
		waitFor(t, "Alice still muted at Bob", func() bool { u, _ := bob.userByName("Alice"); return u.Muted })
		time.Sleep(600 * time.Millisecond)
		if n := alice2.voiceFrom(alice2.e.Snapshot().Self.ID); n != 0 {
			t.Fatalf("%d voice packets from a muted host", n)
		}
		if v := bob.fac.r().avg(300 * time.Millisecond); v > 0.001 {
			t.Fatalf("Bob hears the muted host: %v", v)
		}
	})
}

// Files from before the self state existed still load and restore nothing; a
// self state that cannot be read keeps the user muted.
func TestResumeOldAndBrokenSelfState(t *testing.T) {
	t.Run("old guest file", func(t *testing.T) {
		bubble(t, func(t *testing.T) {
			gdir := filepath.Join(t.TempDir(), "guest")
			alice := newNode(t, "Alice", nil)
			bob := newNodeAt(t, "Bob", gdir, true, nil, false)
			room(t, alice, bob)
			var id string
			for _, r := range bob.e.Rooms() {
				id = r.ID()
			}
			bob.e.Leave()
			if err := resume.Save(gdir, resume.KindGuest, "tok", resume.GuestTTL, struct {
				RoomID string `json:"roomId"`
			}{id}); err != nil {
				t.Skip(err)
			}
			if k, err := bob.e.ResumeAfterUpdate("tok"); err != nil || k != RestartGuest {
				t.Fatalf("%v %v", k, err)
			}
			if s := bob.e.Snapshot(); s.Muted || s.Deafened {
				t.Fatal("muted by an old file")
			}
		})
	})
	t.Run("old host file", func(t *testing.T) {
		bubble(t, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "host")
			n := newNodeAt(t, "Alice", dir, true, nil, false)
			if err := resume.Save(dir, resume.KindHost, "tok", resume.HostTTL, server.ResumeState{Locked: true}); err != nil {
				t.Skip(err)
			}
			if k, err := n.e.ResumeAfterUpdate("tok"); err != nil || k != RestartHost {
				t.Fatalf("%v %v", k, err)
			}
			n.waitPhase(PhaseConnected)
			if !n.e.Snapshot().Host.Locked || n.e.Snapshot().Muted {
				t.Fatalf("old host payload: %+v", n.e.Snapshot().Host)
			}
		})
	})
	for name, self := range map[string]string{
		"newer version": `{"v":99,"muted":false}`,
		"not an object": `"muted"`,
		"too large":     `{"v":1,"watching":["` + strings.Repeat("x", 20000) + `"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), "host")
				n := newNodeAt(t, "Alice", dir, true, nil, false)
				if err := resume.Save(dir, resume.KindHost, "tok", resume.HostTTL, map[string]json.RawMessage{"self": json.RawMessage(self)}); err != nil {
					t.Skip(err)
				}
				if k, err := n.e.ResumeAfterUpdate("tok"); err != nil || k != RestartHost {
					t.Fatalf("%v %v", k, err)
				}
				if !n.e.Snapshot().Muted {
					t.Fatal("an unreadable self state must keep the user muted")
				}
			})
		})
	}
}

// A wrong token restores nothing at all, mute included, and the file is gone.
func TestWrongTokenRestoresNothing(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "x")
		n := newNodeAt(t, "X", dir, true, nil, false)
		self, _ := resume.SelfState{Muted: true}.Encode()
		if err := resume.Save(dir, resume.KindGuest, "right", resume.GuestTTL, resume.GuestState{RoomID: "ab", Self: self}); err != nil {
			t.Skip(err)
		}
		if _, err := n.e.ResumeAfterUpdate("wrong"); err != ErrNoResume {
			t.Fatalf("%v", err)
		}
		if n.e.Snapshot().Muted {
			t.Fatal("state applied from a file that was refused")
		}
		if _, err := os.Stat(resume.Path(dir)); err == nil {
			t.Fatal("file kept")
		}
	})
}

// shareNodeAt is a persistent node with the synthetic share sources and the
// fake platform.
func shareNodeAt(t *testing.T, name, dir string, pr Prober, opts ...func(*Options)) *node {
	t.Helper()
	all := append([]func(*Options){withBackend(shareInfos()), withProber(pr)}, opts...)
	return loudNode(t, name, dir, all...)
}

func shareEvents(n *node) (toasts []string, viewers []ResumeEvent) {
	for _, ev := range n.e.TakeResumeEvents() {
		if ev.Kind == ResumeToast {
			toasts = append(toasts, ev.Text)
		} else {
			viewers = append(viewers, ev)
		}
	}
	return
}

func TestGuestUpdateRestartResumesShare(t *testing.T) {
	requireVideo(t)
	for _, c := range []struct {
		name, src, quality string
		cursor, paused     bool
		kind               string
	}{
		{"monitor", "s1", "high", false, false, "monitor"},
		{"paused window", "w1", "low", true, true, "window"},
	} {
		t.Run(c.name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				gdir := filepath.Join(t.TempDir(), "guest")
				pr := newFakeProber()
				alice := newNode(t, "Alice", nil)
				bob := shareNodeAt(t, "Bob", gdir, pr)
				room(t, alice, bob)
				waitCaps(t, bob)
				if err := bob.e.startShare(c.src, c.quality, c.cursor, c.paused); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "Bob shares", func() bool { u, _ := alice.userByName("Bob"); return u.Sharing })

				bob2, _ := restartGuest(t, bob, "Bob", gdir, withBackend(shareInfos()), withProber(pr))
				bob2.waitPhase(PhaseConnected)
				waitFor(t, "share is back", func() bool { return bob2.e.Snapshot().MyShare.Active })
				if got := bob2.e.sh.run; got != (shareRun{src: c.src, quality: c.quality, cursor: c.cursor}) {
					t.Fatalf("options %+v", got)
				}
				if c.paused {
					waitFor(t, "paused at host", func() bool { u, _ := alice.userByName("Bob"); return u.Sharing && u.SharePaused })
				} else if u, _ := alice.userByName("Bob"); u.SharePaused {
					t.Fatal("resumed share is paused")
				}
				if !bob2.e.Snapshot().MyShare.Active || bob2.e.Snapshot().MyShare.EndReason != "" {
					t.Fatalf("%+v", bob2.e.Snapshot().MyShare)
				}
				if toasts, _ := shareEvents(bob2); len(toasts) != 1 || toasts[0] != shareResumedToast {
					t.Fatalf("toasts %q", toasts)
				}
			})
		})
	}
}

func TestGuestUpdateRestartDoesNotResumeAChangedTarget(t *testing.T) {
	requireVideo(t)
	changes := map[string]func(*fakeProber){
		"window closed":       func(p *fakeProber) { delete(p.sources, "w1") },
		"other window class":  func(p *fakeProber) { w := p.sources["w1"]; w.Class = "Other"; p.sources["w1"] = w },
		"other program":       func(p *fakeProber) { w := p.sources["w1"]; w.Image = `C:\Evil\Editor.exe`; p.sources["w1"] = w },
		"handle reused":       func(p *fakeProber) { w := p.sources["w1"]; w.HWND = 0x9999; p.sources["w1"] = w },
		"process id reused":   func(p *fakeProber) { w := p.sources["w1"]; w.ProcStart = 56; p.sources["w1"] = w },
		"other owner process": func(p *fakeProber) { w := p.sources["w1"]; w.PID = 901; p.sources["w1"] = w },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				gdir := filepath.Join(t.TempDir(), "guest")
				pr := newFakeProber()
				alice := newNode(t, "Alice", nil)
				bob := shareNodeAt(t, "Bob", gdir, pr)
				room(t, alice, bob)
				waitCaps(t, bob)
				if err := bob.e.StartShare("w1", "auto", true); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "Bob shares", func() bool { u, _ := alice.userByName("Bob"); return u.Sharing })
				started := 0
				be := shareInfos()
				be.Hook = func(*share.SyntheticSource) { started++ }
				bob2, _ := restartGuest(t, bob, "Bob", gdir, withBackend(be), withProber(pr))
				pr.edit(change) // between the save and the restore ... and before it runs
				bob2.waitPhase(PhaseConnected)
				waitFor(t, "notice", func() bool { return bob2.e.Snapshot().MyShare.EndReason != "" })
				if r := bob2.e.Snapshot().MyShare.EndReason; r != shareStoppedText {
					t.Fatalf("notice %q", r)
				}
				if bob2.e.Snapshot().MyShare.Active || started != 0 {
					t.Fatal("a share of an unproven target was started")
				}
				// The host may still list the old session's share for a moment
				// after Bob left; it must go away and not come back.
				waitFor(t, "host sees no share", func() bool { u, _ := alice.userByName("Bob"); return !u.Sharing })
				time.Sleep(300 * time.Millisecond)
				if u, _ := alice.userByName("Bob"); u.Sharing {
					t.Fatal("host sees a share")
				}
			})
		})
	}
}

func TestMonitorHandleMayChangeButNotTheDevice(t *testing.T) {
	pr := newFakeProber()
	t0, _ := pr.DescribeShare("s1")
	pr.edit(func(p *fakeProber) { m := p.sources["s1"]; m.Monitor = 5555; p.sources["s1"] = m })
	if id, ok := pr.ResolveShare(t0); !ok || id != "s1" {
		t.Fatal("same device with a new handle must resolve")
	}
	pr.edit(func(p *fakeProber) { m := p.sources["s1"]; m.Device = `\\.\DISPLAY2`; p.sources["s1"] = m })
	if _, ok := pr.ResolveShare(t0); ok {
		t.Fatal("another device resolved")
	}
}

// A share that the old process could not describe is reported, not guessed.
func TestShareThatCannotBeProvenIsReportedLost(t *testing.T) {
	bubble(t, func(t *testing.T) {
		requireVideo(t)
		gdir := filepath.Join(t.TempDir(), "guest")
		pr := newFakeProber()
		alice := newNode(t, "Alice", nil)
		bob := shareNodeAt(t, "Bob", gdir, pr)
		room(t, alice, bob)
		waitCaps(t, bob)
		if err := bob.e.StartShare("s1", "auto", true); err != nil {
			t.Fatal(err)
		}
		pr.edit(func(p *fakeProber) { delete(p.sources, "s1") }) // cannot be described any more
		bob2, _ := restartGuest(t, bob, "Bob", gdir, withBackend(shareInfos()), withProber(newFakeProber()))
		bob2.waitPhase(PhaseConnected)
		waitFor(t, "notice", func() bool { return bob2.e.Snapshot().MyShare.EndReason == shareStoppedText })
		if bob2.e.Snapshot().MyShare.Active {
			t.Fatal("share started")
		}
	})
}

// The host decides: a share the host no longer allows is not resumed, and the
// notice carries the host's reason.
func TestResumedShareFollowsHostPolicy(t *testing.T) {
	bubble(t, func(t *testing.T) {
		requireVideo(t)
		gdir := filepath.Join(t.TempDir(), "guest")
		pr := newFakeProber()
		alice := newNode(t, "Alice", nil)
		bob := shareNodeAt(t, "Bob", gdir, pr)
		room(t, alice, bob)
		waitCaps(t, bob)
		if err := bob.e.StartShare("s1", "auto", true); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "Bob shares", func() bool { u, _ := alice.userByName("Bob"); return u.Sharing })
		token, _ := resume.NewToken()
		if _, err := bob.e.PrepareRestart(token); err != nil {
			t.Fatal(err)
		}
		bob.e.CloseForUpdate()
		bob.cfg.Close()
		alice.e.SetSharePolicy(config.PolicyHost) // during the update
		bob2 := shareNodeAt(t, "Bob", gdir, pr)
		if _, err := bob2.e.ResumeAfterUpdate(token); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "notice", func() bool { return bob2.e.Snapshot().MyShare.EndReason != "" })
		r := bob2.e.Snapshot().MyShare.EndReason
		if !strings.HasPrefix(r, shareStoppedText) || len(r) <= len(shareStoppedText)+1 {
			t.Fatalf("notice without the host's reason: %q", r)
		}
		if bob2.e.Snapshot().MyShare.Active {
			t.Fatal("share started against the policy")
		}
	})
}

func musicNodeAt(t *testing.T, name, dir string, snd *synthMusic, smtc *fakeSMTC, pr Prober, opts ...func(*Options)) *node {
	t.Helper()
	all := []func(*Options){func(o *Options) {
		o.MusicSource = snd.start
		o.MusicMedia = smtc
		o.MusicApps = func() ([]MusicApp, error) {
			return []MusicApp{{PID: spotifyPID, Exe: "Spotify.exe", Name: "Spotify", Active: true}}, nil
		}
		o.MusicWindowTitle = func(string) string { return "" }
	}, withProber(pr)}
	return loudNode(t, name, dir, append(all, opts...)...)
}

func TestGuestUpdateRestartResumesMusic(t *testing.T) {
	bubble(t, func(t *testing.T) {
		gdir := filepath.Join(t.TempDir(), "guest")
		pr := newFakeProber()
		smtc := &fakeSMTC{t: media.Track{AppID: "Spotify.exe", Title: "Blue Monday", Playing: true}}
		alice := musicNode(t, "Alice", &synthMusic{}, &fakeSMTC{}, nil)
		snd := &synthMusic{}
		bob := musicNodeAt(t, "Bob", gdir, snd, smtc, pr)
		room(t, alice, bob)
		waitMusicCaps(t, bob)
		if err := bob.e.startMusic(spotifyPID, config.MusicHigh); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "music heard", func() bool { v := alice.e.Snapshot().Music; return v.Active && v.Playing })

		snd2 := &synthMusic{}
		bob2, _ := restartGuest(t, bob, "Bob", gdir, func(o *Options) {
			o.MusicSource = snd2.start
			o.MusicMedia = smtc
			o.MusicApps = func() ([]MusicApp, error) {
				return []MusicApp{{PID: spotifyPID, Exe: "Spotify.exe", Name: "Spotify", Active: true}}, nil
			}
			o.MusicWindowTitle = func(string) string { return "" }
		}, withProber(pr))
		bob2.waitPhase(PhaseConnected)
		waitFor(t, "music is back", func() bool { return bob2.e.Snapshot().Music.MyMusic() })
		waitFor(t, "music heard again", func() bool { v := alice.e.Snapshot().Music; return v.Active && v.Playing && v.PlayerName == "Bob" })
		if pids := snd2.pids; len(pids) != 1 || pids[0] != spotifyPID {
			t.Fatalf("captured %v", pids)
		}
		if q := bob2.e.mus.quality; q != config.MusicHigh {
			t.Fatalf("quality %q, want the saved one", q)
		}
		if toasts, _ := shareEvents(bob2); len(toasts) != 1 || toasts[0] != musicResumedToast {
			t.Fatalf("toasts %q", toasts)
		}
	})
}

func TestGuestUpdateRestartDoesNotResumeAChangedApp(t *testing.T) {
	for name, change := range map[string]func(*fakeProber){
		"process gone":    func(p *fakeProber) { delete(p.procs, spotifyPID) },
		"pid reused":      func(p *fakeProber) { p.procs[spotifyPID] = fakeProc{`C:\Apps\Spotify.exe`, 2000} },
		"other program":   func(p *fakeProber) { p.procs[spotifyPID] = fakeProc{`C:\Evil\Spotify.exe`, 1000} },
		"app not playing": nil,
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				gdir := filepath.Join(t.TempDir(), "guest")
				pr := newFakeProber()
				smtc := &fakeSMTC{t: media.Track{Title: "x", Playing: true}}
				alice := musicNode(t, "Alice", &synthMusic{}, &fakeSMTC{}, nil)
				bob := musicNodeAt(t, "Bob", gdir, &synthMusic{}, smtc, pr)
				room(t, alice, bob)
				waitMusicCaps(t, bob)
				if err := bob.e.StartMusic(spotifyPID); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "music heard", func() bool { return alice.e.Snapshot().Music.Active })
				snd2 := &synthMusic{}
				opts := []func(*Options){withProber(pr), func(o *Options) {
					o.MusicSource, o.MusicMedia = snd2.start, smtc
					o.MusicApps = func() ([]MusicApp, error) { return nil, nil }
					o.MusicWindowTitle = func(string) string { return "" }
				}}
				if change != nil {
					opts = opts[:1]
					opts = append(opts, func(o *Options) {
						o.MusicSource, o.MusicMedia = snd2.start, smtc
						o.MusicApps = func() ([]MusicApp, error) {
							return []MusicApp{{PID: spotifyPID, Exe: "Spotify.exe", Name: "Spotify", Active: true}}, nil
						}
						o.MusicWindowTitle = func(string) string { return "" }
					})
				}
				token, _ := resume.NewToken()
				if _, err := bob.e.PrepareRestart(token); err != nil {
					t.Fatal(err)
				}
				bob.e.CloseForUpdate()
				bob.cfg.Close()
				if change != nil {
					pr.edit(change)
				}
				bob2 := loudNode(t, "Bob", gdir, opts...)
				if _, err := bob2.e.ResumeAfterUpdate(token); err != nil {
					t.Fatal(err)
				}
				bob2.waitPhase(PhaseConnected)
				waitFor(t, "notice", func() bool { return strings.HasPrefix(bob2.e.Snapshot().Music.EndReason, musicStoppedText) })
				time.Sleep(200 * time.Millisecond)
				if bob2.e.Snapshot().Music.MyMusic() || snd2.started.Load() != 0 {
					t.Fatal("music of an unproven app was started")
				}
			})
		})
	}
}

// A host's own share and music come back after the host restarted.
func TestHostUpdateRestartResumesOwnShareAndMusic(t *testing.T) {
	bubble(t, func(t *testing.T) {
		requireVideo(t)
		dir := filepath.Join(t.TempDir(), "host")
		pr := newFakeProber()
		smtc := &fakeSMTC{t: media.Track{Title: "Blue Monday", Playing: true}}
		musicOpts := func(snd *synthMusic) func(*Options) {
			return func(o *Options) {
				o.MusicSource, o.MusicMedia = snd.start, smtc
				o.MusicApps = func() ([]MusicApp, error) {
					return []MusicApp{{PID: spotifyPID, Exe: "Spotify.exe", Name: "Spotify", Active: true}}, nil
				}
				o.MusicWindowTitle = func(string) string { return "" }
			}
		}
		alice := shareNodeAt(t, "Alice", dir, pr, musicOpts(&synthMusic{}))
		bob := newNodeAt(t, "Bob", t.TempDir(), false, nil, false)
		room(t, alice, bob)
		waitCaps(t, alice)
		waitMusicCaps(t, alice)
		if err := alice.e.startShare("s1", "medium", false, false); err != nil {
			t.Fatal(err)
		}
		if err := alice.e.StartMusic(spotifyPID); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "Alice shares", func() bool { u, _ := bob.userByName("Alice"); return u.Sharing })

		addr := hostAddr(alice)
		token, _ := resume.NewToken()
		if k, err := alice.e.PrepareRestart(token); err != nil || k != RestartHost {
			t.Fatalf("%v %v", k, err)
		}
		alice.e.CloseForUpdate()
		alice.cfg.Close()
		alice2 := shareNodeAt(t, "Alice", dir, pr, musicOpts(&synthMusic{}), samePort(addr))
		if _, err := alice2.e.ResumeAfterUpdate(token); err != nil {
			t.Fatal(err)
		}
		bob.waitPhase(PhaseConnected)
		waitFor(t, "Alice's share is back", func() bool { return alice2.e.Snapshot().MyShare.Active })
		waitFor(t, "Alice's music is back", func() bool { return alice2.e.Snapshot().Music.MyMusic() })
		waitFor(t, "Bob sees the share", func() bool { u, _ := bob.userByName("Alice"); return u.Sharing })
		waitFor(t, "Bob hears the music", func() bool { v := bob.e.Snapshot().Music; return v.Active && v.PlayerName == "Alice" })
		if q := alice2.e.sh.run.quality; q != "medium" {
			t.Fatalf("quality %q", q)
		}
	})
}

// The people whose share was watched are found by name, not by the number
// they had before.
func TestGuestUpdateRestartWatchesAgainByName(t *testing.T) {
	bubble(t, func(t *testing.T) {
		requireVideo(t)
		gdir := filepath.Join(t.TempDir(), "guest")
		alice := newNode(t, "Alice", nil)
		carol := newShareNode(t, "Carol", nil)
		bob := loudNode(t, "Bob", gdir)
		dave := newNode(t, "Dave", nil)
		room(t, alice, carol, bob)
		waitCaps(t, carol)
		if err := carol.e.StartShare("s1", "auto", true); err != nil {
			t.Fatal(err)
		}
		carolBefore := alice.uid("Carol")
		waitFor(t, "Carol shares", func() bool { u, _ := bob.userByName("Carol"); return u.Sharing })
		if err := bob.e.Watch(carolBefore, true); err != nil {
			t.Fatal(err)
		}
		token, _ := resume.NewToken()
		if _, err := bob.e.PrepareRestart(token); err != nil {
			t.Fatal(err)
		}
		bob.e.CloseForUpdate()
		bob.cfg.Close()

		// While Bob is away Carol drops out and comes back under another number.
		carol.e.Leave()
		waitFor(t, "Carol left", func() bool { return len(alice.e.Snapshot().Users) == 1 })
		room2 := func(g *node) {
			code, err := alice.e.CreateInvite(time.Hour, 1)
			if err != nil {
				t.Fatal(err)
			}
			if err := g.e.Join(code); err != nil {
				t.Fatal(err)
			}
			// Somebody admitted for this run comes straight in.
			waitFor(t, "waiting or in", func() bool { p := g.e.Snapshot().Phase; return p == PhaseWaiting || p == PhaseConnected })
			if g.e.Snapshot().Phase == PhaseWaiting {
				waitFor(t, "pending", func() bool { return len(alice.e.Snapshot().Host.Pending) == 1 })
				if err := alice.e.Allow(alice.e.Snapshot().Host.Pending[0].ID, false); err != nil {
					t.Fatal(err)
				}
			}
			g.waitPhase(PhaseConnected)
		}
		room2(dave)
		room2(carol)
		waitCaps(t, carol)
		if err := carol.e.StartShare("s1", "auto", true); err != nil {
			t.Fatal(err)
		}
		carolAfter := alice.uid("Carol")
		if carolAfter == carolBefore {
			t.Fatalf("test setup: Carol kept the number %d", carolBefore)
		}

		bob2 := loudNode(t, "Bob", gdir)
		if _, err := bob2.e.ResumeAfterUpdate(token); err != nil {
			t.Fatal(err)
		}
		bob2.waitPhase(PhaseConnected)
		waitFor(t, "watching Carol again", func() bool { return bob2.e.viewing(carolAfter) })
		_, viewers := shareEvents(bob2)
		if len(viewers) != 1 || viewers[0].UID != carolAfter || viewers[0].Name != "Carol" {
			t.Fatalf("events %+v", viewers)
		}
		waitFor(t, "first picture", func() bool { img, _, _ := bob2.e.VideoFrame(carolAfter); return img != nil })
	})
}

// Somebody who no longer shares (or left) is skipped without a word.
func TestResumeSkipsWatchedPeopleWhoAreNotSharing(t *testing.T) {
	bubble(t, func(t *testing.T) {
		requireVideo(t)
		gdir := filepath.Join(t.TempDir(), "guest")
		alice := newNode(t, "Alice", nil)
		carol := newShareNode(t, "Carol", nil)
		bob := loudNode(t, "Bob", gdir)
		room(t, alice, carol, bob)
		waitCaps(t, carol)
		if err := carol.e.StartShare("s1", "auto", true); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "Carol shares", func() bool { u, _ := bob.userByName("Carol"); return u.Sharing })
		if err := bob.e.Watch(bob.uid("Carol"), true); err != nil {
			t.Fatal(err)
		}
		token, _ := resume.NewToken()
		if _, err := bob.e.PrepareRestart(token); err != nil {
			t.Fatal(err)
		}
		bob.e.CloseForUpdate()
		bob.cfg.Close()
		carol.e.StopShare()
		waitFor(t, "Carol stopped", func() bool { u, _ := alice.userByName("Carol"); return !u.Sharing })

		bob2 := loudNode(t, "Bob", gdir)
		if _, err := bob2.e.ResumeAfterUpdate(token); err != nil {
			t.Fatal(err)
		}
		bob2.waitPhase(PhaseConnected)
		time.Sleep(resumeReadyWait + time.Second) // the restore has given up by now
		toasts, viewers := shareEvents(bob2)
		if len(toasts)+len(viewers) != 0 || bob2.e.viewing(bob2.uid("Carol")) {
			t.Fatalf("something was restored: %q %+v", toasts, viewers)
		}
		if s := bob2.e.Snapshot(); s.MyShare.EndReason != "" || s.Music.EndReason != "" {
			t.Fatalf("notice for a watch: %+v", s.MyShare)
		}
	})
}
