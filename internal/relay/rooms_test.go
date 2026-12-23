package relay_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/memnet"
	"squadvoice/internal/proto"
	"squadvoice/internal/relay"
	"squadvoice/internal/relay/relaytest"
)

// Tests of several rooms on one relay (docs/14). I1 to I7 are the rules of 14.3.

var relayHost = netip.MustParseAddr("10.0.0.1")

func roomID(b byte) e2e.RoomID { return e2e.RoomID{b, 0x72, 0x6f, 0x6f, 0x6d, b, b, b} }

// addRoom creates a room on the relay of g, with the same owner device, who joins
// it. The result is a rig of that room: everything a rig does happens there.
func addRoom(t *testing.T, g *rig, id e2e.RoomID) *rig {
	t.Helper()
	key, err := g.r.Run.CreateRoom(id, 0)
	if err != nil {
		t.Fatalf("create room: %v", err)
	}
	o := &rig{t: t, r: g.r.In(key), nw: g.nw, wire: g.wire, owner: g.owner.In(id), ctx: g.ctx}
	o.ownerBack()
	synctest.Wait()
	return o
}

// pair is a relay with two rooms, the owner in both.
func twoRooms(t *testing.T, o relaytest.Options) (a, b *rig) {
	t.Helper()
	a = newRig(t, o)
	return a, addRoom(t, a, roomID(2))
}

// bothWays runs a check from room A to room B and from B to A, each in a relay of
// its own.
func bothWays(t *testing.T, o relaytest.Options, f func(t *testing.T, from, to *rig)) {
	t.Helper()
	for _, dir := range []string{"first to second", "second to first"} {
		t.Run(dir, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				a, b := twoRooms(t, o)
				if dir == "second to first" {
					a, b = b, a
				}
				f(t, a, b)
			})
		})
	}
}

// fromRelay counts what the relay sent since mark.
func (g *rig) fromRelay(mark int) []memnet.Datagram {
	return g.wire.after(mark, func(d memnet.Datagram) bool { return d.From.Addr() == relayHost })
}

