package relay_test

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/memnet"
	"squadvoice/internal/proto"
	"squadvoice/internal/relay"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaywire"
	"squadvoice/internal/server"
)

// Tests of the owner's manage session (docs/14, 14.5).

func (g *rig) manager() *relayctl.Manager {
	g.t.Helper()
	m, err := relayctl.DialManage(g.ctx, g.r.DialConfig(g.owner.Device))
	if err != nil {
		g.t.Fatalf("dial manage: %v", err)
	}
	g.t.Cleanup(m.Close)
	synctest.Wait()
	return m
}

func rooms(t *testing.T, m *relayctl.Manager) []relayctl.Room {
	t.Helper()
	list, err := m.List(context.Background())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	return list
}

// in is the rig of a room that was made over a manage session, with the owner in
// it.
func (g *rig) in(id e2e.RoomID, key [32]byte) *rig {
	g.t.Helper()
	o := &rig{t: g.t, r: g.r.In(key), nw: g.nw, wire: g.wire, owner: g.owner.In(id), ctx: g.ctx}
	o.ownerBack()
	synctest.Wait()
	return o
}

// rawSession is a handshaken transport session that sends whatever it is told to
// and reads the relay's answers from the network's record.
type rawSession struct {
	t    *testing.T
	p    *probe
	ps   *proto.Session
	init []byte
}

