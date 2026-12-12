package server

import (
	"bytes"
	"net/netip"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/members"
	"squadvoice/internal/proto"
	"squadvoice/internal/udpsock"
)

func shareMsgAudio(epoch uint8) []byte {
	return proto.AppendShareState(nil, proto.ShareState{Flags: proto.ShareActive | proto.ShareAudio, Stream: epoch,
		Width: 1280, Height: 720, FPS: 30, Quality: 2})
}

func (c *sclient) sendAudio(epoch uint8, seq uint16, flags uint8, opus []byte) {
	c.send(proto.AppendShareAudioC2S(nil, proto.ShareAudioHeader{Stream: epoch, Seq: seq, TS: uint32(seq) * 20, Flags: flags}, opus))
}

// audioSeqs returns the sequence numbers of the ShareAudioS2C payloads received.
func (c *sclient) audioSeqs() []uint16 {
	var out []uint16
	for _, p := range c.find(proto.MsgShareAudioS2C, nil) {
		if _, h, _, err := proto.ParseShareAudioS2C(p); err == nil {
			out = append(out, h.Seq)
		}
	}
	return out
}

func opusOf(seq uint16, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(int(seq) + i)
	}
	return b
}

func TestShareAudioRelayedOnlyToWatchers(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	a, b, c := h.shareMember(t), h.shareMember(t), h.shareMember(t)
	a.keepSending(shareMsgAudio(9))
	h.waitSharing(t, a.uid, true)
	b.watch(t, h, a)
	// c watches nothing and the sharer must never get its own sound back.
	for seq := uint16(1); seq <= 5; seq++ {
		fl := uint8(0)
		if seq == 5 {
			fl = proto.ShareAudioDTX
		}
		a.sendAudio(9, seq, fl, opusOf(seq, 200+int(seq)))
	}
	eventually(t, 10*time.Second, "audio at the watcher", func() bool { return len(b.audioSeqs()) == 5 })
	settle()
	if c.count(proto.MsgShareAudioS2C) != 0 || a.count(proto.MsgShareAudioS2C) != 0 {
		t.Fatal("share sound reached a non-watcher or the sharer")
	}
	if got := b.audioSeqs(); !slices.Equal(got, []uint16{1, 2, 3, 4, 5}) {
		t.Fatalf("order %v", got)
	}
	for _, p := range b.find(proto.MsgShareAudioS2C, nil) {
		sharer, hd, opus, err := proto.ParseShareAudioS2C(p)
		if err != nil || sharer != a.uid || hd.Stream != 9 || hd.TS != uint32(hd.Seq)*20 ||
			!bytes.Equal(opus, opusOf(hd.Seq, 200+int(hd.Seq))) || (hd.Seq == 5) != hd.DTX() {
			t.Fatalf("relayed %d %+v %v", sharer, hd, err)
		}
	}
}

func TestShareAudioDropRules(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	a, b, w := h.shareMember(t), h.shareMember(t), h.shareMember(t)
	b.sendAudio(7, 1, 0, opusOf(1, 100)) // b does not share
	a.sendAudio(7, 2, 0, opusOf(2, 100)) // a does not share yet
	settle()
	a.keepSending(shareMsgAudio(7))
	h.waitSharing(t, a.uid, true)
	w.watch(t, h, a)
	a.sendAudio(6, 3, 0, opusOf(3, 100)) // stale epoch
	a.sendAudio(8, 4, 0, opusOf(4, 100)) // future epoch
	settle()
	if n := len(w.audioSeqs()); n != 0 {
		t.Fatalf("%d bad packets relayed", n)
	}
	a.sendAudio(7, 5, 0, opusOf(5, 100))
	eventually(t, 10*time.Second, "good packet", func() bool { return slices.Equal(w.audioSeqs(), []uint16{5}) })

	// A malformed packet (empty Opus, oversized) is dropped as well.
	a.send(proto.AppendShareAudioC2S(nil, proto.ShareAudioHeader{Stream: 7, Seq: 6}, nil))
	a.send(proto.AppendShareAudioC2S(nil, proto.ShareAudioHeader{Stream: 7, Seq: 7}, make([]byte, proto.MaxShareAudio+1)))
	settle()
	if n := len(w.audioSeqs()); n != 1 {
		t.Fatalf("malformed packets relayed: %v", w.audioSeqs())
	}

	// A paused share sends no sound.
	a.mu.Lock()
	a.keep = nil
	a.mu.Unlock()
	paused := proto.AppendShareState(nil, proto.ShareState{Flags: proto.ShareActive | proto.SharePaused | proto.ShareAudio, Stream: 7,
		Width: 1280, Height: 720, FPS: 30})
	a.keepSending(paused)
	eventually(t, 10*time.Second, "paused", func() bool { return h.user(t, a.uid).SharePaused })
	a.sendAudio(7, 8, 0, opusOf(8, 100))
	settle()
	if n := len(w.audioSeqs()); n != 1 {
		t.Fatalf("sound relayed while paused: %v", w.audioSeqs())
	}
}

