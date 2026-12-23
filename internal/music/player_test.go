package music

import (
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/codec"
	"squadvoice/internal/config"
	"squadvoice/internal/media"
	"squadvoice/internal/proto"
)

// startTestPlayer starts a player with the product's timings (a poll every
// second) inside a synctest bubble, and returns after its first poll, so that
// the test can change what the fakes answer without racing with it. Whatever the
// first poll has to see is set in mut.
func startTestPlayer(t *testing.T, mut func(*PlayerConfig)) (*Player, *fakeLink, *fakeCapture, *fakeMedia) {
	t.Helper()
	link, fm := newLink(), &fakeMedia{}
	var fc *fakeCapture
	cfg := PlayerConfig{Link: link, PID: 77, Exe: "Spotify.exe", App: "Spotify", Quality: Normal, Epoch: 5,
		Capture: fakeStart(&fc), Media: fm}
	if mut != nil {
		mut(&cfg)
	}
	p, err := StartPlayer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Stop)
	synctest.Wait()
	return p, link, fc, fm
}

func pushFrames(fc *fakeCapture, from, n int, amp float64) {
	buf := make([]float32, codec.MusicFrameValues)
	for i := 0; i < n; i++ {
		if amp == 0 {
			fc.onFrame(Frame{Samples: silence(buf), Silent: true, At: time.Now()})
		} else {
			fc.onFrame(Frame{Samples: sine(buf, from+i, amp), At: time.Now()})
		}
	}
}

func TestPlayerSendsStateAndAudio(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, link, fc, _ := startTestPlayer(t, nil)
		if fc.pid != 77 {
			t.Fatalf("captures pid %d", fc.pid)
		}
		pushFrames(fc, 0, 10, 0.4)
		if got := link.seqs(); !slices.Equal(got, []uint16{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}) {
			t.Fatalf("seqs %v", got)
		}
		for _, pl := range link.audio {
			h, opus, err := proto.ParseMusicAudioC2S(pl)
			if err != nil || h.Epoch != 5 || len(opus) == 0 || len(opus) > proto.MaxMusicAudio || h.DTX() {
				t.Fatalf("frame %+v %v", h, err)
			}
		}
		if s := p.Stats(); s.Frames != 10 || !s.Sending || s.Kbps < 80 || s.Kbps > 180 {
			t.Fatalf("stats %+v", s)
		}
		// One state at the start, then one a second.
		if n, _, _ := link.counts(); n != 1 {
			t.Fatalf("%d states at the start, want 1", n)
		}
		time.Sleep(2*time.Second + time.Second/2)
		synctest.Wait()
		if n, _, _ := link.counts(); n != 3 {
			t.Fatalf("%d states after 2.5 s, want 3: the state is not refreshed", n)
		}
		if p.Stats().Sending {
			t.Fatal("still sending a second after the last frame")
		}
		link.mu.Lock()
		st := link.states[len(link.states)-1]
		link.mu.Unlock()
		if !st.Active() || st.Epoch != 5 || st.Quality != proto.MusicNormal || st.App != "Spotify" {
			t.Fatalf("state %+v", st)
		}
		p.Stop()
		link.mu.Lock()
		n := len(link.states)
		last := link.states[n-3:]
		link.mu.Unlock()
		for _, s := range last {
			if s.Active() {
				t.Fatalf("the last states must say stop: %+v", last)
			}
		}
		if !fc.stopped {
			t.Fatal("capture not stopped")
		}
		p.Stop() // twice is fine
	})
}

func TestPlayerQualityBitrates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var rates [3]int
		var maxes [3]int
		for q := Low; q <= High; q++ {
			q := q
			_, link, fc, _ := startTestPlayer(t, func(c *PlayerConfig) { c.Quality = q })
			pushFrames(fc, 0, 100, 0.5)
			total := 0
			for _, pl := range link.audio {
				total += len(pl) - proto.MusicAudioC2SHeaderLen
				maxes[q] = max(maxes[q], len(pl)-proto.MusicAudioC2SHeaderLen)
				if len(pl) > proto.MusicAudioC2SHeaderLen+proto.MaxMusicAudio {
					t.Fatalf("quality %d: payload of %d bytes", q, len(pl))
				}
			}
			rates[q] = total * 8 / 2 / 1000 // 100 frames = 2 s
		}
		if !(rates[Low] < rates[Normal] && rates[Normal] < rates[High]) {
			t.Fatalf("rates not ordered: %v kbit/s", rates)
		}
		for q, want := range [3]int{96, 128, 320} {
			if got := rates[q]; got < want*8/10 || got > want*13/10 {
				t.Errorf("quality %d sends %d kbit/s, want about %d", q, got, want)
			}
		}
		t.Logf("kbit/s low %d, normal %d, high %d; max Opus bytes %v", rates[Low], rates[Normal], rates[High], maxes)
	})
}

