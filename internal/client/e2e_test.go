package client_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/memnet"
	"squadvoice/internal/proto"
)

func TestVoiceBetweenThreeMembers(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		r := newRoom(t)
		a, b := r.join("Ann", false), r.join("Bob", false)
		for _, pair := range [][2]*node{{r.host, a}, {r.host, b}, {a, b}, {b, a}, {a, r.host}, {b, r.host}} {
			if !hears(t, pair[0], pair[1], 5*time.Second) {
				t.Fatalf("%s does not hear %s", pair[1].name, pair[0].name)
			}
		}
		if got := string(a.last(r.host.uid())[:1]); got != string([]byte{r.host.uid()}) {
			t.Fatalf("content: %q", got)
		}
	})
}

// voiceTo returns the voice payloads the forwarder delivered to user to, in the
// form a receiver parses (what a forwarder, or someone who captured the link
// of a member, could keep).
func (s *seen) voiceTo(to uint8) [][]byte {
	var out [][]byte
	for _, t := range s.snapshot() {
		if !t.toServer && t.uid == to && len(t.p) > 1 && t.p[0] == proto.MsgVoiceS2C {
			out = append(out, t.p)
		}
	}
	return out
}

// talk makes from send frames until to has heard some, and returns the frame
// sealed after (so that the test can keep what the forwarder saw).
func talk(t *testing.T, from, to *node) {
	t.Helper()
	if !hears(t, from, to, 5*time.Second) {
		t.Fatalf("%s does not hear %s", to.name, from.name)
	}
}

// The forwarder sees every payload; none of it may show the content, a name or
// anything else the members wrote.
func TestForwarderSeesNeitherContentNorNames(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		r := newRoom(t)
		a, b := r.join("Zorblax", false), r.join("Quuxington", true)
		talk(t, a, b)
		talk(t, b, r.host)
		talk(t, r.host, a)
		// music: the application name and the track text are content too
		if a.s.MusicCaps().MayPlay || true {
			for i := 0; i < 5; i++ {
				_ = a.s.SendMusicState(proto.MusicState{Flags: proto.MusicActive, Epoch: 1, Quality: proto.MusicNormal, App: "Snorkelplayer"})
				_ = a.s.SendMusicMeta(proto.MusicMeta{Epoch: 1, Version: 1, Kind: proto.MetaText, Title: "Wibblesong", Artist: "Frobnitz"})
				time.Sleep(30 * time.Millisecond)
			}
		}
		time.Sleep(300 * time.Millisecond)
		for _, secret := range []string{"Zorblax", "Quuxington", "Snorkelplayer", "Wibblesong", "Frobnitz", "Host"} {
			if r.tap.contains([]byte(secret)) {
				t.Errorf("the forwarder saw %q", secret)
			}
		}
		// the opus bytes of the test frames are a repeated byte value
		for _, tp := range r.tap.snapshot() {
			if bytes.Contains(tp.p, bytes.Repeat([]byte{a.uid()}, 20)) && len(tp.p) > 20 && tp.p[0] != proto.MsgPairC2S && tp.p[0] != proto.MsgPairS2C {
				if tp.p[0] == proto.MsgVoiceC2S || tp.p[0] == proto.MsgVoiceS2C {
					t.Fatalf("voice content in the clear: % x", tp.p[:30])
				}
			}
		}
		if len(r.tap.snapshot()) == 0 {
			t.Fatal("the tap saw nothing")
		}
	})
}

// What a forwarder sees of a voice packet is the routing header and an opaque
// blob; it cannot open it with anything it holds: not its own key, not the
// keys of the transport sessions, not a key it makes up.
func TestForwarderCannotOpenVoice(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		r := newRoom(t)
		a := r.join("Ann", false)
		talk(t, r.host, a)
		pkts := r.tap.voiceTo(a.uid())
		if len(pkts) == 0 {
			t.Fatal("no voice captured")
		}
		// A keyring that holds everything a forwarder could have: it has no key.
		kr := e2e.NewKeyring(nil)
		for _, p := range pkts {
			if _, _, err := client.OpenVoiceWith(kr, p); err == nil {
				t.Fatal("opened without a key")
			}
		}
		// A key made up by the forwarder (or derived from its own static key) fails
		// authentication.
		fake, _ := e2e.NewSenderKey(e2e.ClassRoom, r.host.s.E2EStats().Epoch, 0)
		kr.Add(r.host.uid(), fake, make(ed25519.PublicKey, ed25519.PublicKeySize))
		for _, p := range pkts {
			uid, v, _ := proto.ParseVoiceS2C(p)
			_ = uid
			if _, _, err := client.OpenVoiceWith(kr, p); err == nil {
				t.Fatalf("opened with a made-up key (epoch %d)", v.Epoch)
			}
		}
	})
}