// initAt builds an Init with this timestamp.
func initAt(t *testing.T, kp proto.Keypair, room [32]byte, mode uint8, ts uint64) *proto.Initiator {
	t.Helper()
	in, err := proto.NewInitiator(kp, room, [32]byte{}, proto.InitPayload{Mode: mode, TimestampMs: ts})
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// finish reads the Response the relay sent to p; nil when it sent nothing.
func finish(t *testing.T, p *probe, in *proto.Initiator) *rawSession {
	t.Helper()
	r := p.replies()
	if len(r) == 0 {
		return nil
	}
	if len(r) != 1 {
		t.Fatalf("%d answers to an Init", len(r))
	}
	ps, _, err := in.Finish(r[0].Payload)
	if err != nil {
		t.Fatalf("bad Response: %v", err)
	}
	return &rawSession{t: t, p: p, ps: ps, init: in.Datagram()}
}

var rawHosts = netip.MustParseAddr("10.0.8.1")

func dialRaw(t *testing.T, g *rig, kp proto.Keypair, room [32]byte, mode uint8) *rawSession {
	t.Helper()
	p := newProbe(t, g, rawHosts)
	in := initAt(t, kp, room, mode, proto.DefaultStamper.Next())
	p.send(in.Datagram())
	s := finish(t, p, in)
	if s == nil {
		t.Fatalf("mode %d was not answered", mode)
	}
	return s
}

// send sends one payload and lets everything that follows at once happen.
func (s *rawSession) send(pl []byte) {
	s.t.Helper()
	d, err := s.ps.AppendData(nil, pl)
	if err != nil {
		s.t.Fatal(err)
	}
	s.p.send(d)
	synctest.Wait()
}

// got are the payloads the relay has sent this session since the last look.
func (s *rawSession) got() (out [][]byte) {
	s.t.Helper()
	for _, d := range s.p.replies() {
		pl, _, err := s.ps.Open(nil, d.Payload)
		if err != nil {
			s.t.Fatalf("an answer that does not open: %v", err)
		}
		out = append(out, pl)
	}
	return out
}

func isManageAnswer(pl []byte) bool {
	return len(pl) > 0 && pl[0] >= relaywire.MsgRoomCreated && pl[0] <= relaywire.MsgRoomList
}

func manageRequests(id e2e.RoomID) [][]byte {
	return [][]byte{
		relaywire.AppendCreateRoom(nil, relaywire.CreateRoom{Request: 1, Room: id}),
		relaywire.AppendDeleteRoom(nil, relaywire.DeleteRoom{Request: 2, Room: id}),
		relaywire.AppendListRooms(nil, relaywire.ListRooms{Request: 3}),
	}
}

func TestManageCreateListDelete(t *testing.T) {
	bubble(t, func(t *testing.T) {
		ctx := context.Background()
		g := newRig(t, relaytest.Options{MaxRooms: 3})
		m := g.manager()
		if list := rooms(t, m); len(list) != 1 || !list[0].First || list[0].ID != g.owner.Room || list[0].Key != g.r.Addr.Key || list[0].Members != 1 {
			t.Fatalf("the first list: %d rooms", len(list))
		}
		key, err := m.Create(ctx, roomID(2), 4)
		if err != nil {
			t.Fatal(err)
		}
		// Asked again, also with another capacity: the same room.
		if again, err := m.Create(ctx, roomID(2), 9); err != nil || again != key {
			t.Fatalf("created twice: %v", err)
		}
		b := g.in(roomID(2), key)
		b.pushRegistry(3, relaytest.Entry(relaytest.NewDevice(t), "D", true))
		list := rooms(t, m)
		if len(list) != 2 || list[1].First || list[1].ID != roomID(2) || list[1].Key != key || list[1].Members != 1 ||
			list[1].RegistryVersion != 3 || list[1].RulesVersion != 0 || b.r.Srv().RelayInfo().MaxMembers != 4 {
			t.Fatalf("the list with a second room: %+v", list[1:])
		}
		for name, c := range map[string]struct {
			id       e2e.RoomID
			capacity int
			want     error
		}{
			"a zero ID":           {e2e.RoomID{}, 0, relayctl.ErrRoomID},
			"the first room's ID": {g.owner.Room, 0, relayctl.ErrRoomID},
			"capacity 1":          {roomID(3), 1, relayctl.ErrCapacity},
			"capacity 17":         {roomID(3), 17, relayctl.ErrCapacity},
			"capacity 300":        {roomID(3), 300, relayctl.ErrCapacity},
		} {
			if _, err := m.Create(ctx, c.id, c.capacity); !errors.Is(err, c.want) {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if _, err := m.Create(ctx, roomID(3), 0); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Create(ctx, roomID(4), 0); !errors.Is(err, relayctl.ErrTooMany) {
			t.Fatalf("a fourth room of three: %v", err)
		}
		if err := m.Delete(ctx, g.owner.Room); !errors.Is(err, relayctl.ErrFirstRoom) {
			t.Fatalf("deleting the first room: %v", err)
		}
		if err := m.Delete(ctx, roomID(9)); !errors.Is(err, relayctl.ErrNoRoom) {
			t.Fatalf("deleting a room that never was: %v", err)
		}
		if err := m.Delete(ctx, roomID(2)); err != nil {
			t.Fatal(err)
		}
		if !done(b.oc.Done()) {
			t.Fatal("the deleted room is still connected")
		}
		if err := m.Delete(ctx, roomID(2)); err != nil {
			t.Fatalf("deleting a deleted room: %v", err)
		}
		if _, err := m.Create(ctx, roomID(2), 0); !errors.Is(err, relayctl.ErrRoomID) {
			t.Fatalf("the ID of a deleted room: %v", err)
		}
		if list := rooms(t, m); len(list) != 2 || list[1].ID != roomID(3) {
			t.Fatalf("after the delete: %d rooms", len(list))
		}
	})
}

// Only the owner, with the first room's key, gets an answer to ModeManage. Anyone
// else gets what an invalid Init gets: not one datagram, from the relay to anybody.
func TestManageSilentForEveryoneButTheOwner(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{Watch: productWatch, StatusEvery: productStatus})
		b := addRoom(t, g, roomID(2))
		member, guest, waiting, removed := relaytest.NewDevice(t), relaytest.NewDevice(t), relaytest.NewDevice(t), relaytest.NewDevice(t)
		mc := g.joinRemember(removed, 1)
		g.pushRegistry(2, relaytest.Entry(member, "M", true))
		if !done(mc.Done()) {
			t.Fatal("setup: not removed")
		}
		g.member(member)
		g.joinOnce(guest)
		if _, err := g.r.DialInvite(waiting, g.invite(invite.Options{})); err != nil {
			t.Fatal(err)
		}
		g.waitWaiting(1)
		stranger := relaytest.NewDevice(t)

		silent := func(what string, kp proto.Keypair, key [32]byte) {
			t.Helper()
			synctest.Wait()
			p := newProbe(t, g, strangerHost)
			mark := g.wire.mark()
			p.send(initAt(t, kp, key, proto.ModeManage, proto.DefaultStamper.Next()).Datagram())
			synctest.Wait()
			if out := g.fromRelay(mark); len(out) != 0 {
				t.Fatalf("%s: the relay sent %d datagrams", what, len(out))
			}
			time.Sleep(time.Second)
			p.silent(0, what)
		}
		first := g.r.Addr.Key
		for name, kp := range map[string]proto.Keypair{"a stranger": stranger.Key, "a member": member.Key, "a guest": guest.Key,
			"a waiting person": waiting.Key, "a removed member": removed.Key} {
			silent(name+" at the first room", kp, first)
			silent(name+" at the second room", kp, b.r.Addr.Key)
		}
		// Rooms are managed with the first room's key alone, by the owner too.
		silent("the owner at the second room", g.owner.Key, b.r.Addr.Key)
		// The owner is answered, with one datagram.
		p := newProbe(t, g, strangerHost)
		in := initAt(t, g.owner.Key, first, proto.ModeManage, proto.DefaultStamper.Next())
		p.send(in.Datagram())
		if finish(t, p, in) == nil {
			t.Fatal("the owner was not answered")
		}

		// After reset-owner nobody is the owner, and then somebody else is.
		old := g.manager()
		res, err := relay.ResetOwner(g.r.Dir, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		until(t, productWatch+100*time.Millisecond, "the reset", func() bool { return !g.r.Srv().RelayInfo().OwnerSet })
		if !done(old.Done()) || !errors.Is(old.Err(), relayctl.ErrEnded) {
			t.Fatalf("the manage session outlived the reset: %v", old.Err())
		}
		silent("the old owner of an unclaimed relay", g.owner.Key, first)
		silent("a stranger at an unclaimed relay", stranger.Key, first)
		owner := relaytest.NewOwner(t)
		g.r.ClaimWith(owner, res.ClaimCode)
		silent("the previous owner", g.owner.Key, first)
		if _, err := relayctl.DialManage(g.ctx, g.r.DialConfig(g.owner.Device)); !errors.Is(err, relayctl.ErrNoManage) {
			t.Fatalf("the previous owner: %v", err)
		}
		m, err := relayctl.DialManage(g.ctx, g.r.DialConfig(owner.Device))
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		if list := rooms(t, m); len(list) != 1 || list[0].ID != owner.Room {
			t.Fatalf("the new owner lists %d rooms", len(list))
		}
	})
}

// How long DialManage takes to give up: the handshake timeout of 3 s, which ends
// with the retransmission round that passes it, and, when nothing answers, 1 s
// of probing and its last round.
const (
	manageSilent = 3250 * time.Millisecond
	manageGone   = manageSilent + time.Second
)

// What DialManage can and cannot tell apart, and how long it takes to.
func TestManageDialErrors(t *testing.T) {
	bubble(t, func(t *testing.T) {
		nw := memnet.New(1)
		r := newRelay(t, relaytest.Options{Net: nw})
		owner := relaytest.NewOwner(t)
		dial := func(d *relaytest.Device) (time.Duration, error) {
			start := time.Now()
			m, err := relayctl.DialManage(context.Background(), r.DialConfig(d))
			if err == nil {
				m.Close()
			}
			return time.Since(start), err
		}
		// Unclaimed, or not the owner: there, but silent about managing. An older
		// relay does the same.
		if d, err := dial(owner.Device); !errors.Is(err, relayctl.ErrNoManage) || d != manageSilent {
			t.Fatalf("an unclaimed relay: %v after %v", err, d)
		}
		r.Claim(owner)
		if d, err := dial(owner.Device); err != nil || d != 0 {
			t.Fatalf("the owner: %v after %v", err, d)
		}
		if _, err := dial(relaytest.NewDevice(t)); !errors.Is(err, relayctl.ErrNoManage) {
			t.Fatalf("a stranger: %v", err)
		}
		// Nothing there.
		nw.SetDefaultLink(memnet.Link{Blackout: true})
		if d, err := dial(owner.Device); !errors.Is(err, relayctl.ErrUnreachable) || d != manageGone {
			t.Fatalf("no relay: %v after %v", err, d)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3500*time.Millisecond)
		defer cancel()
		if _, err := relayctl.DialManage(ctx, r.DialConfig(owner.Device)); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a context that ends while probing: %v", err)
		}
	})
}

