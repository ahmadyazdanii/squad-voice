package server

import (
	"slices"
	"squadvoice/internal/client"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/udpsock"
)

// Helpers of the music tests.

func musicOn(epoch uint8) []byte {
	return appendMusicState(proto.MusicState{Flags: proto.MusicActive, Epoch: epoch, Quality: proto.MusicNormal, App: "Spotify"})
}

func musicOff(epoch uint8) []byte { return appendMusicState(proto.MusicState{Epoch: epoch}) }

func (c *sclient) sendMusic(epoch uint8, seq uint16, flags uint8, opus []byte) {
	c.send(appendMusicAudioC2S(proto.MusicAudioHeader{Epoch: epoch, Seq: seq, TS: uint32(seq) * 20, Flags: flags}, opus))
}

// musicSeqs returns the sequence numbers of the MusicAudioS2C payloads received.
func (c *sclient) musicSeqs() []uint16 {
	var out []uint16
	for _, p := range c.find(proto.MsgMusicAudioS2C, nil) {
		if _, h, _, err := parseMusicAudioS2C(p); err == nil {
			out = append(out, h.Seq)
		}
	}
	return out
}

// listen sets the PingMusic bit (and the deafened bit) of the client's pings.
func (c *sclient) listen(on, deaf bool) {
	c.mu.Lock()
	c.state = 0
	if on {
		c.state |= proto.PingMusic
	}
	if deaf {
		c.state |= proto.PingDeafened
	}
	c.mu.Unlock()
}

// startMusic announces music and keeps refreshing it.
func (c *sclient) startMusic(t *testing.T, h *host, epoch uint8) {
	t.Helper()
	c.keepSending(musicOn(epoch))
	until(t, "music started", func() bool {
		st := h.srv.MusicStatus()
		return st.Active && st.Player == c.uid
	})
}

// waitMusicCaps waits until the newest Caps says whether the user may play and why.
func (c *sclient) waitMusicCaps(t *testing.T, may bool, reason uint8) {
	t.Helper()
	settled(t, "music caps", func() bool {
		cp, ok := c.lastCaps()
		return ok && cp.Bits&proto.CapMusic != 0 && (cp.Bits&proto.CapMayMusic != 0) == may && (may || cp.MusicReason() == reason)
	})
}

func (c *sclient) lastInfo() (proto.MusicInfo, bool) {
	l := c.find(proto.MsgMusicInfo, nil)
	if len(l) == 0 {
		return proto.MusicInfo{}, false
	}
	in, err := parseMusicInfo(l[len(l)-1])
	return in, err == nil
}

// waitListening waits until the server knows whether c listens (a ping carries it).
func (h *host) waitListening(t *testing.T, c *sclient, want bool) {
	t.Helper()
	sc := h.sessOf(t, c.uid)
	advanceUntil(t, keepEvery, 10*time.Millisecond, "listen bit within one ping interval", func() bool { return sc.musicListen.Load() == want })
}

// waitDeaf waits until the server knows whether c is deafened.
func (h *host) waitDeaf(t *testing.T, c *sclient, want bool) {
	t.Helper()
	sc := h.sessOf(t, c.uid)
	advanceUntil(t, keepEvery, 10*time.Millisecond, "deaf bit within one ping interval", func() bool { return sc.deaf.Load() == want })
}

// musicRoom is a host with a player and listeners that hear the music.
func musicRoom(t *testing.T, listeners int) (h *host, player *sclient, ls []*sclient) {
	t.Helper()
	h = newHost(t, hostOpts{})
	player = h.shareMember(t)
	for i := 0; i < listeners; i++ {
		l := h.shareMember(t)
		l.listen(true, false)
		ls = append(ls, l)
	}
	player.listen(true, false)
	for _, c := range append(ls, player) {
		h.waitListening(t, c, true)
	}
	return h, player, ls
}

