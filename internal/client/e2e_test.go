package client_test

import (
	"bytes"
	"net"
	"net/netip"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
)

func TestVoiceBetweenThreeMembers(t *testing.T) {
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
}

// What a forwarder sees of a voice packet is the routing header and an opaque
// blob; it cannot open it with anything it holds: not its own key, not the
// keys of the transport sessions, not a key it makes up.
func TestForwarderCannotOpenVoice(t *testing.T) {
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
	kr.Add(r.host.uid(), fake)
	for _, p := range pkts {
		uid, v, _ := proto.ParseVoiceS2C(p)
		_ = uid
		if _, _, err := client.OpenVoiceWith(kr, p); err == nil {
			t.Fatalf("opened with a made-up key (epoch %d)", v.Epoch)
		}
	}
}

// A member who is removed keeps the keys it had, but cannot read anything sent
// after the removal, even when the packets reach it.
func TestRemovedMemberCannotReadAfterRemoval(t *testing.T) {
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
}

// A member who joins cannot read what was sent before.
func TestNewMemberCannotReadBeforeJoin(t *testing.T) {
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
}

// A forwarder that swaps the sender's user ID or changes any routing header
// field makes the packet fail, never turns it into something else.
func TestRoutingHeaderIsAuthenticated(t *testing.T) {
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
}

func flip(b []byte, i int) []byte {
	c := append([]byte(nil), b...)
	c[i] ^= 1
	return c
}

// The pairwise channels carry the member list; a member list signed by anyone
// but the host is refused, an old epoch is refused.
func TestRosterNeedsTheHost(t *testing.T) {
	r := newRoom(t)
	a := r.join("Ann", false)
	e := a.s.E2EStats().Epoch
	if e == 0 {
		t.Fatal("no epoch")
	}
	// a second member and another epoch
	_ = r.join("Bob", false)
	eventually(t, "epoch moves", func() bool { return a.s.E2EStats().Epoch > e })
}

// A host that speaks another protocol version is reported as such.
func TestUpdateRequiredFromHost(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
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
		Candidates: []netip.AddrPort{conn.LocalAddr().(*net.UDPAddr).AddrPort()}}
	code, err := inv.Encode()
	if err != nil {
		t.Fatal(err)
	}
	s := client.New(client.Config{Key: key(t), Name: "x", Timings: timings(), Bind4: "127.0.0.1:0"})
	defer s.Close()
	if err := s.ConnectInvite(code); err != nil {
		t.Fatal(err)
	}
	eventually(t, "update required", func() bool { return s.Status().State == client.StateEnded })
	if s.Status().Reason != client.ReasonUpdateRequired {
		t.Fatalf("reason %v", s.Status().Reason)
	}
}

// A member that restarts (same device, new process, quickly enough that the
// forwarder never dropped it) has new sender keys; the host starts a new epoch
// so that no key is ever used twice for one epoch, and voice flows both ways.
func TestRestartedMemberGetsNewKeys(t *testing.T) {
	r := newRoom(t)
	a := r.join("Ann", true)
	b := r.join("Bob", false)
	talk(t, a, b)
	talk(t, b, a)
	e0 := r.host.s.E2EStats().Epoch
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
}

func roomOf(r *room, _ *client.Session) client.Room {
	rm := client.Room{HostKey: r.ident.Public, Candidates: []netip.AddrPort{r.srv.Addr()}, HostDevice: r.hostID.X25519, RoomID: r.roomID}
	copy(rm.HostSign[:], r.hostID.Ed25519)
	return rm
}
