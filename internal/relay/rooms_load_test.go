package relay_test

import (
	"context"
	"encoding/binary"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/memnet"
	"squadvoice/internal/proto"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaywire"
	"squadvoice/internal/server"
)

// I5 (load in one room), and every message a member can send, from one room at
// another.

// heard counts the payloads of one type that a session receives.
func heard(c *relayctl.Conn, typ byte) (count, size *atomic.Int64) {
	count, size = new(atomic.Int64), new(atomic.Int64)
	c.SetRaw(func(pl []byte) {
		if pl[0] == typ {
			count.Add(1)
			size.Add(int64(len(pl)))
		}
	})
	return count, size
}

func voiceFrame(seq uint16) []byte {
	return proto.AppendVoiceC2S(nil, proto.Voice{Seq: seq, Sealed: make([]byte, proto.SealedOverhead+80)})
}

// pair2 is two members of a room.
func pair2(g *rig) (x, y *relayctl.Conn) {
	g.t.Helper()
	x, y, _, _ = pairOf(g)
	return x, y
}

// pairOf is pair2 that also returns their devices.
func pairOf(g *rig) (x, y *relayctl.Conn, a, b *relaytest.Device) {
	g.t.Helper()
	a, b = relaytest.NewDevice(g.t), relaytest.NewDevice(g.t)
	g.pushRegistry(1, relaytest.Entry(a, "A", true), relaytest.Entry(b, "B", true))
	return g.member(a), g.member(b), a, b
}

// talk sends n voice frames from x, 20 ms apart, and reports how many reach y.
func talk(x, y *relayctl.Conn, from uint16, n int) int {
	got, _ := heard(y, proto.MsgVoiceS2C)
	for i := range n {
		x.SendPayload(voiceFrame(from + uint16(i)))
		time.Sleep(20 * time.Millisecond)
	}
	synctest.Wait()
	return int(got.Load())
}

// I5: a flood of handshakes on one room, by someone who has its key, neither
// disconnects anyone in another nor keeps them out or silences them.
func TestRoomsI5HandshakeFlood(t *testing.T) {
	bothWays(t, relaytest.Options{}, func(t *testing.T, busy, other *rig) {
		x, y, xd, yd := pairOf(other)
		invited := other.invite(invite.Options{})
		p := newProbe(t, busy, strangerHost)
		attacker := relaytest.NewDevice(t)
		flood := initAs(t, attacker.Key, busy.r.Addr.Key, [32]byte{}, proto.InitPayload{Mode: proto.ModeMember})
		burst := func() {
			for i := range 2000 {
				d := slices.Clone(flood)
				binary.BigEndian.PutUint32(d[2:], uint32(i)) // each a new one, mac1 and all
				mac1(busy.r.Addr.Key, d)
				p.send(d)
			}
			synctest.Wait()
		}
		for i := range 5 {
			burst()
			if got := talk(x, y, uint16(i*10), 10); got != 10 {
				t.Fatalf("round %d: %d of 10 voice frames", i, got)
			}
		}
		burst()
		// The room under attack is asking for cookies; the other one is not busy at
		// all: a member and an invited person get in with their first Init.
		late := relaytest.NewDevice(t)
		other.pushRegistry(2, relaytest.Entry(xd, "A", true), relaytest.Entry(yd, "B", true), relaytest.Entry(late, "L", true))
		burst()
		start := time.Now()
		other.member(late)
		if _, err := other.r.DialInvite(relaytest.NewDevice(t), invited); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d != 0 {
			t.Fatalf("getting in took %v", d)
		}
		cookies := 0
		for _, dg := range p.replies() {
			if len(dg.Payload) == proto.CookieReplyLen && dg.Payload[0] == proto.TypeCookieReply {
				cookies++
			}
		}
		if cookies == 0 {
			t.Fatal("the flood did not make the room busy")
		}
		if done(x.Done()) || done(y.Done()) || done(other.oc.Done()) {
			t.Fatal("disconnected")
		}
	})
}