func TestMusicRelayRules(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, ls := musicRoom(t, 1)
		b := ls[0]
		deaf, old := h.shareMember(t), h.shareMember(t)
		deaf.listen(true, true) // deafened: hears nothing
		h.waitDeaf(t, deaf, true)
		// old never says it listens (a client from before music)
		a.startMusic(t, h, 4)
		for seq := uint16(1); seq <= 5; seq++ {
			fl := uint8(0)
			if seq == 5 {
				fl = proto.MusicDTX
			}
			a.sendMusic(4, seq, fl, opusOf(seq, 200+int(seq)))
		}
		settled(t, "music at the listener", func() bool { return len(b.musicSeqs()) == 5 })
		settle()
		if got := b.musicSeqs(); !slices.Equal(got, []uint16{1, 2, 3, 4, 5}) {
			t.Fatalf("order %v", got)
		}
		for _, c := range []*sclient{a, deaf, old} {
			if c.count(proto.MsgMusicAudioS2C) != 0 {
				t.Fatalf("music reached the player, a deafened user or a client that does not listen (uid %d)", c.uid)
			}
		}
		for _, p := range b.find(proto.MsgMusicAudioS2C, nil) {
			player, hd, opus, err := parseMusicAudioS2C(p)
			if err != nil || player != a.uid || hd.Epoch != 4 || hd.TS != uint32(hd.Seq)*20 || len(opus) != 200+int(hd.Seq) || (hd.Seq == 5) != hd.DTX() {
				t.Fatalf("relayed %d %+v %v", player, hd, err)
			}
		}
		if st := h.srv.MusicStatus(); st.Listeners != 1 || st.Player != a.uid {
			t.Fatalf("status %+v", st)
		}
		// A listener who is deafened later stops getting music, one who stops
		// listening too (the Music player is muted for them).
		b.listen(true, true)
		h.waitDeaf(t, b, true)
		b.clear()
		a.sendMusic(4, 6, 0, opusOf(6, 100))
		settle()
		if b.count(proto.MsgMusicAudioS2C) != 0 {
			t.Fatal("music reached a user who became deaf")
		}
		b.listen(false, false)
		h.waitListening(t, b, false)
		a.sendMusic(4, 7, 0, opusOf(7, 100))
		settle()
		if b.count(proto.MsgMusicAudioS2C) != 0 {
			t.Fatal("music reached a user who muted the Music player")
		}
	})
}

func TestMusicDropRules(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, ls := musicRoom(t, 1)
		b, w := h.shareMember(t), ls[0]
		b.sendMusic(7, 1, 0, opusOf(1, 100)) // b does not play
		a.sendMusic(7, 2, 0, opusOf(2, 100)) // a does not play yet
		settle()
		a.startMusic(t, h, 7)
		a.sendMusic(6, 3, 0, opusOf(3, 100)) // stale epoch
		a.sendMusic(8, 4, 0, opusOf(4, 100)) // future epoch
		b.sendMusic(7, 5, 0, opusOf(5, 100)) // not the player
		settle()
		if n := len(w.musicSeqs()); n != 0 {
			t.Fatalf("%d bad packets relayed", n)
		}
		a.sendMusic(7, 6, 0, opusOf(6, 100))
		settled(t, "good packet", func() bool { return slices.Equal(w.musicSeqs(), []uint16{6}) })
		a.send(appendMusicAudioC2S(proto.MusicAudioHeader{Epoch: 7, Seq: 7}, nil))
		a.send(appendMusicAudioC2S(proto.MusicAudioHeader{Epoch: 7, Seq: 8}, make([]byte, proto.MaxMusicAudio+1)))
		a.sendMusic(7, 6, 0, opusOf(6, 100)) // a duplicate
		settle()
		if n := len(w.musicSeqs()); n != 1 {
			t.Fatalf("malformed packets or a duplicate relayed: %v", w.musicSeqs())
		}
	})
}

func TestMusicSingleStream(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, ls := musicRoom(t, 1)
		b, w := h.shareMember(t), ls[0]
		b.waitMusicCaps(t, true, 0)
		a.startMusic(t, h, 1)
		b.waitMusicCaps(t, false, proto.MusicBusy)
		// b tries anyway: refused, told why, and its audio goes nowhere.
		b.keepSending(musicOn(2))
		settle()
		b.sendMusic(2, 1, 0, opusOf(1, 100))
		a.sendMusic(1, 1, 0, opusOf(9, 100))
		settled(t, "a's frame", func() bool { return len(w.musicSeqs()) == 1 })
		settle()
		if st := h.srv.MusicStatus(); st.Player != a.uid {
			t.Fatalf("the second player took over: %+v", st)
		}
		if got := w.musicSeqs(); len(got) != 1 {
			t.Fatalf("frames %v", got)
		}
		// Everybody is told who plays.
		for _, c := range []*sclient{a, b, w} {
			c := c
			until(t, "music info", func() bool {
				in, ok := c.lastInfo()
				return ok && in.Active() && in.Player == a.uid && in.App == "Spotify" && in.Epoch == 1 && in.Quality == proto.MusicNormal
			})
		}
		// When a stops, b may play.
		a.dropKeep()
		a.send(musicOff(1))
		b.waitMusicCaps(t, true, 0)
		b.dropKeep()
		b.startMusic(t, h, 3)
	})
}