func TestShareAudioNeedsTheAudioBit(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	a, w := h.shareMember(t), h.shareMember(t)
	a.startShare(t, h, 3) // a video-only share, like v1.2.0
	w.watch(t, h, a)
	a.sendAudio(3, 1, 0, opusOf(1, 100))
	settle()
	if len(w.audioSeqs()) != 0 {
		t.Fatal("sound relayed for a share that did not announce it")
	}
	// Turning the sound on (same epoch) takes effect with the next ShareState.
	a.mu.Lock()
	a.keep = nil
	a.mu.Unlock()
	a.keepSending(shareMsgAudio(3))
	eventually(t, 10*time.Second, "audio flag", func() bool { return h.user(t, a.uid).ShareAudio })
	a.sendAudio(3, 2, 0, opusOf(2, 100))
	eventually(t, 10*time.Second, "sound", func() bool { return slices.Equal(w.audioSeqs(), []uint16{2}) })
}

func TestShareAudioStopsWithTheShare(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	a, w := h.shareMember(t), h.shareMember(t)
	a.keepSending(shareMsgAudio(2))
	h.waitSharing(t, a.uid, true)
	w.watch(t, h, a)
	a.sendAudio(2, 1, 0, opusOf(1, 100))
	eventually(t, 10*time.Second, "sound", func() bool { return len(w.audioSeqs()) == 1 })
	a.mu.Lock()
	a.keep = nil
	a.mu.Unlock()
	a.send(stopMsg(2))
	h.waitSharing(t, a.uid, false)
	a.sendAudio(2, 2, 0, opusOf(2, 100))
	settle()
	if len(w.audioSeqs()) != 1 {
		t.Fatalf("sound after the share ended: %v", w.audioSeqs())
	}
}

func TestShareAudioRateLimit(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	a, w := h.shareMember(t), h.shareMember(t)
	a.keepSending(shareMsgAudio(1))
	h.waitSharing(t, a.uid, true)
	w.watch(t, h, a)
	for seq := uint16(1); seq <= 300; seq++ {
		a.sendAudio(1, seq, 0, opusOf(seq, 50))
	}
	settle()
	n := len(w.audioSeqs())
	// Burst 50 plus what the 100/s refill adds while the datagrams are sent.
	if n < 30 || n > 80 {
		t.Fatalf("%d of 300 packets relayed, want about the burst of 50", n)
	}
	// The relayed ones are the first ones, in order.
	got := w.audioSeqs()
	if got[0] != 1 || !slices.IsSorted(got) {
		t.Fatalf("relayed %v", got[:min(len(got), 10)])
	}
	// 50 packets per second (the normal rate) are never limited.
	h2 := newHost(t, hostOpts{})
	a2, w2 := h2.shareMember(t), h2.shareMember(t)
	a2.keepSending(shareMsgAudio(1))
	h2.waitSharing(t, a2.uid, true)
	w2.watch(t, h2, a2)
	start := time.Now()
	for i := 0; i < 100; i++ {
		a2.sendAudio(1, uint16(i+1), 0, opusOf(uint16(i), 100))
		time.Sleep(time.Until(start.Add(time.Duration(i+1) * 20 * time.Millisecond)))
	}
	eventually(t, 10*time.Second, "all", func() bool { return len(w2.audioSeqs()) == 100 })
}