// share makes x share its screen with y watching, and returns a function that
// sends video for d at about 1 MB/s.
func share(x, y *relayctl.Conn) (stream func(d time.Duration)) {
	var seq uint16
	return func(d time.Duration) {
		for i := range int(d / time.Millisecond) {
			if i%500 == 0 {
				x.SendPayload(proto.AppendShareState(nil, proto.ShareState{Flags: proto.ShareActive, Stream: 1, Width: 640, Height: 360, FPS: 30}))
				y.SendPayload(proto.AppendWatch(nil, proto.Watch{Sharer: x.UserID(), On: true}))
			}
			seq++
			x.SendPayload(proto.AppendVideoWireC2S(nil, proto.VideoWire{Stream: 1, Seq: seq, Sealed: make([]byte, 1050)}))
			time.Sleep(time.Millisecond)
		}
	}
}

// I5 and the bandwidth rule: with a cap on the relay, a room that shares a screen
// at full speed takes no voice frame from another, and two rooms that share get
// the same.
func TestRoomsI5Bandwidth(t *testing.T) {
	bothWays(t, relaytest.Options{MaxMbps: 2}, func(t *testing.T, busy, other *rig) {
		bx, by := pair2(busy)
		ox, oy := pair2(other)
		video := share(bx, by)
		_, busyBytes := heard(by, proto.MsgVideoS2C)
		sent := make(chan struct{})
		go func() { defer close(sent); video(10 * time.Second) }()
		if got := talk(ox, oy, 0, 500); got != 500 {
			t.Fatalf("%d of 500 voice frames reached the other room", got)
		}
		<-sent
		// 2 Mbit/s is 2.5 MB in ten seconds: the video filled it and no more.
		if n := busyBytes.Load(); n < 2_000_000 || n > 2_700_000 {
			t.Fatalf("%d bytes of video in ten seconds at 250000 a second", n)
		}

		otherVideo := share(ox, oy)
		_, otherBytes := heard(oy, proto.MsgVideoS2C)
		var first, second atomic.Int64
		sent = make(chan struct{})
		go func() { defer close(sent); video(12 * time.Second) }()
		done := make(chan struct{})
		go func() { defer close(done); otherVideo(12 * time.Second) }()
		time.Sleep(2 * time.Second) // both are under way
		a0, b0 := busyBytes.Load(), otherBytes.Load()
		time.Sleep(10 * time.Second)
		first.Store(busyBytes.Load() - a0)
		second.Store(otherBytes.Load() - b0)
		<-sent
		<-done
		a, b := first.Load(), second.Load()
		if total := a + b; total < 2_000_000 || total > 2_700_000 || a*10 < b*9 || b*10 < a*9 {
			t.Fatalf("the two rooms got %d and %d bytes", a, b)
		}
	})
}

// slowStore holds every registry write until release is closed.
type slowStore struct {
	server.RelayStore
	release func() <-chan struct{}
}

func (s slowStore) SaveRegistry(b []byte) error {
	if c := s.release(); c != nil {
		<-c
	}
	return s.RelayStore.SaveRegistry(b)
}

// I5: a room whose disk does not answer delays nothing in another.
func TestRoomsI5SlowDisk(t *testing.T) {
	for _, slowFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "the first room is slow", false: "the second room is slow"}[slowFirst], func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				var hold atomic.Pointer[chan struct{}]
				release := func() <-chan struct{} {
					if c := hold.Load(); c != nil {
						return *c
					}
					return nil
				}
				a, b := twoRooms(t, relaytest.Options{WrapStore: func(first bool, s server.RelayStore) server.RelayStore {
					if first == slowFirst {
						return slowStore{s, release}
					}
					return s
				}})
				slow, other := a, b
				if !slowFirst {
					slow, other = b, a
				}
				sx, sy := pair2(slow)
				x, y, xd, yd := pairOf(other)
				c := make(chan struct{})
				hold.Store(&c)
				pushed := make(chan error, 1)
				doc := slow.owner.Registry(t, 2)
				go func() { pushed <- slow.oc.Controller().PushRegistry(context.Background(), doc) }()
				time.Sleep(time.Second)

				if got := talk(x, y, 0, 50); got != 50 {
					t.Fatalf("%d of 50 voice frames in the other room", got)
				}
				if got := talk(sx, sy, 0, 50); got != 50 {
					t.Fatalf("%d of 50 voice frames in the slow room", got)
				}
				start := time.Now()
				other.pushRules(1, e2e.PolicyEveryone, e2e.PolicyEveryone, 0, false)
				d := relaytest.NewDevice(t)
				other.pushRegistry(2, relaytest.Entry(xd, "A", true), relaytest.Entry(yd, "B", true), relaytest.Entry(d, "D", true))
				other.member(d)
				if took := time.Since(start); took != 0 {
					t.Fatalf("the other room took %v", took)
				}
				time.Sleep(20 * time.Second)
				synctest.Wait()
				for _, conn := range []*relayctl.Conn{x, y, other.oc, sx, sy, slow.oc} {
					if done(conn.Done()) {
						t.Fatal("disconnected")
					}
				}
				close(c)
				synctest.Wait()
				<-pushed
			})
		})
	}
}