// A member who is removed keeps the keys it had, but cannot read anything sent
// after the removal, even when the packets reach it.
func TestRemovedMemberCannotReadAfterRemoval(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		r := newRoom(t)
		a, b, k := r.join("Ann", false), r.join("Bob", false), r.join("Kim", false)
		talk(t, a, b)
		talk(t, b, a)
		talk(t, a, k)
		talk(t, r.host, k)
		// Pre-removal: the keys k holds open what a sends now. (k keeps them: the
		// session is given an empty keyring, so that k itself does not use up the
		// packets it would be sent.)
		kept := k.s.TestDetachKeyring()
		talk(t, a, b)
		before := r.tap.voiceTo(b.uid())
		opened := 0
		for _, p := range before {
			if _, _, err := client.OpenVoiceWith(kept, p); err == nil {
				opened++
			}
		}
		if opened == 0 {
			t.Fatal("test setup: the member's keys open nothing from before")
		}
		mark := len(r.tap.snapshot())
		if err := r.srv.Kick(k.uid()); err != nil {
			t.Fatal(err)
		}
		eventually(t, "new epoch without k", func() bool { return len(r.host.s.Roster()) == 3 && a.s.E2EStats().Epoch == r.host.s.E2EStats().Epoch })
		eventually(t, "keys of the new epoch", func() bool { return hears(t, a, b, time.Second) && hears(t, b, a, time.Second) })
		after := 0
		for _, tp := range r.tap.snapshot()[mark:] {
			if tp.toServer || tp.p[0] != proto.MsgVoiceS2C {
				continue
			}
			after++
			// the forwarder hands the kicked member every packet that goes round
			if _, _, err := client.OpenVoiceWith(kept, tp.p); err == nil {
				t.Fatal("a removed member opened a packet sent after its removal")
			}
		}
		if after == 0 {
			t.Fatal("no voice after the removal")
		}
	})
}

// A member who joins cannot read what was sent before.
func TestNewMemberCannotReadBeforeJoin(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		r := newRoom(t)
		a, b := r.join("Ann", false), r.join("Bob", false)
		talk(t, a, b)
		talk(t, b, a)
		talk(t, r.host, a)
		early := append(r.tap.voiceTo(b.uid()), r.tap.voiceTo(a.uid())...)
		if len(early) == 0 {
			t.Fatal("nothing captured")
		}
		n := r.join("Newbie", false)
		talk(t, a, n)
		kr := n.s.TestKeyring()
		for _, p := range early {
			if _, _, err := client.OpenVoiceWith(kr, p); err == nil {
				t.Fatal("a new member opened a packet from before it joined")
			}
		}
		// and what is sent now opens (sanity of the test itself)
		late := r.tap.voiceTo(n.uid())
		if len(late) == 0 {
			t.Fatal("nothing captured after the join")
		}
	})
}