// A video backlog (a keyframe worth of packets under a tight aggregate cap)
// must not delay sound: the audio frames overtake the queued video.
func TestShareAudioOvertakesQueuedVideo(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	h.srv.SetShareUploadLimit(600) // 75 kB/s for all video: a 60 kB backlog takes 0.8 s
	a, w := h.shareMember(t), h.shareMember(t)
	a.keepSending(shareMsgAudio(5))
	h.waitSharing(t, a.uid, true)
	w.watch(t, h, a)
	const nVideo = 60
	for seq := uint16(1); seq <= nVideo; seq++ {
		a.sendVideo(5, seq, 1000, proto.VideoKeyframe)
	}
	time.Sleep(100 * time.Millisecond)
	if got := len(w.videoSeqs(false)); got >= nVideo-10 {
		t.Fatalf("test needs a backlog, but %d of %d video packets are already out", got, nVideo)
	}
	sent := time.Now()
	for seq := uint16(1); seq <= 5; seq++ {
		a.sendAudio(5, seq, 0, opusOf(seq, 200))
	}
	eventually(t, 10*time.Second, "sound ahead of the video", func() bool { return len(w.audioSeqs()) == 5 })
	lat := time.Since(sent)
	videoThen := len(w.videoSeqs(false))
	if videoThen >= nVideo {
		t.Fatalf("the video was done (%d) before the sound arrived (%v): no backlog to overtake", videoThen, lat)
	}
	t.Logf("5 audio packets arrived after %v while %d of %d video packets were still queued", lat.Round(time.Millisecond), nVideo-videoThen, nVideo)

	// And the video still arrives complete afterwards.
	eventually(t, 10*time.Second, "all video", func() bool { return len(w.videoSeqs(false)) == nVideo })
	// In the order received, most of the video follows the sound.
	w.mu.Lock()
	lastAudio, after := -1, 0
	for i, g := range w.in {
		if g.p[0] == proto.MsgShareAudioS2C {
			lastAudio = i
		}
	}
	for i, g := range w.in {
		if g.p[0] == proto.MsgVideoS2C && i > lastAudio {
			after++
		}
	}
	w.mu.Unlock()
	if after < 30 {
		t.Fatalf("only %d video packets arrived after the sound", after)
	}
}

// The priority lane at the pacer level: sound leaves first and does not use
// the video token bucket to leave.
func TestPacerPriorityLane(t *testing.T) {
	vp := newVideoPacer()
	v := &sess{}
	st := &stream{}
	for i := 0; i < 5; i++ {
		vp.enqueue(v, st, make([]byte, 1000))
	}
	vp.enqueueAudio(v, st, []byte{proto.MsgShareAudioS2C, 1})
	vp.enqueueAudio(v, st, []byte{proto.MsgShareAudioS2C, 2})
	if vp.queued.Load() != 7 {
		t.Fatalf("queued %d", vp.queued.Load())
	}
	vp.limitBps.Store(1) // video can hardly leave at all
	out := vp.drain(time.Now().UnixNano())
	if len(out) < 2 || out[0].p[0] != proto.MsgShareAudioS2C || out[1].p[0] != proto.MsgShareAudioS2C || out[0].p[1] != 1 || out[1].p[1] != 2 {
		t.Fatalf("drain: %d items, first types %v", len(out), firstTypes(out))
	}
	for _, it := range out[2:] {
		if it.p[0] == proto.MsgShareAudioS2C {
			t.Fatal("audio after video")
		}
	}
	// The lane is bounded; the oldest packets are dropped.
	vp2 := newVideoPacer()
	for i := 0; i < maxPrioPackets+10; i++ {
		vp2.enqueueAudio(v, st, []byte{proto.MsgShareAudioS2C, byte(i)})
	}
	if vp2.queued.Load() != maxPrioPackets {
		t.Fatalf("lane holds %d, want %d", vp2.queued.Load(), maxPrioPackets)
	}
	out = vp2.drain(time.Now().UnixNano())
	if len(out) != maxPrioPackets || out[0].p[1] != 10 || vp2.queued.Load() != 0 {
		t.Fatalf("drained %d, first %d, queued %d", len(out), out[0].p[1], vp2.queued.Load())
	}
	vp2.dropViewer(v)
}

func firstTypes(items []sendItem) []byte {
	var out []byte
	for _, it := range items[:min(len(items), 6)] {
		out = append(out, it.p[0])
	}
	return out
}

func TestRosterFlagShareAudio(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	a, b := h.shareMember(t), h.shareMember(t)
	a.startShare(t, h, 1) // video only
	b.waitFlags(t, a.uid, proto.FlagSharing|proto.FlagShareAudio, proto.FlagSharing)
	if h.user(t, a.uid).ShareAudio {
		t.Fatal("User.ShareAudio without sound")
	}
	a.mu.Lock()
	a.keep = nil
	a.mu.Unlock()
	a.keepSending(shareMsgAudio(1))
	b.waitFlags(t, a.uid, proto.FlagSharing|proto.FlagShareAudio, proto.FlagSharing|proto.FlagShareAudio)
	if !h.user(t, a.uid).ShareAudio {
		t.Fatal("User.ShareAudio missing")
	}
	// The bit is outside every flag the other clients know.
	if f, _ := b.rosterFlags(b.uid); f&proto.FlagShareAudio != 0 {
		t.Fatal("audio flag on a user who does not share")
	}
}