// memberMessages is one well-formed payload of every type a member can send,
// aimed at the people and the share of the other room.
func memberMessages(t *testing.T, victim uint8, waitID uint32, invID [8]byte, pass []byte, registry []byte) map[string][]byte {
	sealed := make([]byte, proto.SealedOverhead+40)
	var secret [32]byte
	secret[0] = 7
	return map[string][]byte{
		"voice":           voiceFrame(1),
		"ping":            proto.AppendPing(nil, proto.Ping{State: proto.PingMuted | proto.PingDeafened}),
		"share state":     proto.AppendShareState(nil, proto.ShareState{Flags: proto.ShareActive, Stream: 1, Width: 640, Height: 360, FPS: 15}),
		"watch":           proto.AppendWatch(nil, proto.Watch{Sharer: victim, On: true}),
		"video":           proto.AppendVideoWireC2S(nil, proto.VideoWire{Stream: 1, Seq: 9, Sealed: sealed}),
		"share sound":     proto.AppendShareAudioWireC2S(nil, proto.ShareAudioWire{Stream: 1, Sealed: sealed}),
		"viewer feedback": proto.AppendViewerFeedback(nil, proto.ViewerFeedback{Sharer: victim, Stream: 1, Flags: proto.FeedbackKeyframe, Nacks: []uint16{1, 2}}),
		"pairwise":        proto.AppendPairC2S(nil, victim, []byte{1, 2, 3}),
		"music state":     proto.AppendMusicStateWire(nil, proto.MusicStateWire{Flags: proto.MusicActive, Epoch: 1, Sealed: sealed}),
		"music audio":     proto.AppendMusicAudioWireC2S(nil, proto.MusicAudioWire{Epoch: 1, Seq: 9, Sealed: sealed}),
		"music meta":      proto.AppendMusicMetaWireC2S(nil, proto.MusicMetaWire{Epoch: 1, Version: 2, Kind: proto.MetaText, Sealed: sealed}),
		"music nack":      proto.AppendMusicNack(nil, proto.MusicNack{Epoch: 1, Seqs: []uint16{1, 2}}),
		"claim":           relaywire.AppendClaim(nil, relaywire.Claim{Seq: 1, Room: [8]byte{1}, Ed25519: [32]byte{1}}),
		"register invite": relaywire.AppendRegisterInvite(nil, relaywire.RegisterInvite{Seq: 2, ID: invID, Secret: secret, TTLSeconds: 60, Uses: 5}),
		"revoke invite":   relaywire.AppendRevokeInvite(nil, relaywire.RevokeInvite{Seq: 3, ID: invID}),
		"decide":          relaywire.AppendDecide(nil, relaywire.Decide{Seq: 4, WaitID: waitID, Decision: relaywire.DecideOnce, Pass: pass}),
		"push document":   relaywire.AppendPushDoc(nil, relaywire.PushDoc{Seq: 5, Kind: relaywire.DocRegistry, Xfer: 1, Count: 1, Chunk: registry}),
		"kick":            relaywire.AppendUserCmd(nil, relaywire.MsgKick, relaywire.UserCmd{Seq: 6, UID: victim}),
		"stop share":      relaywire.AppendUserCmd(nil, relaywire.MsgStopShare, relaywire.UserCmd{Seq: 7, UID: victim}),
		"stop music":      relaywire.AppendUserCmd(nil, relaywire.MsgStopMusic, relaywire.UserCmd{Seq: 8, UID: victim}),
		"server mute":     relaywire.AppendServerMute(nil, relaywire.ServerMute{Seq: 9, UID: victim, On: true}),
		"sync":            relaywire.AppendSync(nil, relaywire.Sync{Seq: 10}),
		"bye":             proto.AppendBye(nil, proto.ByeLeave),
	}
}