// sessionIDs are the session IDs a device's host has used since mark.
func (g *rig) sessionIDs(mark int, ip netip.Addr) []uint32 {
	var out []uint32
	for _, d := range g.wire.after(mark, func(d memnet.Datagram) bool {
		return d.From.Addr() == ip && len(d.Payload) > proto.DataHeaderLen && d.Payload[0] == proto.TypeData
	}) {
		if id := binary.BigEndian.Uint32(d.Payload[1:]); !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func (g *rig) host(d *relaytest.Device) netip.Addr { return g.r.DeviceHost(d).IP() }

func initAs(t *testing.T, kp proto.Keypair, room [32]byte, psk [32]byte, p proto.InitPayload) []byte {
	t.Helper()
	p.TimestampMs = uint64(time.Now().UnixMilli()) + 1000
	in, err := proto.NewInitiator(kp, room, psk, p)
	if err != nil {
		t.Fatal(err)
	}
	return in.Datagram()
}

// ofOtherVersion turns an Init into one of another protocol version with a
// valid mac1 for key.
func ofOtherVersion(d []byte, key [32]byte) []byte {
	d = slices.Clone(d)
	d[1] = proto.Version + 1
	mac1(key, d)
	return d
}

func withSession(d []byte, id uint32) []byte {
	d = slices.Clone(d)
	binary.BigEndian.PutUint32(d[1:], id)
	return d
}

// ------------------------------------------------------------------------ I1

// I1: a key that is a member of one room gets no reply of any kind from another,
// whatever it sends, and the answer is the same as for a room that does not
// exist. The attacker has everything a member of its room has: the device key,
// its room's public key, its invites, its live session and its datagrams.
func TestRoomsI1NoReplyFromAnotherRoom(t *testing.T) {
	bothWays(t, relaytest.Options{}, func(t *testing.T, from, to *rig) {
		member, other := relaytest.NewDevice(t), relaytest.NewDevice(t)
		from.pushRegistry(1, relaytest.Entry(member, "M", true))
		to.pushRegistry(1, relaytest.Entry(other, "O", true))
		inv := from.invite(invOpts())
		mark := from.wire.mark()
		mc, oc := from.member(member), to.member(other)
		mc.SendPayload(proto.AppendPing(nil, proto.Ping{}))
		oc.SendPayload(proto.AppendPing(nil, proto.Ping{}))
		synctest.Wait()
		theirs := to.sessionIDs(mark, to.host(other))
		var own []byte // a sealed datagram of the attacker's own session
		for _, d := range from.wire.after(mark, func(d memnet.Datagram) bool {
			return d.From.Addr() == from.host(member) && d.Payload[0] == proto.TypeData
		}) {
			own = d.Payload
		}
		if len(theirs) != 1 || own == nil {
			t.Fatalf("setup: %d session IDs of the other room's member", len(theirs))
		}
		nowhere, err := proto.GenerateKeypair() // a room that does not exist
		if err != nil {
			t.Fatal(err)
		}
		p := newProbe(t, from, strangerHost)
		before := to.r.Srv().RelayInfo()

		// What it takes to address a room is its public key, which only its invites
		// carry: a member of another room has no datagram of its own that reaches it.
		// Everything below is sent, and the relay sends nothing at all, to anybody.
		all := from.wire.mark()
		modes := []proto.InitPayload{{Mode: proto.ModeMember}, {Mode: proto.ModeInvite, InviteID: inv.ID}, {Mode: proto.ModeClaim, Claim: [32]byte{1}}}
		for _, m := range modes {
			d := initAs(t, member.Key, nowhere.Public, [32]byte{}, m)
			p.send(d)
			p.send(ofOtherVersion(d, nowhere.Public))
		}
		for _, id := range theirs {
			p.send(withSession(own, id)) // the attacker's own datagram under their session ID
			junk := bytes.Repeat([]byte{0x5a}, 80)
			junk[0] = proto.TypeData
			p.send(withSession(junk, id))
		}
		p.send([]byte{proto.TypeCookieReply, proto.Version})
		if out := from.fromRelay(all); len(out) != 0 {
			synctest.Wait()
			t.Fatalf("the relay sent %d datagrams, the first % x", len(out), out[0].Payload[:8])
		}
		synctest.Wait()
		if out := from.fromRelay(all); len(out) != 0 {
			t.Fatalf("the relay sent %d datagrams, the first % x", len(out), out[0].Payload[:8])
		}
		// A flood that would make any room ask for cookies is silent as well.
		for i := 0; i < 500; i++ {
			d := initAs(t, member.Key, nowhere.Public, [32]byte{}, modes[0])
			p.send(d)
		}
		synctest.Wait()
		if out := from.fromRelay(all); len(out) != 0 {
			t.Fatalf("a flood got %d datagrams back", len(out))
		}
		// Through the app's own dial: the member of one room is not one of the other.
		to.refused(member)
		if out := from.wire.after(all, func(d memnet.Datagram) bool {
			return d.From.Addr() == relayHost && d.To.Addr() == from.host(member) && d.Payload[0] != proto.TypeData
		}); len(out) != 0 {
			t.Fatalf("the dial was answered: %d datagrams", len(out))
		}
		if after := to.r.Srv().RelayInfo(); after != before {
			t.Fatalf("the other room changed: %+v, was %+v", after, before)
		}
		select {
		case <-oc.Done():
			t.Fatal("the other room's member was disconnected")
		default:
		}
	})
}

// Somebody who has a room's public key (it was in an invite they got) and is not a
// member gets from that room what a stranger gets from a relay with one room:
// nothing, except that a busy room asks for a cookie and an app of another
// protocol version is told to update. Both need the key itself (docs/14, 14.3).
func TestRoomsI1WhoHasARoomKeyAndNoMembership(t *testing.T) {
	bothWays(t, relaytest.Options{}, func(t *testing.T, from, to *rig) {
		member := relaytest.NewDevice(t)
		from.pushRegistry(1, relaytest.Entry(member, "M", true))
		inv := from.invite(invOpts())
		from.member(member)
		synctest.Wait()
		p := newProbe(t, from, strangerHost)
		all := from.wire.mark()
		key := to.r.Addr.Key
		for _, m := range []proto.InitPayload{{Mode: proto.ModeMember}, {Mode: proto.ModeInvite, InviteID: inv.ID}, {Mode: proto.ModeClaim, Claim: [32]byte{1}}} {
			p.send(initAs(t, member.Key, key, inv.Secret, m))
		}
		synctest.Wait()
		if out := from.fromRelay(all); len(out) != 0 {
			t.Fatalf("an Init of a non-member got %d datagrams", len(out))
		}
		p.send(ofOtherVersion(initAs(t, member.Key, key, [32]byte{}, proto.InitPayload{Mode: proto.ModeMember}), key))
		synctest.Wait()
		if out := from.fromRelay(all); len(out) != 1 || out[0].Payload[0] != proto.TypeUpdateRequired {
			t.Fatalf("another version: %d datagrams", len(out))
		}
	})
}

// ------------------------------------------------------------------------ I2

// I2: what the owner signs or issues for one room is refused in another, when it
// is sent there again, when a guest brings it, and when it is on the disk.
func TestRoomsI2WhatIsSignedForOneRoomIsRefusedInAnother(t *testing.T) {
	bothWays(t, relaytest.Options{}, func(t *testing.T, from, to *rig) {
		ctx := context.Background()
		d := relaytest.NewDevice(t)
		registry := from.owner.Registry(t, 5, relaytest.Entry(d, "D", true))
		rules := from.owner.Rules(t, 5, e2e.PolicyNobody, e2e.PolicyNobody, 100, true)
		if err := from.oc.Controller().PushRegistry(ctx, registry); err != nil {
			t.Fatal(err)
		}
		if err := from.oc.Controller().PushRules(ctx, rules); err != nil {
			t.Fatal(err)
		}
		if err := to.oc.Controller().PushRegistry(ctx, registry); err == nil {
			t.Fatal("a registry of another room was taken")
		}
		if err := to.oc.Controller().PushRules(ctx, rules); err == nil {
			t.Fatal("rules of another room were taken")
		}
		if in := to.r.Srv().RelayInfo(); in.RegistryVersion != 0 || in.RulesVersion != 0 || in.Locked {
			t.Fatalf("after the refusals: %+v", in)
		}
		to.refused(d)
		// An invite of one room does not open the other's waiting room.
		inv := from.invite(invite.Options{Uses: 5})
		guest := relaytest.NewDevice(t)
		if _, err := to.r.TryDialInvite(guest, inv); err == nil {
			t.Fatal("an invite of another room was answered")
		}
		// Nor does a pass of one room admit in the other.
		if _, err := to.r.DialInvite(guest, to.invite(invite.Options{})); err != nil {
			t.Fatal(err)
		}
		w := to.waitWaiting(1)
		pass, _ := from.owner.Pass(t, guest)
		if err := to.oc.Controller().AllowOnce(ctx, w[0].ID, pass); err == nil {
			t.Fatal("a guest pass of another room admitted")
		}
		if in := to.r.Srv().RelayInfo(); in.Passes != 0 || in.Waiting != 1 || in.Members != 1 {
			t.Fatalf("after the pass: %+v", in)
		}
		// The move to another relay is checked by the members, against their room.
		move, err := (&e2e.RelayMove{Room: from.owner.Room, Version: 1, Address: []byte("an address")}).Sign(from.owner.Sign)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e2e.VerifyRelayMove(move, from.owner.Room, from.owner.ID.Ed25519); err != nil {
			t.Fatal(err)
		}
		if _, err := e2e.VerifyRelayMove(move, to.owner.Room, from.owner.ID.Ed25519); err == nil {
			t.Fatal("a relay move of another room verifies")
		}
	})
}

// Documents copied into another room's directory, as a relay replaying them
// itself would hold them, keep the relay from starting.
func TestRoomsI2CopiedDocumentsOnDiskRefuseToStart(t *testing.T) {
	for _, file := range []string{relay.RegistryFile, relay.RulesFile} {
		for _, toFirst := range []bool{false, true} {
			t.Run(file+map[bool]string{false: " into the second room", true: " into the first room"}[toFirst], func(t *testing.T) {
				bubble(t, func(t *testing.T) {
					a, b := twoRooms(t, relaytest.Options{})
					src := a
					if toFirst {
						src = b
					}
					src.pushRegistry(1, relaytest.Entry(relaytest.NewDevice(t), "D", true))
					src.pushRules(1, e2e.PolicyEveryone, e2e.PolicyEveryone, 0, false)
					synctest.Wait()
					a.oc.Close()
					b.oc.Close()
					a.r.Stop()
					dirs := []string{a.r.Dir, onlyRoomDir(t, a.r.Dir)}
					from, to := dirs[0], dirs[1]
					if toFirst {
						from, to = to, from
					}
					copyFile(t, filepath.Join(from, file), filepath.Join(to, file))
					if err := startErr(a.r.Dir); !errors.Is(err, relay.ErrCorrupt) {
						t.Fatalf("started with a copied document: %v", err)
					}
				})
			})
		}
	}
}

// Room IDs and keys are unique on a relay.
func TestRoomsI2RoomIDsAreUnique(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a, b := twoRooms(t, relaytest.Options{})
		if _, err := a.r.Run.CreateRoom(a.owner.Room, 0); !errors.Is(err, relay.ErrRoomID) {
			t.Fatalf("a room with the first room's ID: %v", err)
		}
		if _, err := a.r.Run.CreateRoom(e2e.RoomID{}, 0); !errors.Is(err, relay.ErrRoomID) {
			t.Fatalf("a room with a zero ID: %v", err)
		}
		again, err := a.r.Run.CreateRoom(b.owner.Room, 4)
		if err != nil || again != b.r.Addr.Key || len(a.r.Run.ListRooms()) != 2 {
			t.Fatalf("creating a room twice made %d rooms: %v", len(a.r.Run.ListRooms()), err)
		}
		a.oc.Close()
		b.oc.Close()
		a.r.Stop()
		dir := onlyRoomDir(t, a.r.Dir)
		copyDir(t, dir, filepath.Join(filepath.Dir(dir), strings.Repeat("ab", 16)))
		if err := startErr(a.r.Dir); !errors.Is(err, relay.ErrCorrupt) {
			t.Fatalf("started with two rooms of one ID: %v", err)
		}
	})
}