// Requests count on the manage session and nowhere else, and nothing else counts
// on the manage session.
func TestManageAndRoomSessionsDoNotMix(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		m := g.manager()
		key, err := m.Create(context.Background(), roomID(2), 0)
		if err != nil {
			t.Fatal(err)
		}
		member := relaytest.NewDevice(t)
		g.pushRegistry(1, relaytest.Entry(member, "M", true))
		mc := g.member(member)
		m.Close()
		g.oc.Close()

		// Room sessions, the member's and the owner's own, in both rooms.
		b := g.in(roomID(2), key)
		b.oc.Close()
		for name, s := range map[string]*rawSession{
			"the owner":                    dialRaw(t, g, g.owner.Key, g.r.Addr.Key, proto.ModeMember),
			"the owner in the second room": dialRaw(t, g, g.owner.Key, key, proto.ModeMember),
		} {
			s.send(proto.AppendPing(nil, proto.Ping{}))
			if len(s.got()) == 0 {
				t.Fatalf("setup: %s is not in", name)
			}
			for _, req := range append(manageRequests(roomID(3)), manageRequests(roomID(2))...) {
				s.send(req)
			}
			time.Sleep(time.Second)
			if slices.ContainsFunc(s.got(), isManageAnswer) {
				t.Fatalf("%s got an answer to a manage request", name)
			}
		}
		for _, req := range manageRequests(roomID(3)) {
			mc.SendPayload(req)
		}
		var answered int
		mc.SetRaw(func(pl []byte) {
			if isManageAnswer(pl) {
				answered++
			}
		})
		time.Sleep(time.Second)
		synctest.Wait()
		if list := g.r.Run.ListRooms(); answered != 0 || len(list) != 2 || list[1].ID != roomID(2) {
			t.Fatalf("requests on room sessions: %d answers, %d rooms", answered, len(list))
		}

		// The manage session.
		s := dialRaw(t, g, g.owner.Key, g.r.Addr.Key, proto.ModeManage)
		s.send(nil)
		var secret [32]byte
		secret[0] = 7
		g.ownerBack()
		before := g.r.Srv().RelayInfo()
		ownerUID := g.oc.UserID()
		docs := g.owner.Registry(t, 9)
		chunks, err := relaywire.Chunks(docs)
		if err != nil {
			t.Fatal(err)
		}
		for _, pl := range [][]byte{
			proto.AppendPing(nil, proto.Ping{State: proto.PingMuted}),
			relaywire.AppendRegisterInvite(nil, relaywire.RegisterInvite{Seq: 1, ID: invite.ID(secret), Secret: secret, TTLSeconds: 60, Uses: 1}),
			relaywire.AppendPushDoc(nil, relaywire.PushDoc{Seq: 2, Kind: relaywire.DocRegistry, Count: byte(len(chunks)), Chunk: chunks[0]}),
			relaywire.AppendUserCmd(nil, relaywire.MsgKick, relaywire.UserCmd{Seq: 3, UID: mc.UserID()}),
			relaywire.AppendServerMute(nil, relaywire.ServerMute{Seq: 4, UID: mc.UserID(), On: true}),
			relaywire.AppendSync(nil, relaywire.Sync{Seq: 5}),
			relaywire.AppendClaim(nil, relaywire.Claim{Seq: 6, Room: [8]byte{1}, Ed25519: [32]byte{1}}),
			proto.AppendPairC2S(nil, mc.UserID(), []byte{1, 2, 3}),
			proto.AppendPairC2S(nil, ownerUID, []byte{1, 2, 3}),
			{proto.MsgVoiceC2S, 0, 0, 0, 0, 0, 0, 0, 0},
			proto.AppendBye(nil, proto.ByeLeave),
		} {
			s.send(pl)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := s.got(); len(got) != 0 {
			t.Fatalf("the manage session was sent %d payloads, the first of type %#x", len(got), got[0][0])
		}
		if after := g.r.Srv().RelayInfo(); after != before {
			t.Fatalf("the room changed: %+v, was %+v", after, before)
		}
		if done(mc.Done()) || g.oc.UserID() != ownerUID {
			t.Fatal("a room message on the manage session did something")
		}
		// Still a manage session, after the Bye too.
		s.send(relaywire.AppendListRooms(nil, relaywire.ListRooms{Request: 4}))
		if got := s.got(); len(got) != 1 || got[0][0] != relaywire.MsgRoomList {
			t.Fatalf("the list after all that: %d answers", len(got))
		}
	})
}