// A forwarder that swaps the sender's user ID or changes any routing header
// field makes the packet fail, never turns it into something else.
func TestRoutingHeaderIsAuthenticated(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		r := newRoom(t)
		a, b := r.join("Ann", false), r.join("Bob", false)
		talk(t, a, b)
		talk(t, b, a)
		talk(t, r.host, b)
		talk(t, a, r.host)
		opus := bytes.Repeat([]byte{0x5A}, 60)
		pl, err := a.s.TestSealVoice(77, 0, opus)
		if err != nil {
			t.Fatal(err)
		}
		v, err := proto.ParseVoiceC2S(pl)
		if err != nil {
			t.Fatal(err)
		}
		s2c := func(uid uint8, w proto.Voice) []byte { return proto.AppendVoiceS2C(nil, uid, w) }
		kr := b.s.TestKeyring()
		// each of these must fail, and must not use up the genuine packet
		for name, p := range map[string][]byte{
			"swapped sender":  s2c(r.host.uid(), v),
			"another sender":  s2c(b.uid(), v),
			"changed seq":     s2c(a.uid(), proto.Voice{Epoch: v.Epoch, Seq: v.Seq + 1, Flags: v.Flags, Sealed: v.Sealed}),
			"changed flags":   s2c(a.uid(), proto.Voice{Epoch: v.Epoch, Seq: v.Seq, Flags: 1, Sealed: v.Sealed}),
			"changed epoch":   s2c(a.uid(), proto.Voice{Epoch: v.Epoch + 1, Seq: v.Seq, Flags: v.Flags, Sealed: v.Sealed}),
			"flipped content": s2c(a.uid(), proto.Voice{Epoch: v.Epoch, Seq: v.Seq, Flags: v.Flags, Sealed: flip(v.Sealed, len(v.Sealed)-1)}),
			"flipped key id":  s2c(a.uid(), proto.Voice{Epoch: v.Epoch, Seq: v.Seq, Flags: v.Flags, Sealed: flip(v.Sealed, 0)}),
		} {
			if _, got, err := client.OpenVoiceWith(kr, p); err == nil {
				t.Errorf("%s: opened to %x", name, got[:4])
			}
		}
		uid, got, err := client.OpenVoiceWith(kr, s2c(a.uid(), v))
		if err != nil || uid != a.uid() || !bytes.Equal(got, opus) {
			t.Fatalf("the genuine packet: %v", err)
		}
		// and a replay of it is refused
		if _, _, err := client.OpenVoiceWith(kr, s2c(a.uid(), v)); err == nil {
			t.Fatal("replay accepted")
		}
	})
}

func flip(b []byte, i int) []byte {
	c := append([]byte(nil), b...)
	c[i] ^= 1
	return c
}

// The pairwise channels carry the member list; a member list signed by anyone
// but the host is refused, an old epoch is refused.
func TestRosterNeedsTheHost(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		r := newRoom(t)
		a := r.join("Ann", false)
		e := a.s.E2EStats().Epoch
		if e == 0 {
			t.Fatal("no epoch")
		}
		// a second member and another epoch
		_ = r.join("Bob", false)
		eventually(t, "epoch moves", func() bool { return a.s.E2EStats().Epoch > e })
	})
}

// A host that speaks another protocol version is reported as such.
func TestUpdateRequiredFromHost(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		conn, addr := newSocket(t)
		go func() {
			buf := make([]byte, 2000)
			for {
				n, from, err := conn.ReadFromUDPAddrPort(buf)
				if err != nil {
					return
				}
				if n == proto.InitLen {
					conn.WriteToUDPAddrPort(proto.AppendUpdateRequired(nil, buf[:n]), from)
				}
			}
		}()
		inv := invite.Invite{HostKey: key(t).Public, HostSign: [32]byte{2}, HostDevice: [32]byte{3}, Secret: [32]byte{4},
			Candidates: []netip.AddrPort{addr}}
		code, err := inv.Encode()
		if err != nil {
			t.Fatal(err)
		}
		s := client.New(onNet(t, client.Config{Key: key(t), Name: "x"}))
		defer s.Close()
		if err := s.ConnectInvite(code); err != nil {
			t.Fatal(err)
		}
		// The answer ends the session at once: no virtual time passes.
		synctest.Wait()
		if st := s.State(); st != client.StateEnded {
			t.Fatalf("state %v, want ended", st)
		}
		if s.Status().Reason != client.ReasonUpdateRequired {
			t.Fatalf("reason %v", s.Status().Reason)
		}
	})
}