// ------------------------------------------------------------------------ I3

// I3: what the owner does to a person in one room changes nothing in another.
// One device is a member of both.
func TestRoomsI3KickBanMuteLockStayInTheirRoom(t *testing.T) {
	bothWays(t, relaytest.Options{}, func(t *testing.T, here, there *rig) {
		ctx := context.Background()
		d := relaytest.NewDevice(t)
		here.pushRegistry(1, relaytest.Entry(d, "D", true))
		there.pushRegistry(1, relaytest.Entry(d, "D", true))
		hc, tc := here.member(d), there.member(d)

		if err := here.oc.Controller().ServerMute(ctx, hc.UserID(), true); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		muted := func(g *rig) (n int) {
			for _, u := range g.r.Srv().Users() {
				if u.ServerMuted {
					n++
				}
			}
			return n
		}
		if muted(here) != 1 || muted(there) != 0 {
			t.Fatalf("muted here %d, there %d", muted(here), muted(there))
		}
		here.pushRules(1, e2e.PolicyNobody, e2e.PolicyNobody, 100, true)
		if !here.r.Srv().Locked() || there.r.Srv().Locked() || there.r.Srv().SharePolicy() != 0 ||
			there.r.Srv().MusicPolicy() != 0 || there.r.Srv().ShareUploadLimit() != 0 {
			t.Fatal("the rules of one room apply in the other")
		}
		// A locked room takes no new person; the other one still does.
		if _, err := there.r.DialInvite(relaytest.NewDevice(t), there.invite(invite.Options{})); err != nil {
			t.Fatal(err)
		}
		there.waitWaiting(1)

		if err := here.oc.Controller().Kick(ctx, hc.UserID()); err != nil {
			t.Fatal(err)
		}
		if !done(hc.Done()) {
			t.Fatal("not kicked")
		}
		here.refused(d)
		if done(tc.Done()) {
			t.Fatal("a kick in one room disconnected the person in the other")
		}
		// Banned here, and still free to reconnect there.
		tc.Close()
		synctest.Wait()
		there.member(d)
		if muted(there) != 0 {
			t.Fatal("muted after the reconnect there")
		}
	})
}