// A manage session is no member: the first room is as it was, with its owner away.
func TestManageSessionIsNoMember(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{MaxMembers: 3})
		a, b, c := relaytest.NewDevice(t), relaytest.NewDevice(t), relaytest.NewDevice(t)
		g.pushRegistry(1, relaytest.Entry(a, "A", true), relaytest.Entry(b, "B", true), relaytest.Entry(c, "C", true))
		inv := g.invite(invite.Options{Uses: 3})
		g.ownerAway()
		before, users := g.r.Srv().RelayInfo(), len(g.r.Srv().Users())
		m := g.manager()
		time.Sleep(time.Minute)
		rooms(t, m) // the keepalive held it
		if after := g.r.Srv().RelayInfo(); after != before || after.OwnerHere || len(g.r.Srv().Users()) != users || len(g.r.Srv().Pending()) != 0 {
			t.Fatalf("the first room with a manage session: %+v, was %+v", after, before)
		}
		if list := rooms(t, m); list[0].Members != 0 || list[0].Waiting != 0 {
			t.Fatalf("the list counts it: %+v", list[0])
		}
		if _, err := g.r.TryDialInvite(relaytest.NewDevice(t), inv); err == nil {
			t.Fatal("an invite was taken with the owner away")
		}
		// One place stays free for the owner: two members, not three.
		ac, bc := g.member(a), g.member(b)
		if _, owner := ac.Admitted(); owner != 0 {
			t.Fatalf("the members are told of an owner, user %d", owner)
		}
		cc, err := g.r.DialMember(c)
		if err != nil {
			t.Fatal(err)
		}
		until(t, time.Second, "refused as full", func() bool {
			code, ok := cc.Status()
			return ok && code == proto.StatusFull
		})
		g.ownerBack()
		if done(ac.Done()) || done(bc.Done()) || g.r.Srv().RelayInfo().Members != 3 {
			t.Fatal("the owner did not get the free place")
		}
		rooms(t, m)
	})
}