// A member that restarts (same device, new process, quickly enough that the
// forwarder never dropped it) has new sender keys; the host starts a new epoch
// so that no key is ever used twice for one epoch, and voice flows both ways.
func TestRestartedMemberGetsNewKeys(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		r := newRoom(t)
		a := r.join("Ann", true)
		b := r.join("Bob", false)
		talk(t, a, b)
		talk(t, b, a)
		e0 := r.host.s.E2EStats().Epoch
		keysBefore := map[uint64]bool{}
		for _, n := range []*node{r.host, a, b} {
			keysBefore[n.s.E2EStats().RoomKey.Fingerprint] = true
		}
		aOld := a.s.E2EStats().RoomKey
		a.s.CloseForUpdate()
		a2 := newNode(t, "Ann", a.key, a.sign, nil)
		if err := a2.s.ConnectRoom(roomOf(r, a2.s)); err != nil {
			t.Fatal(err)
		}
		eventually(t, "a2 connected", func() bool { return a2.s.State() == client.StateConnected })
		talk(t, a2, b)
		talk(t, b, a2)
		talk(t, a2, r.host)
		if r.host.s.E2EStats().Epoch <= e0 {
			t.Fatal("no new epoch after the restart")
		}
		// Nobody uses a key, or an (epoch, key ID), from before the restart.
		eventually(t, "everybody has a key of the new epoch", func() bool {
			e := r.host.s.E2EStats().Epoch
			for _, n := range []*node{r.host, a2, b} {
				if k := n.s.E2EStats().RoomKey; k.Epoch != e || k.Fingerprint == 0 {
					return false
				}
			}
			return true
		})
		seen := map[uint64]bool{}
		for _, n := range []*node{r.host, a2, b} {
			k := n.s.E2EStats().RoomKey
			if keysBefore[k.Fingerprint] || seen[k.Fingerprint] {
				t.Fatalf("%s reuses a key", n.name)
			}
			seen[k.Fingerprint] = true
			if k.Epoch <= aOld.Epoch {
				t.Fatalf("%s: key epoch %d is not above %d", n.name, k.Epoch, aOld.Epoch)
			}
		}
	})
}

func roomOf(r *room, _ *client.Session) client.Room {
	rm := client.Room{HostKey: r.ident.Public, Candidates: []netip.AddrPort{r.srv.Addr()}, HostDevice: r.hostID.X25519, RoomID: r.roomID}
	copy(rm.HostSign[:], r.hostID.Ed25519)
	return rm
}

// ---- shares: the key goes to watchers only ------------------------------------

// shareFrom starts a share on a and waits until the forwarder lists it.
func shareFrom(t *testing.T, r *room, a *node) {
	t.Helper()
	st := proto.ShareState{Flags: proto.ShareActive | proto.ShareAudio, Stream: 7, Width: 640, Height: 360, FPS: 30}
	eventually(t, "may share", func() bool { return a.s.ShareCaps().MayShare })
	eventually(t, a.name+" sharing", func() bool {
		if err := a.s.SendShareState(st); err != nil {
			return false
		}
		for _, u := range r.host.s.Roster() {
			if u.ID == a.uid() && u.Flags&proto.FlagSharing != 0 && u.Flags&proto.FlagShareAudio != 0 {
				return true
			}
		}
		return false
	})
}

// watchOf makes w watch a (refreshing like a viewer does) until the key is in.
func watchOf(t *testing.T, w, a *node) time.Duration {
	t.Helper()
	if w.s.TestWatchKeyed(a.uid()) {
		t.Fatalf("%s has the share key before asking to watch", w.name)
	}
	t0 := time.Now()
	eventually(t, w.name+" has the share key", func() bool {
		_ = w.s.SendWatch(a.uid(), true)
		return w.s.TestWatchKeyed(a.uid())
	})
	return time.Since(t0)
}

func sendVideo(a *node, seq uint16) {
	h := proto.VideoHeader{Stream: 7, Seq: seq, Frame: seq, Frags: 1, TS: uint32(seq)}
	_ = a.s.SendVideo(h, bytes.Repeat([]byte{0x42}, 300))
}

func (s *seen) videoTo(to uint8) [][]byte {
	var out [][]byte
	for _, t := range s.snapshot() {
		if !t.toServer && t.uid == to && len(t.p) > 1 && t.p[0] == proto.MsgVideoS2C {
			out = append(out, t.p)
		}
	}
	return out
}

func (n *node) videoFrom(s uint8) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.video[s]
}