func TestRoomsI3AllowingAPersonAllowsThemInOneRoom(t *testing.T) {
	bothWays(t, relaytest.Options{}, func(t *testing.T, here, there *rig) {
		remembered, once := relaytest.NewDevice(t), relaytest.NewDevice(t)
		rc := here.joinRemember(remembered, 1)
		oc, _ := here.joinOnce(once)
		rc.Abandon()
		oc.Abandon()
		synctest.Wait()
		there.refused(remembered)
		there.refused(once)
		if in := there.r.Srv().RelayInfo(); in.RegistryVersion != 0 || in.Passes != 0 || in.Invites != 0 || in.Members != 1 {
			t.Fatalf("the other room: %+v", in)
		}
		here.member(remembered)
		here.member(once)
	})
}

// ------------------------------------------------------------------------ I4

// I4: what a member is sent does not depend on the other rooms: it is the same,
// datagram for datagram, on a relay that has one room and on one where seven more
// are busy. The owner's view of its room is the same as well.
func TestRoomsI4NothingSentToAMemberHintsAtAnotherRoom(t *testing.T) {
	member, quiet := relaytest.NewDevice(t), relaytest.NewDevice(t)
	owner := relaytest.NewOwner(t)
	run := func(t *testing.T, others int) (got, ownerGot []string) {
		var mu sync.Mutex
		bubble(t, func(t *testing.T) {
			nw := memnet.New(1)
			r := newRelay(t, relaytest.Options{Net: nw})
			g := &rig{t: t, r: r, nw: nw, wire: capture(nw), owner: owner, ctx: context.Background()}
			g.oc = r.Claim(owner)
			var rooms []*rig
			for i := 0; i < others; i++ {
				o := addRoom(t, g, roomID(byte(10+i)))
				d := relaytest.NewDevice(t)
				o.pushRegistry(1, relaytest.Entry(d, "X", true))
				o.pushRules(1, e2e.PolicyNobody, e2e.PolicyNobody, 100, true)
				o.member(d)
				rooms = append(rooms, o)
			}
			synctest.Wait()
			g.pushRegistry(1, relaytest.Entry(member, "M", true), relaytest.Entry(quiet, "Q", true))
			record := func(into *[]string) func([]byte) {
				return func(pl []byte) {
					if pl[0] == proto.MsgPong {
						pl = pl[:1] // a random token
					}
					mu.Lock()
					*into = append(*into, hex.EncodeToString(pl))
					mu.Unlock()
				}
			}
			g.oc.SetRaw(record(&ownerGot))
			mc := g.member(member)
			mc.SetRaw(record(&got))
			g.member(quiet)
			time.Sleep(30 * time.Second)
			synctest.Wait()
		})
		return got, ownerGot
	}
	var alone, ownerAlone, crowded, ownerCrowded []string
	t.Run("one room", func(t *testing.T) { alone, ownerAlone = run(t, 0) })
	t.Run("eight rooms", func(t *testing.T) { crowded, ownerCrowded = run(t, 7) })
	if len(alone) < 10 || len(ownerAlone) < 10 {
		t.Fatalf("only %d and %d payloads", len(alone), len(ownerAlone))
	}
	if !slices.Equal(alone, crowded) {
		t.Errorf("a member is sent %d payloads alone and %d beside other rooms, or others", len(alone), len(crowded))
	}
	if !slices.Equal(ownerAlone, ownerCrowded) {
		t.Errorf("the owner is sent %d payloads alone and %d beside other rooms, or others", len(ownerAlone), len(ownerCrowded))
	}
}