func TestMusicPolicyAndStop(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, ls := musicRoom(t, 1)
		w := ls[0]
		a.startMusic(t, h, 1)
		h.srv.SetMusicPolicy(MusicPolicyHostOnly)
		if h.srv.MusicPolicy() != MusicPolicyHostOnly {
			t.Fatal("policy not set")
		}
		until(t, "stopped by policy", func() bool { return !h.srv.MusicStatus().Active })
		a.waitMusicCaps(t, false, proto.MusicNotAllowed)
		// a's refreshes are refused and its frames dropped.
		settle()
		a.sendMusic(1, 1, 0, opusOf(1, 100))
		settle()
		if h.srv.MusicStatus().Active || len(w.musicSeqs()) != 0 {
			t.Fatal("music played against the policy")
		}
		h.srv.SetMusicPolicy(MusicPolicyNobody)
		h.srv.SetMusicPolicy(MusicPolicyEveryone)
		a.waitMusicCaps(t, true, 0)
		a.startMusic(t, h, 2)

		// The host stops the music: the stop is sticky until the player says stop.
		if err := h.srv.StopMusic(a.uid); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.StopMusic(200); err != ErrNotFound {
			t.Fatalf("unknown user: %v", err)
		}
		until(t, "stopped by host", func() bool { return !h.srv.MusicStatus().Active })
		a.waitMusicCaps(t, false, proto.MusicStoppedByHost)
		settle()
		if h.srv.MusicStatus().Active {
			t.Fatal("the refresh of the stopped player restarted the music")
		}
		a.dropKeep()
		a.send(musicOff(2))
		a.waitMusicCaps(t, true, 0)
		// Everybody learns that it ended.
		until(t, "inactive info", func() bool {
			in, ok := w.lastInfo()
			return ok && !in.Active()
		})
		a.startMusic(t, h, 3)

		// A server-muted user cannot play, and muting stops the music.
		if err := h.srv.SetServerMuted(a.uid, true); err != nil {
			t.Fatal(err)
		}
		until(t, "stopped by mute", func() bool { return !h.srv.MusicStatus().Active })
		a.waitMusicCaps(t, false, proto.MusicServerMuted)
	})
}

func TestMusicHostOnlyPolicy(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, _ := musicRoom(t, 0)
		h.srv.SetMusicPolicy(MusicPolicyHostOnly)
		a.waitMusicCaps(t, false, proto.MusicNotAllowed)
		a.keepSending(musicOn(1))
		settle()
		if h.srv.MusicStatus().Active {
			t.Fatal("a guest played under the host-only policy")
		}
	})
}

func TestMusicExpires(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, ls := musicRoom(t, 1)
		a.startMusic(t, h, 1)
		a.sendMusic(1, 1, 0, opusOf(1, 100))
		settled(t, "frame", func() bool { return len(ls[0].musicSeqs()) == 1 })
		a.dropKeep() // no more refreshes; the last one was at most keepEvery ago
		advance(musicExpiry - keepEvery - 100*time.Millisecond)
		if !h.srv.MusicStatus().Active {
			t.Fatal("the stream expired before its expiry time")
		}
		advanceUntil(t, keepEvery+500*time.Millisecond, 10*time.Millisecond, "expiry", func() bool { return !h.srv.MusicStatus().Active })
		a.sendMusic(1, 2, 0, opusOf(2, 100))
		settle()
		if len(ls[0].musicSeqs()) != 1 {
			t.Fatal("a frame of an expired stream was relayed")
		}
	})
}

func TestMusicStopsWhenThePlayerLeaves(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, _ := musicRoom(t, 1)
		a.startMusic(t, h, 1)
		a.send(proto.AppendBye(nil, proto.ByeLeave))
		until(t, "stopped", func() bool { return !h.srv.MusicStatus().Active })
	})
}