// The owner's ordinary sessions and the manage session leave each other alone, and
// their Inits are not taken for replays or for one another's retries.
func TestManageBesideTheOwnersSessions(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		b := addRoom(t, g, roomID(2))
		m := g.manager()
		uid, buid := g.oc.UserID(), b.oc.UserID()
		g.ownerAway()
		g.ownerBack()
		time.Sleep(30 * time.Second)
		if done(b.oc.Done()) || done(m.Done()) || g.oc.UserID() != uid || b.oc.UserID() != buid {
			t.Fatal("one session disturbed another")
		}
		rooms(t, m)
		m.Close()

		// Both handshakes at once, the newer timestamp first, both unconfirmed.
		ts := proto.DefaultStamper.Next() + 10
		mp, op := newProbe(t, g, rawHosts), newProbe(t, g, netip.MustParseAddr("10.0.8.2"))
		min := initAt(t, g.owner.Key, g.r.Addr.Key, proto.ModeManage, ts+1)
		oin := initAt(t, g.owner.Key, g.r.Addr.Key, proto.ModeMember, ts)
		mp.send(min.Datagram())
		synctest.Wait()
		op.send(oin.Datagram())
		ms, os := finish(t, mp, min), finish(t, op, oin)
		if ms == nil || os == nil {
			t.Fatalf("answered: manage %v, member %v", ms != nil, os != nil)
		}
		ms.send(relaywire.AppendListRooms(nil, relaywire.ListRooms{Request: 1}))
		os.send(proto.AppendPing(nil, proto.Ping{}))
		if got := ms.got(); len(got) != 1 {
			t.Fatalf("the manage session lost its place to the member Init: %d answers", len(got))
		}
		if len(os.got()) == 0 {
			t.Fatal("the member session lost its place to the manage Init")
		}

		// The other order.
		ts += 10
		oin = initAt(t, g.owner.Key, g.r.Addr.Key, proto.ModeMember, ts+1)
		min = initAt(t, g.owner.Key, g.r.Addr.Key, proto.ModeManage, ts)
		op.send(oin.Datagram())
		synctest.Wait()
		mp.send(min.Datagram())
		if finish(t, op, oin) == nil || finish(t, mp, min) == nil {
			t.Fatal("not answered in the other order")
		}
	})
}