// ------------------------------------------------------------------------ I6

// I6: a deleted room is silent at once, its key is erased, and no new room gets
// its key or ID.
func TestRoomsI6DeletedRoom(t *testing.T) {
	for _, victim := range []int{0, 1} {
		t.Run([]string{"the older room", "the newer room"}[victim], func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				first := newRig(t, relaytest.Options{})
				rooms := []*rig{addRoom(t, first, roomID(2)), addRoom(t, first, roomID(3))}
				gone, kept := rooms[victim], rooms[1-victim]
				d, k := relaytest.NewDevice(t), relaytest.NewDevice(t)
				gone.pushRegistry(1, relaytest.Entry(d, "D", true))
				kept.pushRegistry(1, relaytest.Entry(k, "K", true))
				inv := gone.invite(invite.Options{Uses: 5})
				mark := first.wire.mark()
				gc, kc := gone.member(d), kept.member(k)
				synctest.Wait()
				ids := first.sessionIDs(mark, first.host(d))
				keyFile := roomKeyHex(t, first.r.Dir, gone.r.Addr.Key)

				if err := first.r.Run.DeleteRoom(gone.owner.Room); err != nil {
					t.Fatal(err)
				}
				if !done(gc.Done()) || !done(gone.oc.Done()) {
					t.Fatal("a member of the deleted room is still connected")
				}
				if done(kc.Done()) {
					t.Fatal("deleting one room disconnected another's member")
				}
				p := newProbe(t, first, strangerHost)
				quietFrom := first.wire.mark()
				for _, id := range ids {
					junk := append([]byte{proto.TypeData, 0, 0, 0, 0}, make([]byte, 60)...)
					p.send(withSession(junk, id))
				}
				key := gone.r.Addr.Key
				p.send(initAs(t, d.Key, key, [32]byte{}, proto.InitPayload{Mode: proto.ModeMember}))
				p.send(initAs(t, d.Key, key, inv.Secret, proto.InitPayload{Mode: proto.ModeInvite, InviteID: inv.ID}))
				p.send(initAs(t, first.owner.Key, key, [32]byte{}, proto.InitPayload{Mode: proto.ModeMember}))
				p.send(ofOtherVersion(initAs(t, d.Key, key, [32]byte{}, proto.InitPayload{Mode: proto.ModeMember}), key))
				synctest.Wait()
				if out := first.wire.after(quietFrom, func(dg memnet.Datagram) bool { return dg.To == p.addr }); len(out) != 0 {
					t.Fatalf("a deleted room answered with %d datagrams", len(out))
				}
				// Nor on its own, later: nothing is left that sends to its members.
				quietFrom = first.wire.mark()
				time.Sleep(time.Minute)
				synctest.Wait()
				if out := first.wire.after(quietFrom, func(dg memnet.Datagram) bool { return dg.To.Addr() == first.host(d) }); len(out) != 0 {
					t.Fatalf("a deleted room sent %d datagrams to its member", len(out))
				}
				// The key is nowhere in the data directory.
				if found := filesWith(t, first.r.Dir, keyFile); len(found) != 0 {
					t.Fatalf("the room's key is still on disk in %v", found)
				}
				if got := len(roomDirs(t, first.r.Dir)); got != 1 {
					t.Fatalf("%d room directories", got)
				}
				if _, err := first.r.Run.CreateRoom(gone.owner.Room, 0); !errors.Is(err, relay.ErrRoomID) {
					t.Fatalf("the ID of a deleted room was taken again: %v", err)
				}
				nk, err := first.r.Run.CreateRoom(roomID(4), 0)
				if err != nil || nk == key || nk == kept.r.Addr.Key || nk == first.r.Addr.Key {
					t.Fatalf("a new room: %v", err)
				}
				if err := first.r.Run.DeleteRoom(first.owner.Room); !errors.Is(err, relay.ErrFirstRoom) {
					t.Fatalf("deleting the first room: %v", err)
				}
				if err := first.r.Run.DeleteRoom(gone.owner.Room); !errors.Is(err, relay.ErrNoRoom) {
					t.Fatalf("deleting a room twice: %v", err)
				}
				// Still so after a restart.
				first.oc.Close()
				kept.oc.Close()
				first.r.Restart()
				if _, err := first.r.Run.CreateRoom(gone.owner.Room, 0); !errors.Is(err, relay.ErrRoomID) {
					t.Fatalf("the ID of a deleted room was taken after a restart: %v", err)
				}
				if first.r.Run.RoomServer(key) != nil || first.r.Run.RoomServer(kept.r.Addr.Key) == nil || len(first.r.Run.ListRooms()) != 3 {
					t.Fatal("wrong rooms after a restart")
				}
			})
		})
	}
}