func metaText(epoch, ver uint8, title, artist string, chunks uint8, artLen uint16) []byte {
	return appendMusicMeta(proto.MusicMeta{Epoch: epoch, Version: ver, Kind: proto.MetaText, Title: title, Artist: artist, ArtChunks: chunks, ArtLen: artLen})
}

func metaArt(epoch, ver uint8, idx, count uint8, data []byte) []byte {
	return appendMusicMeta(proto.MusicMeta{Epoch: epoch, Version: ver, Kind: proto.MetaArt, ArtIdx: idx, ArtChunks: count, Data: data})
}

func (c *sclient) metas() []proto.MusicMeta {
	var out []proto.MusicMeta
	for _, p := range c.find(proto.MsgMusicMetaS2C, nil) {
		if m, err := parseMusicMetaS2C(p); err == nil {
			out = append(out, m)
		}
	}
	return out
}

func TestMusicMetaRelayAndLateJoiner(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, ls := musicRoom(t, 1)
		w := ls[0]
		a.startMusic(t, h, 2)
		art := opusOf(1, 1500) // any bytes: the server does not look into the picture
		a.send(metaText(2, 1, "A Song‮", "The Band", 2, 1500))
		a.send(metaArt(2, 1, 0, 2, art[:1000]))
		a.send(metaArt(2, 1, 1, 2, art[1000:]))
		until(t, "meta at the listener", func() bool { return len(w.metas()) >= 3 })
		ms := w.metas()
		if ms[0].Kind != proto.MetaText || ms[0].Title != "A Song" || ms[0].Artist != "The Band" || ms[0].ArtChunks != 2 || ms[0].ArtLen != 1500 {
			t.Fatalf("text %+v", ms[0])
		}
		if a.count(proto.MsgMusicMetaS2C) != 0 {
			t.Fatal("meta went back to the player")
		}
		// Dropped: wrong epoch, not the player, art without a track version, a duplicate.
		b := h.shareMember(t)
		b.send(metaText(2, 9, "evil", "x", 0, 0))
		a.send(metaText(5, 2, "wrong epoch", "x", 0, 0))
		a.send(metaArt(2, 7, 0, 1, []byte{1}))
		settle()
		for _, m := range w.metas() {
			if m.Title == "evil" || m.Title == "wrong epoch" || m.Version == 7 {
				t.Fatalf("relayed %+v", m)
			}
		}
		// A late joiner gets the cached track data of the current track.
		late := h.shareMember(t)
		until(t, "late joiner gets the track", func() bool {
			ms := late.metas()
			return len(ms) >= 3 && ms[0].Title == "A Song"
		})
		var gotArt []byte
		chunks := map[uint8][]byte{}
		for _, m := range late.metas() {
			if m.Kind == proto.MetaArt {
				chunks[m.ArtIdx] = m.Data
			}
		}
		gotArt = append(append(gotArt, chunks[0]...), chunks[1]...)
		if string(gotArt) != string(art) {
			t.Fatalf("art of the late joiner: %d bytes", len(gotArt))
		}
		// A new track replaces the cache: a later joiner gets only the new one.
		a.send(metaText(2, 2, "Next", "Other", 0, 0))
		until(t, "new track", func() bool {
			ms := w.metas()
			return ms[len(ms)-1].Title == "Next"
		})
		later := h.shareMember(t)
		until(t, "later joiner", func() bool { return len(later.metas()) >= 1 })
		settle()
		if ms := later.metas(); ms[0].Title != "Next" || slices.ContainsFunc(ms, func(m proto.MusicMeta) bool { return m.Kind == proto.MetaArt }) {
			t.Fatalf("later joiner got %+v", ms)
		}
		// The data is sent once more to everyone shortly after the change.
		advanceUntil(t, musicMetaRepeat+500*time.Millisecond, 10*time.Millisecond, "the repeat of the track data", func() bool {
			n := 0
			for _, m := range w.metas() {
				if m.Title == "Next" {
					n++
				}
			}
			return n >= 2
		})
	})
}