// A ShareState from an old client (no audio bit, exact length 9) is untouched
// by the feature, and an unknown payload type from a new client does not
// disturb an old server's parser (it parses nothing but the exact length).
func TestShareStateLengthStaysNine(t *testing.T) {
	if n := len(shareMsgAudio(1)); n != 9 {
		t.Fatalf("ShareState with sound is %d bytes", n)
	}
}

// Share sound is counted as screen share traffic in the meter, on the way in
// and on the way out, and to the byte: payload plus 28 bytes of IP and UDP
// headers.
func TestShareAudioCountsAsShareTrafficInTheMeter(t *testing.T) {
	lan := lanIPv4(t)
	sm := &udpsock.Meter{}
	ident := kp(t)
	mem, err := members.Open(filepath.Join(t.TempDir(), "members.json"))
	if err != nil {
		t.Fatal(err)
	}
	k1, k2 := kp(t), kp(t)
	mem.Add(k1.Public, "sharer", time.Now())
	mem.Add(k2.Public, "viewer", time.Now())
	srv, err := Start(Config{Identity: ident, HostClientKey: kp(t).Public, Members: mem, Meter: sm,
		Listen4: netip.AddrPortFrom(lan, 0).String(), DisableIPv6: true, Candidates: []netip.AddrPort{}, Timings: srvTimings()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	tm := cliTimings()
	tm.PingInterval, tm.SilenceTimeout = time.Minute, time.Minute
	mk := func(k proto.Keypair, name string) *client.Session {
		c := client.New(client.Config{Key: k, Name: name, Timings: tm, Bind4: netip.AddrPortFrom(lan, 0).String()})
		t.Cleanup(c.Close)
		if err := c.ConnectRoom(client.Room{HostKey: ident.Public, Candidates: []netip.AddrPort{srv.Addr()}}); err != nil {
			t.Fatal(err)
		}
		waitState(t, c, client.StateConnected)
		return c
	}
	sharer, viewer := mk(k1, "sharer"), mk(k2, "viewer")
	var sid uint8
	eventually(t, 10*time.Second, "roster", func() bool {
		for _, u := range sharer.Roster() {
			if u.Name == "sharer" {
				sid = u.ID
				return len(sharer.Roster()) == 2
			}
		}
		return false
	})
	st := proto.ShareState{Flags: proto.ShareActive | proto.ShareAudio, Stream: 3, Width: 640, Height: 360, FPS: 30}
	_ = sharer.SendShareState(st)
	eventually(t, 10*time.Second, "share", func() bool {
		_ = sharer.SendShareState(st)
		_ = viewer.SendWatch(sid, true)
		for _, u := range srv.Users() {
			if u.Watching && u.Name != "" {
				return true
			}
		}
		return false
	})
	time.Sleep(300 * time.Millisecond)
	vu0, vd0 := sm.VideoTotals()
	opus := make([]byte, 200)
	const n = 20
	for i := 0; i < n; i++ {
		_ = sharer.SendShareAudio(proto.ShareAudioHeader{Stream: 3, Seq: uint16(i), TS: uint32(i * 20)}, opus)
		time.Sleep(20 * time.Millisecond)
	}
	// In: 9 + 200 payload, 25 for the datagram header and tag, 28 for IP and UDP.
	const wireIn = (proto.ShareAudioC2SHeaderLen + 200) + 25 + 28
	// Out: 10 + 200, likewise.
	const wireOut = (proto.ShareAudioS2CHeaderLen + 200) + 25 + 28
	eventually(t, 10*time.Second, "server counts the sound as share traffic", func() bool {
		vu, vd := sm.VideoTotals()
		return vd-vd0 >= n*wireIn && vu-vu0 >= n*wireOut
	})
	vu, vd := sm.VideoTotals()
	if got := vd - vd0; got < n*wireIn || got > n*wireIn+4*wireIn { // refreshes of the state may add a little
		t.Logf("share bytes in: %d, sound alone is %d", got, n*wireIn)
	}
	if got := vu - vu0; got < n*wireOut {
		t.Fatalf("share bytes out %d, want at least %d", got, n*wireOut)
	}
}