// ------------------------------------------------------------------------ I7

// I7: the logs and the status file hold counts: no room key, ID or name of a
// room's directory.
func TestRoomsI7LogsAndStatusHoldCountsOnly(t *testing.T) {
	bubble(t, func(t *testing.T) {
		logs := &syncBuf{}
		a := newRig(t, relaytest.Options{Watch: productWatch, StatusEvery: productStatus, Logger: slogTo(logs)})
		b := addRoom(t, a, roomID(2))
		c := addRoom(t, a, roomID(3))
		d := relaytest.NewDevice(t)
		var secrets []string
		add := func(b []byte) {
			secrets = append(secrets, hex.EncodeToString(b), strings.ToUpper(hex.EncodeToString(b)),
				base64.StdEncoding.EncodeToString(b), base64.RawURLEncoding.EncodeToString(b), strings.Trim(fmt.Sprint(b), "[]"))
		}
		for _, g := range []*rig{a, b, c} {
			g.pushRegistry(1, relaytest.Entry(d, "Secret Person", true))
			g.pushRules(1, e2e.PolicyEveryone, e2e.PolicyEveryone, 0, false)
			g.invite(invOpts())
			g.member(d)
			add(g.r.Addr.Key[:])
			add(g.owner.Room[:])
		}
		for _, dir := range roomDirs(t, a.r.Dir) {
			secrets = append(secrets, dir)
			add(roomPrivate(t, filepath.Join(a.r.Dir, relay.RoomsDir, dir)))
		}
		time.Sleep(6 * time.Minute) // past the periodic status line
		synctest.Wait()
		status, err := os.ReadFile(filepath.Join(a.r.Dir, relay.StatusFile))
		if err != nil {
			t.Fatal(err)
		}
		if err := a.r.Run.DeleteRoom(c.owner.Room); err != nil {
			t.Fatal(err)
		}
		a.oc.Close()
		b.oc.Close()
		a.r.Restart()
		synctest.Wait()
		after, err := os.ReadFile(filepath.Join(a.r.Dir, relay.StatusFile))
		if err != nil {
			t.Fatal(err)
		}
		text := logs.String() + string(status) + string(after)
		for _, want := range []string{"room created", "room deleted", `"rooms":3`, `"rooms":2`, `"members":6`, "Secret"} {
			if found := strings.Contains(text, want); found == (want == "Secret") {
				t.Fatalf("%q in the logs and status: %v", want, found)
			}
		}
		for _, s := range secrets {
			if strings.Contains(text, s) {
				t.Errorf("a room's key, ID or directory is in the logs or status")
			}
		}
	})
}