func TestMusicMetaRateLimit(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, ls := musicRoom(t, 1)
		a.startMusic(t, h, 1)
		for v := 0; v < 40; v++ {
			a.send(metaText(1, uint8(v), "t", "a", 0, 0))
		}
		advance(250 * time.Millisecond)
		n := 0
		for _, m := range ls[0].metas() {
			if m.Kind == proto.MetaText {
				n++
			}
		}
		// All 40 arrive in the same instant: exactly the burst of 4 gets through.
		if n != int(musicMetaBurst) {
			t.Fatalf("%d of 40 text messages relayed, want exactly the burst of %d", n, int(musicMetaBurst))
		}
	})
}

func TestMusicNackServedToTheRequesterOnly(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, ls := musicRoom(t, 2)
		w1, w2 := ls[0], ls[1]
		a.startMusic(t, h, 1)
		for seq := uint16(1); seq <= 10; seq++ {
			a.sendMusic(1, seq, 0, opusOf(seq, 100))
		}
		settled(t, "frames", func() bool { return len(w1.musicSeqs()) == 10 && len(w2.musicSeqs()) == 10 })
		w1.clear()
		w2.clear()
		w1.send(proto.AppendMusicNack(nil, proto.MusicNack{Epoch: 1, Seqs: []uint16{3, 4, 999}}))
		settled(t, "repair", func() bool { return slices.Equal(w1.musicSeqs(), []uint16{3, 4}) })
		settle()
		if len(w2.musicSeqs()) != 0 || a.count(proto.MsgMusicAudioS2C) != 0 {
			t.Fatal("a repair reached someone who did not ask")
		}
		for _, p := range w1.find(proto.MsgMusicAudioS2C, nil) {
			_, hd, opus, _ := parseMusicAudioS2C(p)
			if string(opus) != string(opusOf(hd.Seq, 100)) {
				t.Fatal("repaired frame differs")
			}
		}
		// Wrong epoch, and a user who does not listen: nothing.
		w1.clear()
		w1.send(proto.AppendMusicNack(nil, proto.MusicNack{Epoch: 9, Seqs: []uint16{3}}))
		b := h.shareMember(t)
		b.send(proto.AppendMusicNack(nil, proto.MusicNack{Epoch: 1, Seqs: []uint16{3}}))
		a.send(proto.AppendMusicNack(nil, proto.MusicNack{Epoch: 1, Seqs: []uint16{3}}))
		settle()
		if len(w1.musicSeqs()) != 0 || b.count(proto.MsgMusicAudioS2C) != 0 || a.count(proto.MsgMusicAudioS2C) != 0 {
			t.Fatal("served a request it should refuse")
		}
		// Frames older than the repair window are not served.
		for seq := uint16(11); seq <= 11+musicRepairWindow+5; seq++ {
			a.sendMusic(1, seq, 0, opusOf(seq, 20))
			advance(12 * time.Millisecond)
		}
		until(t, "all frames", func() bool { return len(w1.musicSeqs()) >= musicRepairWindow })
		w1.clear()
		w1.send(proto.AppendMusicNack(nil, proto.MusicNack{Epoch: 1, Seqs: []uint16{2, 3}}))
		settle()
		if len(w1.musicSeqs()) != 0 {
			t.Fatalf("served frames beyond the window: %v", w1.musicSeqs())
		}
	})
}

func TestMusicUplinkNackAndRepairRelayedToEveryone(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, ls := musicRoom(t, 2)
		w1, w2 := ls[0], ls[1]
		a.startMusic(t, h, 3)
		for _, seq := range []uint16{1, 2, 4, 5} { // 3 is lost on the uplink
			a.sendMusic(3, seq, 0, opusOf(seq, 100))
		}
		settled(t, "NACK to the player", func() bool {
			for _, p := range a.find(proto.MsgMusicNack, nil) {
				var s [proto.MaxMusicNacks]uint16
				if n, err := proto.ParseMusicNack(p, s[:0]); err == nil && n.Epoch == 3 && slices.Equal(n.Seqs, []uint16{3}) {
					return true
				}
			}
			return false
		})
		a.sendMusic(3, 3, 0, opusOf(3, 100)) // the player's repair
		settled(t, "repair relayed to both", func() bool {
			return slices.Contains(w1.musicSeqs(), 3) && slices.Contains(w2.musicSeqs(), 3)
		})
		if n := len(w1.musicSeqs()); n != 5 {
			t.Fatalf("listener got %v", w1.musicSeqs())
		}
		// A frame nobody lost is asked for once or twice at most, then forgotten.
		a.clear()
		a.sendMusic(3, 8, 0, opusOf(8, 100)) // 6 and 7 are missing
		advance(600 * time.Millisecond)
		nn := 0
		for _, p := range a.find(proto.MsgMusicNack, nil) {
			var s [proto.MaxMusicNacks]uint16
			n, _ := proto.ParseMusicNack(p, s[:0])
			nn += len(n.Seqs)
		}
		if nn == 0 || nn > 4 {
			t.Fatalf("%d numbers asked for 2 holes", nn)
		}
	})
}