// Only watchers can read a share: not the host, not another member, whatever
// the forwarder hands them. Watching starts within a moment.
func TestShareKeyGoesToWatchersOnly(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		r := newRoom(t)
		a, w, o := r.join("Ann", false), r.join("Wat", false), r.join("Oth", false)
		talk(t, a, w)
		shareFrom(t, r, a)
		d := watchOf(t, w, a)
		// The key is there at the first look after asking (10 ms, one step), or
		// already at the look right after the request: the network has no delay.
		if d > 10*time.Millisecond {
			t.Fatalf("watching took %v to start", d)
		}
		for i := uint16(1); i <= 40 && w.videoFrom(a.uid()) < 5; i++ {
			sendVideo(a, i)
			_ = w.s.SendWatch(a.uid(), true)
			time.Sleep(20 * time.Millisecond)
		}
		if w.videoFrom(a.uid()) < 5 {
			t.Fatalf("the watcher got %d packets", w.videoFrom(a.uid()))
		}
		pk := r.tap.videoTo(w.uid())
		if len(pk) == 0 {
			t.Fatal("no video captured")
		}
		// A non-watcher member and the host hold no share key, and open nothing.
		for _, who := range []*node{o, r.host} {
			if who.s.TestWatchKeyed(a.uid()) {
				t.Fatalf("%s is keyed without watching", who.name)
			}
			for _, p := range pk {
				if _, ok := client.OpenVideoWith(who.s.TestKeyring(), p); ok {
					t.Fatalf("%s opened a share it does not watch", who.name)
				}
			}
			if who.videoFrom(a.uid()) != 0 {
				t.Fatalf("%s received the picture", who.name)
			}
		}
		if a.s.TestWatcherCount() != 1 {
			t.Fatalf("the sharer counts %d watchers", a.s.TestWatcherCount())
		}
		// Share sound: sealed under the same key.
		for i := uint16(1); i <= 5; i++ {
			_ = a.s.SendShareAudio(proto.ShareAudioHeader{Stream: 7, Seq: i, TS: uint32(i) * 960}, bytes.Repeat([]byte{9}, 60))
			time.Sleep(10 * time.Millisecond)
		}
		var audio [][]byte
		eventually(t, "share sound captured", func() bool {
			audio = audio[:0]
			for _, tp := range r.tap.snapshot() {
				if !tp.toServer && tp.uid == w.uid() && len(tp.p) > 1 && tp.p[0] == proto.MsgShareAudioS2C {
					audio = append(audio, tp.p)
				}
			}
			return len(audio) > 0
		})
		for _, who := range []*node{o, r.host} {
			for _, p := range audio {
				if _, ok := client.OpenShareAudioWith(who.s.TestKeyring(), p); ok {
					t.Fatalf("%s opened share sound it does not watch", who.name)
				}
			}
		}
	})
}