func TestManageReplayedAndOlderInits(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		ts := proto.DefaultStamper.Next() + 100
		p := newProbe(t, g, rawHosts)
		in := initAt(t, g.owner.Key, g.r.Addr.Key, proto.ModeManage, ts)
		p.send(in.Datagram())
		s := finish(t, p, in)
		// Sent again before the session is used: the same Response again.
		p.send(in.Datagram())
		if r := p.replies(); len(r) != 1 || r[0].Payload[0] != proto.TypeResponse {
			t.Fatalf("a retransmission got %d answers", len(r))
		}
		s.send(nil)
		replayer := newProbe(t, g, strangerHost)
		silent := func(what string, d []byte) {
			t.Helper()
			replayer.send(d)
			replayer.silent(time.Second, what)
		}
		silent("a replay of the live session's Init", s.init)
		silent("an older Init", initAt(t, g.owner.Key, g.r.Addr.Key, proto.ModeManage, ts-1).Datagram())
		silent("an Init with the same timestamp", initAt(t, g.owner.Key, g.r.Addr.Key, proto.ModeManage, ts).Datagram())
		// Replaced, or gone for silence: still a replay.
		in2 := initAt(t, g.owner.Key, g.r.Addr.Key, proto.ModeManage, ts+1)
		p.send(in2.Datagram())
		finish(t, p, in2).send(nil)
		silent("a replay of a replaced session's Init", s.init)
		time.Sleep(time.Minute)
		silent("a replay of an expired session's Init", in2.Datagram())
	})
}

// A newer manage session replaces the older one; a silent one ends.
func TestManageReplacedAndExpired(t *testing.T) {
	bubble(t, func(t *testing.T) {
		ctx := context.Background()
		g := newRig(t, relaytest.Options{})
		old := g.manager()
		rooms(t, old)
		m := g.manager()
		start := time.Now()
		if _, err := old.List(ctx); !errors.Is(err, relayctl.ErrNoAnswer) || time.Since(start) != 6*time.Second {
			t.Fatalf("the replaced session: %v after %v", err, time.Since(start))
		}
		if _, err := old.Create(ctx, roomID(2), 0); !errors.Is(err, relayctl.ErrNoAnswer) {
			t.Fatalf("the replaced session: %v", err)
		}
		if list := rooms(t, m); len(list) != 1 {
			t.Fatal("the replaced session made a room")
		}
		m.Close()
		if _, err := m.List(ctx); !errors.Is(err, relayctl.ErrClosed) {
			t.Fatalf("a closed session: %v", err)
		}

		s := dialRaw(t, g, g.owner.Key, g.r.Addr.Key, proto.ModeManage)
		s.send(nil)
		list := relaywire.AppendListRooms(nil, relaywire.ListRooms{Request: 1})
		time.Sleep(productSilence - time.Second)
		s.send(list)
		if len(s.got()) != 1 {
			t.Fatal("dropped before the silence timeout")
		}
		time.Sleep(productSilence + time.Second)
		s.send(list)
		if n := len(s.got()); n != 0 {
			t.Fatalf("a silent session answers after the timeout: %d", n)
		}
	})
}