func TestMusicRateLimit(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, ls := musicRoom(t, 1)
		a.startMusic(t, h, 1)
		for seq := uint16(1); seq <= 300; seq++ {
			a.sendMusic(1, seq, 0, opusOf(seq, 50))
		}
		advance(250 * time.Millisecond) // the pacer's tick sends the priority lane
		// All 300 arrive in the same instant: exactly the burst gets through.
		if n := len(ls[0].musicSeqs()); n != audioBurst {
			t.Fatalf("%d of 300 packets relayed, want exactly the burst of %d", n, int(audioBurst))
		}
		// 50 packets per second are never limited.
		h2, a2, ls2 := musicRoom(t, 1)
		a2.startMusic(t, h2, 1)
		start := time.Now()
		for i := 0; i < 100; i++ {
			a2.sendMusic(1, uint16(i+1), 0, opusOf(uint16(i), 100))
			advance(time.Until(start.Add(time.Duration(i+1) * 20 * time.Millisecond)))
		}
		until(t, "all", func() bool { return len(ls2[0].musicSeqs()) == 100 })
	})
}

// Music overtakes queued video, like share sound.
func TestMusicOvertakesQueuedVideo(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, ls := musicRoom(t, 1)
		w := ls[0]
		v := h.shareMember(t)
		h.srv.SetShareUploadLimit(600)
		v.startShare(t, h, 5)
		w.watch(t, h, v)
		a.startMusic(t, h, 1)
		const nVideo = 60
		for seq := uint16(1); seq <= nVideo; seq++ {
			v.sendVideo(5, seq, 1000, proto.VideoKeyframe)
		}
		advance(100 * time.Millisecond)
		if got := len(w.videoSeqs(false)); got >= nVideo-10 {
			t.Fatalf("test needs a backlog, but %d video packets are already out", got)
		}
		for seq := uint16(1); seq <= 5; seq++ {
			a.sendMusic(1, seq, 0, opusOf(seq, 200))
		}
		settled(t, "music ahead of the video", func() bool { return len(w.musicSeqs()) == 5 })
		if got := len(w.videoSeqs(false)); got >= nVideo {
			t.Fatalf("the video (%d) was done before the music arrived", got)
		}
	})
}