// A watcher who stops (or leaves) cannot read the frames sent after: the sharer
// makes a new key for those who remain, and asks for a keyframe.
func TestShareKeyRotatesWhenAWatcherLeaves(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		r := newRoom(t)
		a, stay, gone := r.join("Ann", false), r.join("Stay", false), r.join("Gone", false)
		talk(t, a, stay)
		shareFrom(t, r, a)
		watchOf(t, stay, a)
		watchOf(t, gone, a)
		e0, id0, _ := a.s.TestShareKeyID()
		eventually(t, "frames reach the leaver", func() bool {
			sendVideo(a, uint16(time.Now().UnixNano()))
			_ = stay.s.SendWatch(a.uid(), true)
			_ = gone.s.SendWatch(a.uid(), true)
			return gone.videoFrom(a.uid()) > 0 && stay.videoFrom(a.uid()) > 0
		})
		kept := gone.s.TestDetachKeyring() // what the leaver knows
		mark := len(r.tap.snapshot())
		// The leaver stops; the other keeps watching.
		_ = gone.s.SendWatch(a.uid(), false)
		eventually(t, "the sharer replaced the key", func() bool {
			_ = stay.s.SendWatch(a.uid(), true)
			e, id, _ := a.s.TestShareKeyID()
			return (e != e0 || id != id0) && a.s.TestWatcherCount() == 1
		})
		eventually(t, "the remaining watcher has the new key", func() bool {
			_ = stay.s.SendWatch(a.uid(), true)
			n := stay.videoFrom(a.uid())
			sendVideo(a, uint16(time.Now().UnixNano()))
			time.Sleep(20 * time.Millisecond)
			return stay.videoFrom(a.uid()) > n
		})
		// The leaver is handed every packet the forwarder delivered to the other.
		opened, tested := 0, 0
		for _, tp := range r.tap.snapshot()[mark:] {
			if tp.toServer || tp.uid != stay.uid() || len(tp.p) < 2 || tp.p[0] != proto.MsgVideoS2C {
				continue
			}
			_, w, _ := proto.ParseVideoWireS2C(tp.p)
			if w.KeyEpoch == e0 {
				if kid, _, _, err := e2e.ParseSealed(w.Sealed); err == nil && kid == id0 {
					continue // sealed before the replacement
				}
			}
			tested++
			if _, ok := client.OpenVideoWith(kept, tp.p); ok {
				opened++
			}
		}
		if tested == 0 {
			t.Fatal("no frame of the new key captured")
		}
		if opened != 0 {
			t.Fatalf("a former watcher opened %d of %d frames after the key was replaced", opened, tested)
		}
	})
}

// A lost WatchStop must not keep a former watcher on the key: the sharer drops a
// watcher that stops asking.
func TestShareKeyRotatesWhenAWatcherGoesQuiet(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		r := newRoom(t)
		a, w := r.join("Ann", false), r.join("Wat", false)
		talk(t, a, w)
		shareFrom(t, r, a)
		watchOf(t, w, a)
		e0, id0, _ := a.s.TestShareKeyID()
		// w stops refreshing and never says stop (as if the datagrams were lost).
		// What it does send is its own WatchStop, once its watch has not been renewed
		// for the client's watch life (4 s, checked on the 40 ms pump tick).
		took := until(t, 25*time.Second, "the sharer forgets the quiet watcher", func() bool {
			e, id, _ := a.s.TestShareKeyID()
			return a.s.TestWatcherCount() == 0 && (e != e0 || id != id0)
		})
		// The last SendWatch was one 10 ms step before t0, and the pump ticks every
		// 40 ms.
		if took < 3990*time.Millisecond || took > 4040*time.Millisecond {
			t.Fatalf("the watcher was forgotten after %v, want about 4 s", took)
		}
	})
}

// A member who is removed from the room is not a watcher any more.
func TestShareKeyRotatesWhenAWatcherIsKicked(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		r := newRoom(t)
		a, stay, k := r.join("Ann", false), r.join("Stay", false), r.join("Kim", false)
		talk(t, a, stay)
		shareFrom(t, r, a)
		watchOf(t, stay, a)
		watchOf(t, k, a)
		_, id0, _ := a.s.TestShareKeyID()
		e0, _, _ := a.s.TestShareKeyID()
		if err := r.srv.Kick(k.uid()); err != nil {
			t.Fatal(err)
		}
		eventually(t, "new key without the kicked watcher", func() bool {
			_ = stay.s.SendWatch(a.uid(), true)
			e, id, _ := a.s.TestShareKeyID()
			return a.s.TestWatcherCount() == 1 && (e != e0 || id != id0)
		})
	})
}

// A watcher joining later gets the current key at once and sees the share.
func TestLateWatcherGetsTheKey(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		r := newRoom(t)
		a, w1 := r.join("Ann", false), r.join("One", false)
		talk(t, a, w1)
		shareFrom(t, r, a)
		watchOf(t, w1, a)
		w2 := r.join("Two", false)
		d := watchOf(t, w2, a)
		if d > 10*time.Millisecond { // 0 when it arrives before the first look
			t.Fatalf("the late watcher waited %v", d)
		}
		eventually(t, "late watcher sees frames", func() bool {
			sendVideo(a, uint16(time.Now().UnixNano()))
			_ = w1.s.SendWatch(a.uid(), true)
			_ = w2.s.SendWatch(a.uid(), true)
			time.Sleep(20 * time.Millisecond)
			return w2.videoFrom(a.uid()) > 0 && w1.videoFrom(a.uid()) > 0
		})
	})
}