// Every message type a member of one room can send changes nothing in another and
// sends nothing there: neither over its own session, nor the same datagram under
// the session ID of each person of the other room.
func TestRoomsMatrixEveryMemberMessageAtAnotherRoom(t *testing.T) {
	bothWays(t, relaytest.Options{}, func(t *testing.T, from, to *rig) {
		attacker := relaytest.NewDevice(t)
		from.pushRegistry(1, relaytest.Entry(attacker, "M", true))
		from.ownerAway() // what is heard from here on is the other room's
		mark := from.wire.mark()
		vx, vy := pair2(to)
		video := share(vx, vy)
		video(100 * time.Millisecond)
		to.invite(invite.Options{})
		guest := relaytest.NewDevice(t)
		inv := to.invite(invite.Options{Uses: 3})
		if _, err := to.r.DialInvite(guest, inv); err != nil {
			t.Fatal(err)
		}
		waitID := to.waitWaiting(1)[0].ID
		pass, _ := to.owner.Pass(t, guest)
		msgs := memberMessages(t, vx.UserID(), waitID, inv.ID, pass, to.owner.Registry(t, 9))
		time.Sleep(time.Second)
		synctest.Wait()
		var theirs []uint32
		var hosts []string
		for _, d := range from.wire.after(mark, func(d memnet.Datagram) bool {
			return d.To.Addr() == relayHost && d.Payload[0] == proto.TypeData
		}) {
			if id := binary.BigEndian.Uint32(d.Payload[1:]); !slices.Contains(theirs, id) {
				theirs = append(theirs, id)
				hosts = append(hosts, d.From.Addr().String())
			}
		}
		if len(theirs) != 4 { // the owner, two members, one who waits
			t.Fatalf("%d sessions in the other room", len(theirs))
		}
		mc := from.member(attacker)
		synctest.Wait()
		srv := to.r.Srv()
		type state struct {
			info   server.RelayInfo
			users  []server.User
			policy server.SharePolicy
		}
		look := func() state {
			s := state{info: srv.RelayInfo(), users: srv.Users(), policy: srv.SharePolicy()}
			for i := range s.users {
				s.users[i].PingMs, s.users[i].LossPct = 0, 0
			}
			return s
		}
		before := look()
		if len(before.users) != 3 || !before.users[1].Sharing && !before.users[2].Sharing {
			t.Fatalf("setup: %+v", before.users)
		}
		p := newProbe(t, from, strangerHost)
		names := make([]string, 0, len(msgs))
		for name := range msgs {
			names = append(names, name)
		}
		slices.Sort(names)
		slices.SortStableFunc(names, func(a, b string) int { // the goodbye ends the session: last
			switch {
			case a == "bye":
				return 1
			case b == "bye":
				return -1
			}
			return 0
		})
		for _, name := range names {
			sent := from.wire.mark()
			if err := mc.SendPayload(msgs[name]); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			synctest.Wait()
			leaked := from.wire.after(sent, func(d memnet.Datagram) bool {
				return d.From.Addr() == relayHost && slices.Contains(hosts, d.To.Addr().String())
			})
			if len(leaked) != 0 {
				t.Errorf("%s: the other room was sent %d datagrams", name, len(leaked))
			}
			var own []byte
			for _, d := range from.wire.after(sent, func(d memnet.Datagram) bool {
				return d.From.Addr() == from.host(attacker) && d.Payload[0] == proto.TypeData
			}) {
				own = d.Payload
				break
			}
			if own == nil {
				t.Fatalf("%s: nothing was sent", name)
			}
			forged := from.wire.mark()
			for _, id := range theirs {
				p.send(withSession(own, id))
			}
			synctest.Wait()
			if out := from.fromRelay(forged); len(out) != 0 {
				t.Errorf("%s under another room's session ID: the relay sent %d datagrams", name, len(out))
			}
			if after := look(); after.info != before.info || after.policy != before.policy || !slices.Equal(after.users, before.users) {
				t.Errorf("%s: the other room changed: %+v, was %+v", name, after, before)
			}
		}
	})
}