// Music is counted as music traffic in the meter, on the way in and out, to the
// byte: payload plus 25 bytes of datagram header and tag plus 28 of IP and UDP.
func TestMusicCountsAsMusicTrafficInTheMeter(t *testing.T) {
	bubble(t, func(t *testing.T) {
		sm := &udpsock.Meter{}
		k1, k2 := kp(t), kp(t)
		h := newHost(t, hostOpts{meter: sm})
		h.mem.Add(k1.Public, "player", time.Now())
		h.mem.Add(k2.Public, "listener", time.Now())
		srv := h.srv
		var heard atomic.Int32
		mk := func(k proto.Keypair, name string, listen bool) *client.Session {
			c := client.New(client.Config{Key: k, Name: name, Bind4: "0.0.0.0:0", Network: device(t),
				OnMusicAudio: func(uint8, proto.MusicAudioHeader, []byte) { heard.Add(1) }})
			t.Cleanup(c.Close)
			c.SetMusicListen(listen)
			if err := c.ConnectRoom(h.room()); err != nil {
				t.Fatal(err)
			}
			waitState(t, c, client.StateConnected)
			return c
		}
		player, listener := mk(k1, "player", false), mk(k2, "listener", true)
		st := proto.MusicState{Flags: proto.MusicActive, Epoch: 3, Quality: proto.MusicNormal, App: "Spotify"}
		advanceUntil(t, 5*time.Second, 100*time.Millisecond, "music", func() bool {
			_ = player.SendMusicState(st)
			s := srv.MusicStatus()
			return s.Active && s.Listeners == 1
		})
		advance(300 * time.Millisecond)
		mu0, md0 := sm.MusicTotals()
		opus := make([]byte, 200)
		const n = 20
		for i := 0; i < n; i++ {
			pl := proto.AppendMusicAudioC2S(nil, proto.MusicAudioHeader{Epoch: 3, Seq: uint16(i), TS: uint32(i * 20)}, opus)
			if err := player.SendMusicAudioPayload(pl); err != nil {
				t.Fatal(err)
			}
			advance(20 * time.Millisecond)
		}
		const wireIn = (proto.MusicAudioWireC2SHeaderLen + proto.SealedOverhead + proto.MusicAudioInnerLen + 200) + 25 + 28
		const wireOut = (proto.MusicAudioWireS2CHeaderLen + proto.SealedOverhead + proto.MusicAudioInnerLen + 200) + 25 + 28
		settle()
		mu, md := sm.MusicTotals()
		if md-md0 != n*wireIn || mu-mu0 != n*wireOut {
			t.Fatalf("the server counted %d bytes in and %d out for %d frames, want %d and %d", md-md0, mu-mu0, n, n*wireIn, n*wireOut)
		}
		if got := heard.Load(); got != n {
			t.Fatalf("listener heard %d of %d frames", got, n)
		}
		if tu, td := sm.Totals(); mu > tu || md > td {
			t.Fatalf("the music part (%d/%d) is more than the total (%d/%d)", mu, md, tu, td)
		}
		if up, _ := player.MusicBytes(); up != n*wireIn {
			t.Fatalf("player counted %d bytes, want %d", up, n*wireIn)
		}
		if _, down := listener.MusicBytes(); down != n*wireOut {
			t.Fatalf("listener counted %d bytes, want %d", down, n*wireOut)
		}
	})
}

// A player's MusicState (the refresh that keeps its stream alive, and the stop)
// has its own bucket. A client that pings as fast as the control bucket refills
// keeps that bucket empty, and the state used to be dropped for as long as that
// went on: the music never started, or never stopped.
func TestMusicStateHasItsOwnBucket(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, _ := musicRoom(t, 1)
		sc := h.sessOf(t, a.uid)
		// The control bucket as a steady stream of pings leaves it: empty, and
		// refilled only as fast as the next ping takes the token.
		sc.cl.mu.Lock()
		sc.cl.tokens, sc.cl.last = 0, time.Now().Add(time.Hour).UnixNano()
		sc.cl.mu.Unlock()
		a.keepSending(musicOn(1))
		until(t, "music starts while the control bucket is empty", func() bool {
			st := h.srv.MusicStatus()
			return st.Active && st.Player == a.uid
		})
		a.dropKeep()
		a.send(musicOff(1))
		until(t, "music stops while the control bucket is empty", func() bool { return !h.srv.MusicStatus().Active })
	})
}

func TestMusicMetaRepeatFillsAMissingChunk(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, ls := musicRoom(t, 1)
		w := ls[0]
		a.startMusic(t, h, 2)
		art := opusOf(1, 1500)
		// The first send lost chunk 1 on the way to the server.
		a.send(metaText(2, 1, "Song", "Band", 2, 1500))
		a.send(metaArt(2, 1, 0, 2, art[:1000]))
		until(t, "text and chunk 0", func() bool { return len(w.metas()) >= 2 })
		// The player's repeat: text and chunks again, all of the same version.
		a.send(metaText(2, 1, "Song", "Band", 2, 1500))
		a.send(metaArt(2, 1, 0, 2, art[:1000]))
		a.send(metaArt(2, 1, 1, 2, art[1000:]))
		until(t, "chunk 1 relayed", func() bool {
			for _, m := range w.metas() {
				if m.Kind == proto.MetaArt && m.ArtIdx == 1 {
					return true
				}
			}
			return false
		})
		// A late repeat of an older track does not replace the current one.
		a.send(metaText(2, 2, "Next", "Other", 0, 0))
		until(t, "next track", func() bool {
			ms := w.metas()
			return ms[len(ms)-1].Title == "Next"
		})
		a.send(metaText(2, 1, "Song", "Band", 2, 1500))
		settle()
		if ms := w.metas(); ms[len(ms)-1].Title != "Next" {
			t.Fatalf("an older repeat replaced the track: %+v", ms[len(ms)-1])
		}
		if late := h.shareMember(t); true {
			until(t, "late joiner", func() bool { return len(late.metas()) >= 1 })
			if late.metas()[0].Title != "Next" {
				t.Fatal("the cache went back to an older track")
			}
		}
	})
}