// Requests and answers that are lost, doubled or late change nothing twice.
func TestManageLostAndRepeatedRequests(t *testing.T) {
	bubble(t, func(t *testing.T) {
		ctx := context.Background()
		g := newRig(t, relaytest.Options{})
		m := g.manager()
		relayIP, owner := relayHost, g.r.DeviceHost(g.owner.Device).IP()
		// The answers are lost for a second: the request is done once.
		g.nw.SetLink(relayIP, owner, memnet.Link{Blackout: true})
		time.AfterFunc(time.Second, func() { g.nw.SetLink(relayIP, owner, memnet.Link{}) })
		mark, start := g.wire.mark(), time.Now()
		key, err := m.Create(ctx, roomID(2), 0)
		if err != nil || time.Since(start) != 1200*time.Millisecond {
			t.Fatalf("create with lost answers: %v after %v", err, time.Since(start))
		}
		lost := g.wire.after(mark, func(d memnet.Datagram) bool { return d.Dropped && d.From.Addr() == relayIP })
		if len(lost) < 4 || len(g.r.Run.ListRooms()) != 2 {
			t.Fatalf("%d lost answers, %d rooms", len(lost), len(g.r.Run.ListRooms()))
		}
		// Half of everything is lost, both ways (seeded), and every datagram of the
		// owner arrives after up to 500 ms, so that late ones arrive out of order.
		lossy := memnet.Link{Loss: 0.5, Jitter: 500 * time.Millisecond}
		g.nw.SetLink(relayIP, owner, lossy)
		g.nw.SetLink(owner, relayIP, lossy)
		m.Timeout = time.Minute
		for i := byte(3); i <= 7; i++ {
			if _, err := m.Create(ctx, roomID(i), 0); err != nil {
				t.Fatalf("create %d: %v", i, err)
			}
			if err := m.Delete(ctx, roomID(i)); err != nil {
				t.Fatalf("delete %d: %v", i, err)
			}
		}
		if list := rooms(t, m); len(list) != 2 || list[1].Key != key {
			t.Fatalf("%d rooms at the end", len(list))
		}
		g.nw.SetLink(relayIP, owner, memnet.Link{})
		g.nw.SetLink(owner, relayIP, memnet.Link{})
		m.Close()

		// The same requests, played by hand.
		s := dialRaw(t, g, g.owner.Key, g.r.Addr.Key, proto.ModeManage)
		ask := func(pl []byte) []byte {
			t.Helper()
			s.send(pl)
			got := s.got()
			if len(got) != 1 {
				t.Fatalf("%d answers", len(got))
			}
			return got[0]
		}
		create := func(req uint32, id e2e.RoomID) []byte {
			return ask(relaywire.AppendCreateRoom(nil, relaywire.CreateRoom{Request: req, Room: id}))
		}
		del := func(req uint32, id e2e.RoomID) byte {
			a, err := relaywire.ParseRoomAck(ask(relaywire.AppendDeleteRoom(nil, relaywire.DeleteRoom{Request: req, Room: id})))
			if err != nil || a.Request != req {
				t.Fatalf("ack: %v", err)
			}
			return a.Code
		}
		c1, err1 := relaywire.ParseRoomCreated(create(1, roomID(8)))
		c2, err2 := relaywire.ParseRoomCreated(create(1, roomID(8)))
		c3, err3 := relaywire.ParseRoomCreated(create(2, roomID(8)))
		if err := errors.Join(err1, err2, err3); err != nil || c1.Key != c2.Key || c1.Key != c3.Key || c3.Request != 2 || len(g.r.Run.ListRooms()) != 3 {
			t.Fatalf("two creates of one ID: %v", err)
		}
		if a, b := del(3, roomID(8)), del(3, roomID(8)); a != relaywire.RoomOK || b != relaywire.RoomOK {
			t.Fatalf("a delete twice: %d, %d", a, b)
		}
		// A create that was on the way while the room was deleted.
		if a, err := relaywire.ParseRoomAck(create(1, roomID(8))); err != nil || a.Code != relaywire.RoomBadID || len(g.r.Run.ListRooms()) != 2 {
			t.Fatalf("a late create: %v, %d rooms", err, len(g.r.Run.ListRooms()))
		}
	})
}

// A list of more than one page is one list, also when rooms change between pages.
func TestManageListPages(t *testing.T) {
	bubble(t, func(t *testing.T) {
		ctx := context.Background()
		g := newRig(t, relaytest.Options{MaxRooms: relay.MaxRoomsLimit})
		m := g.manager()
		for i := 1; i < relay.MaxRoomsLimit; i++ {
			if _, err := m.Create(ctx, roomID(byte(i)), 0); err != nil {
				t.Fatalf("create %d: %v", i, err)
			}
		}
		check := func(list []relayctl.Room) {
			t.Helper()
			want := g.r.Run.ListRooms()
			if len(list) != len(want) {
				t.Fatalf("%d rooms, want %d", len(list), len(want))
			}
			for i, r := range want {
				if list[i].ID != r.ID || list[i].Key != r.Key || list[i].First != r.First {
					t.Fatalf("room %d differs", i)
				}
			}
		}
		if list := rooms(t, m); len(list) != relay.MaxRoomsLimit {
			t.Fatalf("%d rooms", len(list))
		} else {
			check(list)
		}
		time.Sleep(2 * time.Second) // the rate limit
		// 100 ms each way. A room of the first page goes while the second page is on
		// its way: the two pages would miss the room that moved up.
		relayIP, owner := relayHost, g.r.DeviceHost(g.owner.Device).IP()
		g.nw.SetLink(relayIP, owner, memnet.Link{Latency: 100 * time.Millisecond})
		g.nw.SetLink(owner, relayIP, memnet.Link{Latency: 100 * time.Millisecond})
		time.AfterFunc(250*time.Millisecond, func() {
			if err := g.r.Run.DeleteRoom(roomID(1)); err != nil {
				t.Error(err)
			}
		})
		start := time.Now()
		list := rooms(t, m)
		if d := time.Since(start); d != 800*time.Millisecond { // two pages, twice
			t.Fatalf("took %v", d)
		}
		check(list)
		// The same when one room goes and another comes, so that the total is the same
		// and only the generation tells the pages apart.
		time.Sleep(2 * time.Second)
		time.AfterFunc(250*time.Millisecond, func() {
			if err := g.r.Run.DeleteRoom(roomID(2)); err != nil {
				t.Error(err)
			}
			if _, err := g.r.Run.CreateRoom(roomID(40), 0); err != nil {
				t.Error(err)
			}
		})
		check(rooms(t, m))
		time.Sleep(2 * time.Second)
		// A list that never holds still is an error, not a wrong list.
		n := byte(3)
		for _, at := range []time.Duration{250, 650, 1050} {
			time.AfterFunc(at*time.Millisecond, func() {
				if err := g.r.Run.DeleteRoom(roomID(n)); err != nil {
					t.Error(err)
				}
				n++
			})
		}
		if _, err := m.List(ctx); !errors.Is(err, relayctl.ErrListChanged) {
			t.Fatalf("list: %v", err)
		}
	})
}