func TestQualityBitrates(t *testing.T) {
	for q, want := range map[Quality]int{Low: 96000, Normal: 128000, High: 320000} {
		if q.Bitrate() != want {
			t.Errorf("quality %d: %d", q, q.Bitrate())
		}
	}
	for q, want := range map[config.MusicQuality]int{config.MusicLow: 96, config.MusicNormal: 128, config.MusicHigh: 320, "": 128} {
		if q.Kbps() != want || FromConfig(q).Bitrate() != want*1000 {
			t.Errorf("config quality %q: %d kbit/s", q, q.Kbps())
		}
	}
	if codec.MaxMusicPacketBytes != proto.MaxMusicAudio {
		t.Errorf("codec limit %d, protocol limit %d", codec.MaxMusicPacketBytes, proto.MaxMusicAudio)
	}
}

func TestPlayerDTXAfterASecondOfSilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, link, fc, _ := startTestPlayer(t, nil)
		pushFrames(fc, 0, 5, 0.4)
		pushFrames(fc, 0, 49, 0) // 49 silent frames are still sent
		if n := len(link.seqs()); n != 54 {
			t.Fatalf("%d frames sent before DTX, want 54", n)
		}
		pushFrames(fc, 0, 1, 0) // the 50th: flagged last
		link.mu.Lock()
		h, _, _ := proto.ParseMusicAudioC2S(link.audio[len(link.audio)-1])
		link.mu.Unlock()
		if !h.DTX() || h.Seq != 54 {
			t.Fatalf("last frame %+v", h)
		}
		pushFrames(fc, 0, 200, 0) // 4 s of silence: no traffic at all
		if n := len(link.seqs()); n != 55 {
			t.Fatalf("%d frames, silence kept sending", n)
		}
		if p.Stats().Sending {
			t.Fatal("still sending in DTX")
		}
		pushFrames(fc, 0, 3, 0.4) // sound returns: the sequence goes on
		got := link.seqs()
		if len(got) != 58 || got[55] != 55 || got[57] != 57 {
			t.Fatalf("after DTX %v", got[50:])
		}
	})
}

func TestPlayerSendsNothingWhileDisconnected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, link, fc, _ := startTestPlayer(t, nil)
		link.setUp(false)
		pushFrames(fc, 0, 10, 0.4)
		link.setUp(true)
		if n := len(link.seqs()); n != 0 {
			t.Fatalf("%d frames while down", n)
		}
		pushFrames(fc, 0, 3, 0.4)
		if n := len(link.seqs()); n != 3 {
			t.Fatalf("%d frames after reconnect", n)
		}
	})
}

func TestPlayerResendsFromItsRing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, link, fc, _ := startTestPlayer(t, nil)
		pushFrames(fc, 0, 20, 0.4)
		before := len(link.seqs())
		p.Resend(proto.MusicNack{Epoch: 5, Seqs: []uint16{3, 7, 500}})
		got := link.seqs()[before:]
		if !slices.Equal(got, []uint16{3, 7}) {
			t.Fatalf("resent %v", got)
		}
		orig := link.audio[3]
		if string(link.audio[before]) != string(orig) {
			t.Fatal("the resent frame differs from the original")
		}
		p.Resend(proto.MusicNack{Epoch: 6, Seqs: []uint16{1}}) // another epoch
		if len(link.seqs()) != before+2 {
			t.Fatal("resent for the wrong epoch")
		}
		// The ring keeps 2.5 s: older frames are gone.
		pushFrames(fc, 0, ringFrames+10, 0.4)
		n := len(link.seqs())
		p.Resend(proto.MusicNack{Epoch: 5, Seqs: []uint16{3}})
		if len(link.seqs()) != n {
			t.Fatal("resent a frame older than the ring")
		}
		if p.Stats().Resent != 2 {
			t.Fatalf("resent %d", p.Stats().Resent)
		}
	})
}

func TestPlayerTrackAndArt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		art := make([]byte, 2500)
		art[0], art[1] = 0xFF, 0xD8
		changes := make(chan struct{}, 16)
		_, link, _, fm := startTestPlayer(t, func(c *PlayerConfig) { c.OnChange = func() { changes <- struct{}{} } })
		time.Sleep(time.Second / 2) // between two polls from here on
		fm.set(media.Track{AppID: "Spotify.exe", Title: "Song", Artist: "Band", Art: art, Playing: true}, nil)
		time.Sleep(time.Second) // the next poll, and its paced chunks
		synctest.Wait()
		if _, m, _ := link.counts(); m != 4 {
			t.Fatalf("%d messages, want the text and three chunks", m)
		}
		link.mu.Lock()
		ms := slices.Clone(link.metas)
		link.mu.Unlock()
		if ms[0].Kind != proto.MetaText || ms[0].Title != "Song" || ms[0].Artist != "Band" || ms[0].ArtChunks != 3 || ms[0].ArtLen != 2500 || ms[0].Epoch != 5 {
			t.Fatalf("text %+v", ms[0])
		}
		var got []byte
		for i, m := range ms[1:4] {
			if m.Kind != proto.MetaArt || int(m.ArtIdx) != i || m.ArtChunks != 3 || m.Version != ms[0].Version {
				t.Fatalf("chunk %d %+v", i, m)
			}
			got = append(got, m.Data...)
		}
		if string(got) != string(art) {
			t.Fatal("art differs")
		}
		// A new track is a new version; the same track is not sent again.
		fm.set(media.Track{Title: "Next", Artist: "Other", Playing: true}, nil)
		time.Sleep(time.Second)
		synctest.Wait()
		link.mu.Lock()
		last := link.metas[len(link.metas)-1]
		count := len(link.metas)
		link.mu.Unlock()
		if count != 5 || last.Title != "Next" || last.ArtChunks != 0 || last.Version == ms[0].Version {
			t.Fatalf("second track (%d messages) %+v", count, last)
		}
		time.Sleep(time.Second) // another poll, before the first repeat is due
		synctest.Wait()
		if _, m, _ := link.counts(); m != count {
			t.Fatalf("the unchanged track was sent again (%d -> %d)", count, m)
		}
		select {
		case <-changes:
		default:
			t.Fatal("no change notification")
		}
	})
}

func TestPlayerArtArrivingLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		art := make([]byte, 300)
		_, link, _, fm := startTestPlayer(t, nil)
		time.Sleep(time.Second / 2) // between two polls from here on
		fm.set(media.Track{Title: "Song", Artist: "Band", Playing: true}, nil)
		time.Sleep(time.Second)
		synctest.Wait()
		if _, m, _ := link.counts(); m != 1 {
			t.Fatalf("%d messages, want the text of the track", m)
		}
		fm.set(media.Track{Title: "Song", Artist: "Band", Art: art, Playing: true}, nil)
		time.Sleep(time.Second)
		synctest.Wait()
		if n := link.countMeta(proto.MetaArt, 0); n != 1 {
			t.Fatalf("late art sent %d times, want once at the next poll", n)
		}
	})
}

func TestPlayerFallsBackToWindowTitleThenAppNameOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		title := "Daft Punk - Get Lucky"
		_, link, _, _ := startTestPlayer(t, func(c *PlayerConfig) {
			c.WindowTitle = func() string { return title }
			c.Media.(*fakeMedia).set(media.Track{}, media.ErrNoSession)
		})
		if _, m, _ := link.counts(); m != 1 {
			t.Fatalf("%d messages at the first poll, the window title is not used", m)
		}
		link.mu.Lock()
		m := link.metas[0]
		link.mu.Unlock()
		if m.Title != "Get Lucky" || m.Artist != "Daft Punk" || m.ArtChunks != 0 {
			t.Fatalf("%+v", m)
		}
		// With neither a session nor a usable title there is only the app name.
		link2 := newLink()
		var fc *fakeCapture
		p, err := StartPlayer(PlayerConfig{Link: link2, Exe: "x.exe", App: "x", Capture: fakeStart(&fc), Media: &fakeMedia{err: errors.New("boom")}})
		if err != nil {
			t.Fatal(err)
		}
		defer p.Stop()
		time.Sleep(time.Minute) // many polls
		synctest.Wait()
		if _, m, _ := link2.counts(); m != 0 || p.Track().Known {
			t.Fatal("invented a track")
		}
		pushFrames(fc, 0, 3, 0.3) // and the music plays on
		if len(link2.seqs()) != 3 {
			t.Fatal("no audio without media")
		}
		if err := p.Control(media.Next); err != nil {
			t.Fatal(err)
		}
	})
}

func TestPlayerControlReachesTheMedia(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, _, _, fm := startTestPlayer(t, nil)
		for _, c := range []media.Command{media.PlayPause, media.Next, media.Previous} {
			if err := p.Control(c); err != nil {
				t.Fatal(err)
			}
		}
		fm.mu.Lock()
		defer fm.mu.Unlock()
		if !slices.Equal(fm.cmds, []media.Command{media.PlayPause, media.Next, media.Previous}) {
			t.Fatalf("%v", fm.cmds)
		}
	})
}

func TestPlayerEndsWithItsCapture(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ended := make(chan error, 1)
		p, _, fc, _ := startTestPlayer(t, func(c *PlayerConfig) { c.OnEnd = func(err error) { ended <- err } })
		fc.onEnd(errors.New("exited"))
		synctest.Wait()
		select {
		case err := <-ended:
			if err == nil || p.Err() == nil {
				t.Fatal("no error")
			}
		default:
			t.Fatal("OnEnd not called")
		}
	})
}

func TestPlayerCaptureFailure(t *testing.T) {
	_, err := StartPlayer(PlayerConfig{Link: newLink(), Capture: func(uint32, func(Frame), func(error)) (Capture, error) { return nil, ErrNoCapture }})
	if !errors.Is(err, ErrNoCapture) {
		t.Fatalf("%v", err)
	}
}

func TestPlayerFrameHotPathDoesNotAllocate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, _, fc, _ := startTestPlayer(t, nil)
		buf := make([]float32, codec.MusicFrameValues)
		i := 0
		a := testing.AllocsPerRun(50, func() {
			fc.onFrame(Frame{Samples: sine(buf, i, 0.3), At: time.Now()})
			i++
		})
		// The fake link copies each payload (one allocation) and records it; the
		// player itself adds none.
		if a > 2 {
			t.Fatalf("%v allocations per frame", a)
		}
	})
}