func TestMusicMetaRepeatScheduleStaysWithinTheLimits(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, ls := musicRoom(t, 1)
		w := ls[0]
		a.startMusic(t, h, 2)
		art := opusOf(1, 12000)
		n := 12
		send := func() {
			a.send(metaText(2, 1, "Song", "Band", uint8(n), 12000))
			for i := 0; i < n; i++ {
				a.send(metaArt(2, 1, uint8(i), uint8(n), art[i*1000:(i+1)*1000]))
				advance(40 * time.Millisecond) // the player's pace
			}
		}
		send()
		send() // a full repeat right after: nothing may be lost or flood
		until(t, "all chunks", func() bool {
			got := map[uint8]bool{}
			for _, m := range w.metas() {
				if m.Kind == proto.MetaArt {
					got[m.ArtIdx] = true
				}
			}
			return len(got) == n
		})
		settle()
		if c := len(w.metas()); c > 2*(n+1) {
			t.Fatalf("%d meta messages for 2 sends of %d chunks", c, n)
		}
	})
}

func (c *sclient) textMetas() int {
	n := 0
	for _, m := range c.metas() {
		if m.Kind == proto.MetaText {
			n++
		}
	}
	return n
}

// The player seals its repeats with its newest key, which a member who joined
// since can open: the first copies of a new key epoch go on at once, not after
// the rate limit; a copy under an older key never replaces a newer one.
func TestMusicMetaRekeyedCopiesAreForwardedAtOnce(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, ls := musicRoom(t, 1)
		w := ls[0]
		a.startMusic(t, h, 2)
		txt := proto.MusicMeta{Epoch: 2, Version: 1, Kind: proto.MetaText, Title: "A Song", Artist: "The Band"}
		// copies counts the text copies w got that are sealed under key epoch ke.
		// Counting per key epoch matters: the first copy can arrive twice, because
		// the relay of a new track and the catch-up for members who lack it may both
		// send it (a harmless duplicate).
		copies := func(ke uint32) int {
			n := 0
			for _, p := range w.find(proto.MsgMusicMetaS2C, nil) {
				if _, m, err := proto.ParseMusicMetaWireS2C(p); err == nil && m.Kind == proto.MetaText && m.KeyEpoch == ke {
					n++
				}
			}
			return n
		}
		// refill lets the player's own message limit recover, so that what is held
		// back below is held back by the rule under test and not by that limit.
		refill := func() { advance(time.Duration(1.5 / musicMetaRate * float64(time.Second))) }

		start := time.Now()
		a.send(appendMusicMetaKE(txt, 1))
		until(t, "first copy", func() bool { return copies(1) >= 1 })
		for i := 0; i < musicRekeyForwards; i++ {
			a.send(appendMusicMetaKE(txt, 2))
		}
		until(t, "three copies of the new key epoch", func() bool { return copies(2) >= musicRekeyForwards })
		// A fourth copy of the same key epoch waits. The server repeats new track
		// data once by itself after musicMetaRepeat; on a slow machine that repeat
		// falls inside this test and is one more.
		refill()
		a.send(appendMusicMetaKE(txt, 2))
		settle()
		n, most := copies(2), musicRekeyForwards
		if time.Since(start) >= musicMetaRepeat {
			most++
		}
		if n > most {
			t.Fatalf("%d copies forwarded, the fourth of a key epoch should wait", n)
		}
		// An older key epoch does not replace the cached copy, and is not forwarded.
		refill()
		old := copies(1)
		a.send(appendMusicMetaKE(txt, 1))
		settle()
		if n := copies(1); n != old {
			t.Fatalf("a copy under an older key epoch was forwarded (%d, had %d)", n, old)
		}
		// A late joiner gets the newest copy from the cache.
		late := h.shareMember(t)
		until(t, "late joiner", func() bool { return late.textMetas() >= 1 })
		for _, p := range late.find(proto.MsgMusicMetaS2C, nil) {
			_, wm, err := proto.ParseMusicMetaWireS2C(p)
			if err != nil || wm.KeyEpoch != 2 {
				t.Fatalf("the late joiner was sent a copy of key epoch %d (%v)", wm.KeyEpoch, err)
			}
		}
	})
}