// ------------------------------------------------------------------------ I4

// Members of any room are sent the same, datagram for datagram and at the same
// times, whether rooms are created, listed and deleted beside them or not.
func TestManageMembersSeeNothingOfIt(t *testing.T) {
	member, other := relaytest.NewDevice(t), relaytest.NewDevice(t)
	owner := relaytest.NewOwner(t)
	run := func(t *testing.T, managed bool) (seen []string) {
		bubble(t, func(t *testing.T) {
			nw := memnet.New(1)
			r := newRelay(t, relaytest.Options{Net: nw})
			g := &rig{t: t, r: r, nw: nw, wire: capture(nw), owner: owner, ctx: context.Background()}
			g.oc = r.Claim(owner)
			b := addRoom(t, g, roomID(2))
			g.pushRegistry(1, relaytest.Entry(member, "M", true))
			b.pushRegistry(1, relaytest.Entry(other, "O", true))
			synctest.Wait()
			g.member(member)
			b.member(other)
			hosts := []netip.Addr{g.host(member), g.host(other), g.host(owner.Device)}
			time.Sleep(time.Second)
			mark, start := g.wire.mark(), time.Now()
			ownerPort := map[netip.AddrPort]bool{}
			for _, d := range g.wire.after(0, func(d memnet.Datagram) bool { return d.From.Addr() == hosts[2] }) {
				ownerPort[d.From] = true
			}
			if managed {
				m := g.manager()
				for i := byte(10); i < 16; i++ {
					time.Sleep(700 * time.Millisecond)
					if _, err := m.Create(context.Background(), roomID(i), 0); err != nil {
						t.Fatal(err)
					}
					rooms(t, m)
					if i%2 == 0 {
						if err := m.Delete(context.Background(), roomID(i)); err != nil {
							t.Fatal(err)
						}
					}
				}
				if len(g.r.Run.ListRooms()) != 5 {
					t.Fatal("setup: nothing was managed")
				}
			}
			time.Sleep(20*time.Second - time.Since(start))
			synctest.Wait()
			// Every datagram to a member, or to a room session of the owner.
			for _, d := range g.wire.after(mark, func(d memnet.Datagram) bool {
				if d.From.Addr() != relayHost || d.At.Sub(start) <= 0 || d.At.Sub(start) >= 20*time.Second {
					return false
				}
				return d.To.Addr() == hosts[0] || d.To.Addr() == hosts[1] || ownerPort[d.To]
			}) {
				seen = append(seen, fmt.Sprintf("%v %v %d %d", d.At.Sub(start), d.To.Addr(), d.Payload[0], len(d.Payload)))
			}
		})
		slices.Sort(seen)
		return seen
	}
	var quietRun, busy []string
	t.Run("alone", func(t *testing.T) { quietRun = run(t, false) })
	t.Run("managed", func(t *testing.T) { busy = run(t, true) })
	if len(quietRun) < 100 {
		t.Fatalf("only %d datagrams", len(quietRun))
	}
	if !slices.Equal(quietRun, busy) {
		i := 0
		for i < min(len(quietRun), len(busy)) && quietRun[i] == busy[i] {
			i++
		}
		t.Errorf("%d datagrams alone, %d while rooms are managed; first difference at %d: %v / %v",
			len(quietRun), len(busy), i, quietRun[i:min(i+3, len(quietRun))], busy[i:min(i+3, len(busy))])
	}
}

// The wire formats bound what relaywire does not import.
func TestManageWireBounds(t *testing.T) {
	if relaywire.MaxRooms != relay.MaxRoomsLimit || server.MaxUsers != 16 || server.MaxWaiting > 16 {
		t.Fatal("the room list cannot carry what a relay holds")
	}
}