// ------------------------------------------------------------------- helpers

func roomDirs(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, relay.RoomsDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func onlyRoomDir(t *testing.T, dir string) string {
	t.Helper()
	d := roomDirs(t, dir)
	if len(d) != 1 {
		t.Fatalf("%d room directories", len(d))
	}
	return filepath.Join(dir, relay.RoomsDir, d[0])
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func copyDir(t *testing.T, from, to string) {
	t.Helper()
	if err := os.CopyFS(to, os.DirFS(from)); err != nil {
		t.Fatal(err)
	}
}

func roomPrivate(t *testing.T, dir string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, relay.RoomKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(string(b), `"private": "`)
	h, _, _ := strings.Cut(rest, `"`)
	k, err := hex.DecodeString(h)
	if err != nil || len(k) != 32 {
		t.Fatal("no key in the key file")
	}
	return k
}

// roomKeyHex is the private key, as it is written, of the room with this public key.
func roomKeyHex(t *testing.T, dir string, public [32]byte) string {
	t.Helper()
	for _, name := range roomDirs(t, dir) {
		var priv [32]byte
		copy(priv[:], roomPrivate(t, filepath.Join(dir, relay.RoomsDir, name)))
		kp, err := proto.KeypairFromPrivate(priv)
		if err != nil {
			t.Fatal(err)
		}
		if kp.Public == public {
			return hex.EncodeToString(priv[:])
		}
	}
	t.Fatal("no directory holds that room")
	return ""
}

func filesWith(t *testing.T, dir, text string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), text) {
			found = append(found, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}