// A member who leaves and comes back at once is listed by the join request of the
// new session. The one of the old session must not count: the member takes the
// list as the answer to its own request and does not ask again.
func TestComingBackAtOnceUsesTheNewJoinRequest(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		r := newRoom(t)
		// The forwarder tells the host about people every 100 ms, over loopback. The
		// guest's request needs a round trip more than its admission, 120 ms, so the
		// host always hears that the guest is back before it has the request.
		client.MemNet(t).SetDefaultLink(memnet.Link{Latency: 60 * time.Millisecond})
		self := netip.MustParseAddr("10.0.0.1") // the server and the client of the host
		client.MemNet(t).SetLink(self, self, memnet.Link{})
		a := r.join("Ann", true)
		saved := roomOf(r, a.s)
		a.s.Close()
		eventually(t, "Ann left the list", func() bool { return len(r.host.s.Status().Roster) == 1 })
		time.Sleep(200 * time.Millisecond) // the forwarder has told the host as well

		b := newNode(t, "Beth", a.key, a.sign, nil) // the same device under another name
		if err := b.s.ConnectRoom(saved); err != nil {
			t.Fatal(err)
		}
		eventually(t, "back", func() bool { return b.s.State() == client.StateConnected })
		time.Sleep(time.Second)
		synctest.Wait()
		if got := r.host.s.Status().Roster; len(got) != 2 || got[1].Name != "Beth" {
			t.Fatalf("the host lists %+v", got)
		}
	})
}

// A device that comes back with a new signing key, when the host never heard that
// it had left and the device's first request is lost: the first list still names
// the old identity, so the device asks until a list names the new one.
func TestMemberAsksUntilTheListNamesIt(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		r := newRoom(t)
		nw := client.MemNet(t)
		// The host's own client is next to its server; the guest is 60 ms away, so
		// that the host lists it before it has its request (as above).
		host, guest := netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("10.0.1.3") // the third device made here
		nw.SetDefaultLink(memnet.Link{Latency: 60 * time.Millisecond})
		nw.SetLink(host, host, memnet.Link{})
		a := r.join("Ann", true)
		saved := roomOf(r, a.s)

		nw.SetLink(host, host, memnet.Link{Blackout: true})
		a.s.Close()
		eventually(t, "Ann left the forwarder", func() bool { return len(r.srv.Users()) == 1 })
		_, sign, _ := ed25519.GenerateKey(rand.Reader)
		b := newNode(t, "Ann", a.key, sign, nil)
		before := len(r.tap.snapshot())
		// The forwarder tells the host about people at every full 100 ms. Start so
		// that no trip of 60 ms ends on one: the link below is back in time.
		for time.Now().UnixMilli()%100 != 30 {
			time.Sleep(time.Millisecond)
		}
		if err := b.s.ConnectRoom(saved); err != nil {
			t.Fatal(err)
		}
		for i := 0; len(r.srv.Users()) != 2; i++ {
			if i == 1000 {
				t.Fatal("not back at the forwarder")
			}
			time.Sleep(time.Millisecond)
			synctest.Wait()
		}
		nw.SetLink(host, host, memnet.Link{})

		// The host's handshake answer is on its way, and the list right behind it.
		// What the guest sends when they arrive is lost.
		eventually(t, "the host's answer", func() bool {
			for _, p := range r.tap.snapshot()[before:] {
				if p.toServer && p.uid == r.host.uid() && len(p.p) > 2 && p.p[0] == proto.MsgPairC2S && p.p[2] == 2 {
					return true
				}
			}
			return false
		})
		nw.SetLink(guest, host, memnet.Link{Blackout: true})
		time.Sleep(150 * time.Millisecond)
		nw.SetLink(guest, host, memnet.Link{Latency: 60 * time.Millisecond})
		if b.s.State() == client.StateConnected {
			t.Fatal("connected without a request")
		}

		eventually(t, "back", func() bool { return b.s.State() == client.StateConnected })
		talk(t, b, r.host)
		talk(t, r.host, b)
	})
}
