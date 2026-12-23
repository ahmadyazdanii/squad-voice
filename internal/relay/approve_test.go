package relay_test

// Approving people in a room the owner is not in (docs/14, 14.5 and 14.12):
// the relay, a relayctl.Approver for the owner, and real client sessions for the
// members and the people who come with an invite.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/memnet"
	"squadvoice/internal/pairframe"
	"squadvoice/internal/proto"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaywire"
)

// manageUID is the user ID a room's first manage session reserves.
const manageUID = 255

// person is a member or guest: a real client session on a host of its own.
type person struct {
	name string
	d    *relaytest.Device
	s    *client.Session

	mu    sync.Mutex
	heard map[uint8]int
	seq   uint16
}

func (p *person) status() client.Status { synctest.Wait(); return p.s.Status() }

func (p *person) say() {
	p.seq++
	_ = p.s.SendVoice(p.seq, 0, []byte("voice"))
}

// hears reports whether to opens what from sends during one second.
func hears(to, from *person) bool {
	uid := from.status().UserID
	count := func() int {
		to.mu.Lock()
		defer to.mu.Unlock()
		return to.heard[uid]
	}
	before := count()
	for range 50 {
		from.say()
		time.Sleep(20 * time.Millisecond)
	}
	synctest.Wait()
	return count()-before == 50
}

// apScene is a room whose owner leaves it to approve from outside.
type apScene struct {
	t *testing.T
	g *rig // the room; g.oc is nil while the owner is away
	// invs are registered invites: one holds one waiting person at a time.
	invs []*relayctl.Invite

	tapMu sync.Mutex
	tap   []tapped // what the relay sent, by receiving user ID

	docMu   sync.Mutex
	version uint32
	entries []e2e.RegistryEntry
}

type tapped struct {
	uid uint8
	pl  []byte
}

// sent are the payloads the forwarders sent to this user ID.
func (s *apScene) sent(uid uint8) [][]byte {
	synctest.Wait()
	s.tapMu.Lock()
	defer s.tapMu.Unlock()
	var out [][]byte
	for _, x := range s.tap {
		if x.uid == uid {
			out = append(out, x.pl)
		}
	}
	return out
}

// invite takes the next unused invite.
func (s *apScene) invite() *relayctl.Invite {
	s.t.Helper()
	if len(s.invs) == 0 {
		s.t.Fatal("no invite left")
	}
	inv := s.invs[0]
	s.invs = s.invs[1:]
	return inv
}

func (s *apScene) makeInvites(n int) {
	s.t.Helper()
	for range n {
		s.invs = append(s.invs, s.g.invite(invite.Options{Expiry: time.Hour}))
	}
}

// away takes the owner out of the room and forgets what was sent until then: the
// owner's session had a user ID that somebody else gets now.
func (s *apScene) away() {
	s.t.Helper()
	s.g.ownerAway()
	synctest.Wait()
	s.tapMu.Lock()
	s.tap = nil
	s.tapMu.Unlock()
}

// newApScene starts a relay and claims it; the owner is in the first room.
func newApScene(t *testing.T, o relaytest.Options) *apScene {
	t.Helper()
	s := &apScene{t: t}
	o.Tap = func(toServer bool, uid uint8, pl []byte) {
		if toServer {
			return
		}
		s.tapMu.Lock()
		s.tap = append(s.tap, tapped{uid, bytes.Clone(pl)})
		s.tapMu.Unlock()
	}
	s.g = newRig(t, o)
	s.makeInvites(6)
	return s
}

// owner is the owner's approver for the room of the scene.
func (s *apScene) approver() *relayctl.Approver { return approverOf(s.t, s.g) }

func approverConfig(g *rig) relayctl.ApproverConfig {
	return relayctl.ApproverConfig{Dial: g.r.DialConfig(g.owner.Device), Room: g.owner.Room,
		Sign: g.owner.Sign.Public().(ed25519.PublicKey)}
}

func approverOf(t *testing.T, g *rig) *relayctl.Approver {
	t.Helper()
	a, err := relayctl.StartApprover(approverConfig(g))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	until(t, time.Second, "approver connected", a.Connected)
	return a
}

func newPerson(t *testing.T, g *rig, name string, d *relaytest.Device) *person {
	t.Helper()
	p := &person{name: name, d: d, heard: map[uint8]int{}}
	p.s = client.New(client.Config{Key: d.Key, Sign: d.Sign, Name: name, Network: g.r.DeviceHost(d),
		OnVoice: func(uid uint8, _ uint16, _ byte, _ []byte) {
			p.mu.Lock()
			p.heard[uid]++
			p.mu.Unlock()
		}})
	t.Cleanup(p.s.Close)
	return p
}

// guest comes with an invite of their own.
func (s *apScene) guest(name string) *person {
	s.t.Helper()
	p := newPerson(s.t, s.g, name, relaytest.NewDevice(s.t))
	if err := p.s.ConnectInvite(s.invite().Code); err != nil {
		s.t.Fatal(err)
	}
	return p
}

// member connects a person the registry holds.
func (s *apScene) member(name string, d *relaytest.Device, registry []byte) *person {
	s.t.Helper()
	p := newPerson(s.t, s.g, name, d)
	o := s.g.owner
	room := client.Room{HostKey: s.g.r.Addr.Key, Candidates: s.g.r.Addr.Candidates, RoomID: o.Room, Relay: true,
		HostSign: [32]byte(o.ID.Ed25519), HostDevice: o.ID.X25519, Registry: registry}
	if err := p.s.ConnectRoom(room); err != nil {
		s.t.Fatal(err)
	}
	return p
}

// register pushes a registry with these members from the owner's session and
// returns it.
func (s *apScene) register(entries ...e2e.RegistryEntry) []byte {
	s.t.Helper()
	s.entries = entries
	s.version++
	reg := s.g.owner.Registry(s.t, s.version, entries...)
	if err := s.g.oc.Controller().PushRegistry(s.g.ctx, reg); err != nil {
		s.t.Fatal(err)
	}
	return reg
}

// remember signs the registry that holds the person of r too.
func (s *apScene) remember(r relayctl.Request) (relayctl.Documents, error) {
	s.docMu.Lock()
	defer s.docMu.Unlock()
	s.entries = append(s.entries, e2e.RegistryEntry{Identity: r.Identity, Name: r.Name, Flags: e2e.RegistryCanJoinWithoutOwner})
	s.version++
	return relayctl.Documents{Registry: s.g.owner.Registry(s.t, s.version, s.entries...)}, nil
}

// forget signs the registry without the person, and with the pass ended: the
// undo of an approval.
func (s *apScene) forget(r relayctl.Request, ended ...e2e.PassID) []byte {
	s.docMu.Lock()
	defer s.docMu.Unlock()
	s.entries = slices.DeleteFunc(s.entries, func(e e2e.RegistryEntry) bool { return e.Identity.X25519 == r.Identity.X25519 })
	s.version++
	return s.g.owner.RegistryEnded(s.t, s.version, ended, s.entries...)
}

// once signs a guest pass for the person of r.
func (s *apScene) once(r relayctl.Request) (relayctl.Documents, error) {
	pass, _ := s.g.owner.Pass(s.t, &relaytest.Device{ID: r.Identity})
	return relayctl.Documents{Pass: pass}, nil
}

func (s *apScene) sign(decision byte) func(relayctl.Request) (relayctl.Documents, error) {
	if decision == relaywire.DecideRemember {
		return s.remember
	}
	return s.once
}

// requests waits for n join requests at the approver.
func requests(t *testing.T, a *relayctl.Approver, n int) []relayctl.Request {
	t.Helper()
	var r []relayctl.Request
	until(t, 30*time.Second, fmt.Sprintf("%d join requests", n), func() bool { r = a.Requests(); return len(r) == n })
	return r
}

func approve(t *testing.T, a *relayctl.Approver, r relayctl.Request, decision byte, sign func(relayctl.Request) (relayctl.Documents, error)) {
	t.Helper()
	if err := a.Approve(context.Background(), r, decision, sign); err != nil {
		t.Fatalf("approve %s: %v", r.Name, err)
	}
}

func connected(t *testing.T, p *person) {
	t.Helper()
	until(t, 30*time.Second, p.name+" connected", func() bool { return p.s.State() == client.StateConnected })
}

func ended(t *testing.T, max time.Duration, p *person, want client.Reason) time.Duration {
	t.Helper()
	d := until(t, max, p.name+" ended", func() bool { return p.s.State() == client.StateEnded })
	if r := p.s.Status().Reason; r != want {
		t.Fatalf("%s ended: %v, want %v", p.name, r, want)
	}
	return d
}

var decisions = map[string]byte{"remember": relaywire.DecideRemember, "once": relaywire.DecideOnce}

// ------------------------------------------------------------------- the path

// A guest is approved while the owner is in no room session of it: with members
// in the room, and alone in it with a member who comes afterwards.
func TestApproveWithOwnerAway(t *testing.T) {
	for name, decision := range decisions {
		for _, withMembers := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s,members=%v", name, withMembers), func(t *testing.T) {
				bubble(t, func(t *testing.T) {
					s := newApScene(t, relaytest.Options{})
					d1, d2 := relaytest.NewDevice(t), relaytest.NewDevice(t)
					reg := s.register(relaytest.Entry(d1, "M1", true), relaytest.Entry(d2, "M2", true))
					s.away()
					var members []*person
					if withMembers {
						members = []*person{s.member("M1", d1, reg), s.member("M2", d2, reg)}
						connected(t, members[0])
						connected(t, members[1])
						time.Sleep(5 * time.Second)
					}
					a := s.approver()
					g := s.guest("Guest")
					r := requests(t, a, 1)[0]
					st := g.status()
					if st.State != client.StateWaiting || st.SafetyCode == "" || st.SafetyCode != r.SafetyCode || r.Name != "Guest" ||
						r.Identity.X25519 != g.d.Key.Public || r.DuplicateName || a.Waiting() != 1 {
						t.Fatalf("waiting: %v, code %q and %q, request %+v", st.State, st.SafetyCode, r.SafetyCode, r)
					}
					rules := s.g.owner.Rules(t, 1, e2e.PolicyNobody, e2e.PolicyEveryone, 0, false)
					sign := s.sign(decision)
					approve(t, a, r, decision, func(r relayctl.Request) (relayctl.Documents, error) {
						d, err := sign(r)
						d.Rules = rules
						return d, err
					})
					connected(t, g)
					if !withMembers {
						time.Sleep(time.Minute)
						members = []*person{s.member("M1", d1, reg)}
						connected(t, members[0])
					}
					time.Sleep(20 * time.Second)
					for _, m := range members {
						if !hears(m, g) || !hears(g, m) {
							t.Fatalf("no voice between %s and the guest", m.name)
						}
						if m.status().State != client.StateConnected || !m.status().OwnerAway {
							t.Fatalf("%s: %+v", m.name, m.status())
						}
					}
					if _, got := g.s.Docs(); !bytes.Equal(got, rules) {
						t.Fatal("the guest does not hold the rules")
					}
					if a.Waiting() != 0 || len(a.Requests()) != 0 {
						t.Fatal("still listed")
					}
					// The approval holds when the person loses the network.
					ip, relayIP := s.g.host(g.d), relayHost
					s.g.nw.SetLink(ip, relayIP, memnet.Link{Blackout: true})
					s.g.nw.SetLink(relayIP, ip, memnet.Link{Blackout: true})
					time.Sleep(20 * time.Second)
					s.g.nw.SetLink(ip, relayIP, memnet.Link{})
					s.g.nw.SetLink(relayIP, ip, memnet.Link{})
					a.Close()
					time.Sleep(10 * time.Second)
					connected(t, g)
					if !hears(members[0], g) || !hears(g, members[0]) {
						t.Fatal("no voice after the reconnect")
					}
				})
			})
		}
	}
}

// What a 2.1.3 client, waiting or a member, is sent: the waiting one is told the
// manage session's user ID is the owner, and hears pairwise from that ID alone;
// members are told there is no owner and never hear of that ID.
func TestApproveOnTheWire(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		d1 := relaytest.NewDevice(t)
		reg := s.register(relaytest.Entry(d1, "M1", true))
		s.away()
		m := s.member("M1", d1, reg)
		connected(t, m)
		a := s.approver()
		g := s.guest("Guest")
		r := requests(t, a, 1)[0]
		time.Sleep(5 * time.Second)
		uid := g.status().UserID
		if uid == 0 || uid == m.status().UserID || uid >= manageUID {
			t.Fatalf("the guest's user ID: %d", uid)
		}
		statuses, pairs := 0, 0
		for _, pl := range s.sent(uid) {
			switch pl[0] {
			case proto.MsgStatus:
				st, host, _ := proto.ParseStatus(pl)
				if st != proto.StatusWaiting || host != manageUID {
					t.Fatalf("a waiting person was told status %d, owner %d", st, host)
				}
				statuses++
			case proto.MsgPairS2C:
				from, _, _ := proto.ParsePairS2C(pl)
				if from != manageUID {
					t.Fatalf("a waiting person got a pairwise message from %d", from)
				}
				pairs++
			case proto.MsgPong:
			default:
				t.Fatalf("a waiting person was sent type %#x", pl[0])
			}
		}
		if statuses == 0 || pairs == 0 {
			t.Fatalf("%d statuses, %d pairwise messages", statuses, pairs)
		}
		approve(t, a, r, relaywire.DecideOnce, s.once)
		connected(t, g)
		time.Sleep(20 * time.Second)
		for _, id := range []uint8{m.status().UserID, uid} {
			after := false
			for _, pl := range s.sent(id) {
				switch pl[0] {
				case proto.MsgStatus:
					st, host, _ := proto.ParseStatus(pl)
					after = after || st == proto.StatusAdmitted
					if st == proto.StatusAdmitted && host != 0 {
						t.Fatalf("a member was told of an owner, user %d", host)
					}
				case proto.MsgPairS2C:
					if from, _, _ := proto.ParsePairS2C(pl); from == manageUID && id != uid {
						t.Fatal("a member got a pairwise message from the manage session")
					}
				case proto.MsgRoster:
					_, users, err := proto.ParseRoster(pl, nil)
					if err != nil || slices.ContainsFunc(users, func(u proto.RosterEntry) bool { return u.ID == manageUID }) {
						t.Fatalf("a roster with the manage session: %v", err)
					}
				}
			}
			if !after {
				t.Fatalf("user %d was never admitted", id)
			}
		}
	})
}

// The documents and the receipts cross a network that loses and delays.
func TestApproveOverALossyNetwork(t *testing.T) {
	for name, decision := range decisions {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				s := newApScene(t, relaytest.Options{})
				d1 := relaytest.NewDevice(t)
				// A registry of 7 datagrams.
				entries := []e2e.RegistryEntry{relaytest.Entry(d1, "M1", true)}
				for i := range 60 {
					entries = append(entries, relaytest.Entry(relaytest.NewDevice(t), fmt.Sprintf("Member number %02d", i), true))
				}
				reg := s.register(entries...)
				s.away()
				m := s.member("M1", d1, reg)
				connected(t, m)
				a := s.approver()
				lossy := memnet.Link{Loss: 0.2, Latency: 80 * time.Millisecond, Jitter: 60 * time.Millisecond}
				s.g.nw.SetDefaultLink(lossy)
				g := s.guest("Guest")
				r := requests(t, a, 1)[0]
				sign := s.sign(decision)
				approve(t, a, r, decision, func(r relayctl.Request) (relayctl.Documents, error) {
					d, err := sign(r)
					if decision == relaywire.DecideOnce {
						d.Registry = reg
					}
					return d, err
				})
				connected(t, g)
				s.g.nw.SetDefaultLink(memnet.Link{})
				time.Sleep(20 * time.Second)
				if !hears(m, g) || !hears(g, m) {
					t.Fatal("no voice")
				}
			})
		})
	}
}

// Four wait at once, two under one name; they are approved from many goroutines
// and one is refused. A fifth finds the room full.
func TestApproveSeveralAtOnce(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		s.away()
		a := s.approver()
		var people []*person
		for _, n := range []string{"Sam", "sam", "Kim", "Lee"} {
			people = append(people, s.guest(n))
			time.Sleep(100 * time.Millisecond)
		}
		r := requests(t, a, 4)
		fifth := s.guest("Fifth")
		ended(t, 10*time.Second, fifth, client.ReasonFull)
		for i, want := range []bool{true, true, false, false} {
			if r[i].Identity.X25519 != people[i].d.Key.Public || r[i].DuplicateName != want {
				t.Fatalf("request %d: %q, duplicate %v", i, r[i].Name, r[i].DuplicateName)
			}
		}
		if err := a.Deny(context.Background(), r[3]); err != nil {
			t.Fatal(err)
		}
		ended(t, time.Second, people[3], client.ReasonDenied)
		if err := a.Deny(context.Background(), r[3]); !errors.Is(err, relayctl.ErrGone) {
			t.Fatalf("denied twice: %v", err)
		}
		var wg sync.WaitGroup
		errs := make([]error, 3)
		for i := range 3 {
			decision := byte(relaywire.DecideRemember)
			if i == 2 {
				decision = relaywire.DecideOnce
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = a.Approve(context.Background(), r[i], decision, s.sign(decision))
			}()
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("approval %d: %v", i, err)
			}
			connected(t, people[i])
		}
		time.Sleep(20 * time.Second)
		if !hears(people[0], people[1]) || !hears(people[2], people[0]) {
			t.Fatal("no voice")
		}
		if in := s.g.r.Srv().RelayInfo(); in.Members != 3 || in.Waiting != 0 || in.Passes != 1 || in.RegistryVersion != 2 {
			t.Fatalf("%+v", in)
		}
	})
}

// The same person is not approved twice at once.
func TestApproveBusy(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		s.away()
		a := s.approver()
		g := s.guest("Guest")
		r := requests(t, a, 1)[0]
		var second error
		approve(t, a, r, relaywire.DecideOnce, func(r relayctl.Request) (relayctl.Documents, error) {
			second = a.Approve(context.Background(), r, relaywire.DecideOnce, s.once)
			return s.once(r)
		})
		var ae *relayctl.ApproveError
		if !errors.Is(second, relayctl.ErrBusy) || !errors.As(second, &ae) || ae.Issued {
			t.Fatalf("the second approval: %v", second)
		}
		connected(t, g)
	})
}

// ------------------------------------------------------------------- failures

// deaf cuts the way from the relay to a person, so that nothing handed over
// arrives.
func (s *apScene) deaf(p *person, on bool) {
	l := memnet.Link{Blackout: on}
	s.g.nw.SetLink(relayHost, s.g.host(p.d), l)
}

// A person who does not confirm the document is not let in; the caller learns it
// has something to undo, and can.
func TestApproveMissingReceipt(t *testing.T) {
	for name, decision := range decisions {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				s := newApScene(t, relaytest.Options{SilenceTimeout: time.Minute})
				s.away()
				a := s.approver()
				g := s.guest("Guest")
				r := requests(t, a, 1)[0]
				s.deaf(g, true)
				var pass []byte
				sign := s.sign(decision)
				start := time.Now()
				err := a.Approve(context.Background(), r, decision, func(r relayctl.Request) (relayctl.Documents, error) {
					d, err := sign(r)
					pass = d.Pass
					return d, err
				})
				var ae *relayctl.ApproveError
				if !errors.Is(err, relayctl.ErrNoReceipt) || !errors.As(err, &ae) || ae.Stage != relayctl.StageReceipt || !ae.Issued {
					t.Fatalf("approve: %v", err)
				}
				if d := time.Since(start); d != 15*time.Second {
					t.Fatalf("gave up after %v", d)
				}
				if in := s.g.r.Srv().RelayInfo(); in.Members != 0 || in.Waiting != 1 || in.Passes != 0 {
					t.Fatalf("%+v", in)
				}
				var ended []e2e.PassID
				if pass != nil {
					p, err := e2e.VerifyGuestPass(pass, s.g.owner.Room, a0(s.g))
					if err != nil {
						t.Fatal(err)
					}
					ended = []e2e.PassID{p.ID}
				}
				if err := a.PushRegistry(context.Background(), s.forget(r, ended...)); err != nil {
					t.Fatalf("undo: %v", err)
				}
				// And the person can still be refused.
				if err := a.Deny(context.Background(), r); err != nil {
					t.Fatal(err)
				}
				if in := s.g.r.Srv().RelayInfo(); in.Waiting != 0 || in.Members != 0 {
					t.Fatalf("%+v", in)
				}
			})
		})
	}
}

func a0(g *rig) ed25519.PublicKey { return g.owner.Sign.Public().(ed25519.PublicKey) }

// The relay refuses the decision after the person confirmed: the room filled up.
func TestApproveDecideFails(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{MaxMembers: 2})
		d1 := relaytest.NewDevice(t)
		reg := s.register(relaytest.Entry(d1, "M1", true))
		s.away()
		a := s.approver()
		g := s.guest("Guest")
		r := requests(t, a, 1)[0]
		m := s.member("M1", d1, reg) // takes the one place that is not the owner's
		connected(t, m)
		err := a.Approve(context.Background(), r, relaywire.DecideRemember, s.remember)
		var ae *relayctl.ApproveError
		if !errors.Is(err, relayctl.ErrFull) || !errors.As(err, &ae) || ae.Stage != relayctl.StageDecide || !ae.Issued {
			t.Fatalf("approve: %v", err)
		}
		if err := a.PushRegistry(context.Background(), s.forget(r)); err != nil {
			t.Fatal(err)
		}
		if g.status().State != client.StateWaiting || s.g.r.Srv().RelayInfo().Members != 1 {
			t.Fatalf("the guest: %v", g.status().State)
		}
	})
}

// Documents that would not admit the person go nowhere.
func TestApproveRefusesWrongDocuments(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		s.away()
		a := s.approver()
		g := s.guest("Guest")
		r := requests(t, a, 1)[0]
		other := relaytest.NewDevice(t)
		reg := func(e ...e2e.RegistryEntry) []byte { return s.g.owner.Registry(t, 5, e...) }
		me := e2e.RegistryEntry{Identity: r.Identity, Name: "Guest", Flags: e2e.RegistryCanJoinWithoutOwner}
		foreign := relaytest.NewOwner(t)
		otherPass, _ := s.g.owner.Pass(t, other)
		foreignPass, _ := foreign.In(s.g.owner.Room).Pass(t, &relaytest.Device{ID: r.Identity})
		signErr := errors.New("no")
		for name, c := range map[string]struct {
			decision byte
			docs     relayctl.Documents
			err      error
			want     error
		}{
			"no registry":                 {relaywire.DecideRemember, relayctl.Documents{}, nil, relayctl.ErrDocuments},
			"a registry without them":     {relaywire.DecideRemember, relayctl.Documents{Registry: reg(relaytest.Entry(other, "O", true))}, nil, relayctl.ErrDocuments},
			"without joining alone":       {relaywire.DecideRemember, relayctl.Documents{Registry: reg(e2e.RegistryEntry{Identity: r.Identity, Name: "Guest"})}, nil, relayctl.ErrDocuments},
			"another owner's registry":    {relaywire.DecideRemember, relayctl.Documents{Registry: foreign.In(s.g.owner.Room).Registry(t, 5, me)}, nil, relayctl.ErrDocuments},
			"another room's registry":     {relaywire.DecideRemember, relayctl.Documents{Registry: s.g.owner.In(roomID(9)).Registry(t, 5, me)}, nil, relayctl.ErrDocuments},
			"no pass":                     {relaywire.DecideOnce, relayctl.Documents{}, nil, relayctl.ErrDocuments},
			"somebody else's pass":        {relaywire.DecideOnce, relayctl.Documents{Pass: otherPass}, nil, relayctl.ErrDocuments},
			"another owner's pass":        {relaywire.DecideOnce, relayctl.Documents{Pass: foreignPass}, nil, relayctl.ErrDocuments},
			"the caller cannot sign":      {relaywire.DecideOnce, relayctl.Documents{}, signErr, signErr},
			"a decision that is no allow": {relaywire.DecideDeny, relayctl.Documents{}, nil, relayctl.ErrDocuments},
		} {
			err := a.Approve(context.Background(), r, c.decision, func(relayctl.Request) (relayctl.Documents, error) { return c.docs, c.err })
			var ae *relayctl.ApproveError
			if !errors.Is(err, c.want) || !errors.As(err, &ae) || ae.Stage != relayctl.StageSign || ae.Issued {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if in := s.g.r.Srv().RelayInfo(); in.RegistryVersion != 0 || in.Waiting != 1 || g.status().State != client.StateWaiting {
			t.Fatalf("%+v", in)
		}
		// A registry the relay does not take: nothing was issued.
		s.g.ownerBack()
		s.version = 8
		s.register()
		s.away()
		requests(t, a, 1)
		until(t, 5*time.Second, "owner gone", func() bool { return !a.OwnerInRoom() })
		r = a.Requests()[0]
		err := a.Approve(context.Background(), r, relaywire.DecideRemember, func(relayctl.Request) (relayctl.Documents, error) {
			return relayctl.Documents{Registry: reg(me)}, nil
		})
		var ae *relayctl.ApproveError
		if !errors.Is(err, relayctl.ErrRejected) || !errors.As(err, &ae) || ae.Stage != relayctl.StagePush || ae.Issued {
			t.Fatalf("an old registry: %v", err)
		}
	})
}

// ------------------------------------------------------------ comings, goings

// The owner walks into the room while somebody waits: they are the owner then,
// and the manage session reaches nobody. When the owner leaves, the person still
// waits and the manage session takes over again.
func TestApproveOwnerEntersMeanwhile(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		s.away()
		a := s.approver()
		g := s.guest("Guest")
		r := requests(t, a, 1)[0]
		s.g.oc = s.g.r.DialOwner(s.g.owner)
		var mu sync.Mutex
		atOwner := 0
		s.g.oc.SetRaw(func(pl []byte) {
			if pl[0] == proto.MsgPairS2C {
				mu.Lock()
				atOwner++
				mu.Unlock()
			}
		})
		time.Sleep(5 * time.Second)
		mu.Lock()
		if atOwner == 0 || !a.OwnerInRoom() {
			t.Fatalf("%d pairwise messages at the owner's session, approver sees the owner: %v", atOwner, a.OwnerInRoom())
		}
		mu.Unlock()
		err := a.Approve(context.Background(), r, relaywire.DecideOnce, s.once)
		var ae *relayctl.ApproveError
		if !errors.Is(err, relayctl.ErrOwnerInRoom) || !errors.As(err, &ae) || ae.Issued {
			t.Fatalf("approve while the owner is there: %v", err)
		}
		uid := g.status().UserID
		sent := s.sent(uid)
		if st, host, _ := proto.ParseStatus(sent[slices.IndexFunc(sent, isStatus(s.g.oc.UserID()))]); st != proto.StatusWaiting || host != s.g.oc.UserID() {
			t.Fatal("the guest was not told of the owner's session")
		}
		s.away()
		time.Sleep(3 * time.Second)
		if g.status().State != client.StateWaiting || a.OwnerInRoom() {
			t.Fatalf("after the owner left: %v", g.status().State)
		}
		approve(t, a, requests(t, a, 1)[0], relaywire.DecideOnce, s.once)
		connected(t, g)
	})
}

func isStatus(owner uint8) func([]byte) bool {
	return func(pl []byte) bool {
		_, host, err := proto.ParseStatus(pl)
		return err == nil && host == owner
	}
}

// Somebody else replaces the manage session while a person waits: they stay, and
// the approver takes over again.
func TestApproveManageReplaced(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		s.away()
		var mu sync.Mutex
		var lost []time.Time
		var a *relayctl.Approver
		cfg := approverConfig(s.g)
		cfg.OnChange = func() {
			mu.Lock()
			defer mu.Unlock()
			if errors.Is(a.Err(), relayctl.ErrNoAnswer) {
				lost = append(lost, time.Now())
			}
		}
		a, err := relayctl.StartApprover(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(a.Close)
		g := s.guest("Guest")
		requests(t, a, 1)
		m, err := relayctl.DialManage(context.Background(), s.g.r.DialConfig(s.g.owner.Device))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.Close)
		start := time.Now()
		time.Sleep(15 * time.Second)
		until(t, time.Second, "approver back", a.Connected)
		mu.Lock()
		if len(lost) == 0 || lost[0].Sub(start) < 9*time.Second || lost[0].Sub(start) > 11*time.Second {
			t.Fatalf("noticed: %v", lost)
		}
		mu.Unlock()
		r := requests(t, a, 1)[0]
		if g.status().State != client.StateWaiting {
			t.Fatalf("the guest: %v", g.status().State)
		}
		// The new session holds the same user ID.
		for _, pl := range s.sent(g.status().UserID) {
			if st, host, err := proto.ParseStatus(pl); pl[0] == proto.MsgStatus && (err != nil || st != proto.StatusWaiting || host != manageUID) {
				t.Fatalf("status %d, owner %d", st, host)
			}
		}
		approve(t, a, r, relaywire.DecideOnce, s.once)
		connected(t, g)
	})
}

// A new approver (the app was restarted) finds who already waits.
func TestApproveAfterTheApproverRestarts(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		a1 := s.approver() // the owner is still in the room
		s.away()
		g := s.guest("Guest")
		requests(t, a1, 1)
		// Gone without a word; its successor connects before the relay notices.
		a2, err := relayctl.StartApprover(approverConfig(s.g))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(a2.Close)
		until(t, time.Second, "second approver", a2.Connected)
		a1.Close()
		var r relayctl.Request
		if d := until(t, 5*time.Second, "the second approver's request", func() bool { return len(a2.Requests()) == 1 }); d == 0 {
			t.Fatal("setup: it was there at once")
		}
		r = a2.Requests()[0]
		approve(t, a2, r, relaywire.DecideRemember, s.remember)
		connected(t, g)
	})
}

// The relay restarts while somebody waits, with and without a goodbye.
func TestApproveRelayRestart(t *testing.T) {
	for _, crash := range []bool{false, true} {
		t.Run(fmt.Sprintf("crash=%v", crash), func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				s := newApScene(t, relaytest.Options{Listen: "10.0.0.1:7788"})
				s.away()
				a := s.approver()
				g := s.guest("Guest")
				requests(t, a, 1)
				if crash {
					s.g.r.Kill()
				} else {
					s.g.r.Stop()
				}
				time.Sleep(3 * time.Second)
				s.g.r.Start()
				// Without a goodbye neither notices for the silence timeout.
				time.Sleep(20 * time.Second)
				until(t, 30*time.Second, "both back", func() bool {
					return a.Connected() && a.Waiting() == 1 && len(a.Requests()) == 1 && g.s.State() == client.StateWaiting
				})
				approve(t, a, requests(t, a, 1)[0], relaywire.DecideRemember, s.remember)
				connected(t, g)
			})
		})
	}
}

// Who waits is told when nobody is left who could answer, at once when the
// approver closes and when the relay notices otherwise.
func TestApproveManageEnds(t *testing.T) {
	for _, how := range []string{"closed", "silent"} {
		t.Run(how, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				s := newApScene(t, relaytest.Options{})
				s.away()
				a := s.approver()
				g := s.guest("Guest")
				requests(t, a, 1)
				host := s.g.host(s.g.owner.Device)
				if how == "closed" {
					a.Close()
					if d := ended(t, time.Second, g, client.ReasonHostClosed); d != 0 {
						t.Fatalf("told after %v", d)
					}
				} else {
					s.g.nw.SetLink(host, relayHost, memnet.Link{Blackout: true})
					d := ended(t, productSilence+2*time.Second, g, client.ReasonHostClosed)
					if d < productSilence-time.Second {
						t.Fatalf("told after %v", d)
					}
				}
				if in := s.g.r.Srv().RelayInfo(); in.Waiting != 0 || in.Invites != 6 {
					t.Fatalf("%+v", in)
				}
			})
		})
	}
}

// With the owner away, an invite is taken only while a confirmed manage session
// is there.
func TestApproveInvitesNeedSomebodyToAnswer(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		spare := s.invite()
		s.away()
		refused := func() {
			t.Helper()
			if _, err := s.g.r.TryDialInvite(relaytest.NewDevice(t), spare); err == nil {
				t.Fatal("an invite was taken")
			}
		}
		refused()
		unconfirmed := dialRaw(t, s.g, s.g.owner.Key, s.g.r.Addr.Key, proto.ModeManage)
		refused()
		unconfirmed.send(nil)
		if _, err := s.g.r.DialInvite(relaytest.NewDevice(t), s.invite()); err != nil {
			t.Fatalf("with a manage session: %v", err)
		}
		unconfirmed.send([]byte{relaywire.MsgManageClose, 0}) // not the message
		if s.g.r.Srv().RelayInfo().Waiting != 1 {
			t.Fatal("a malformed close ended the session")
		}
		unconfirmed.send([]byte{relaywire.MsgManageClose})
		if s.g.r.Srv().RelayInfo().Waiting != 0 {
			t.Fatal("still waiting")
		}
		refused()
	})
}

// A person nobody answers is sent away after the waiting timeout.
func TestApproveWaitingTimeout(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		s.away()
		a := s.approver()
		g := s.guest("Guest")
		r := requests(t, a, 1)[0]
		d := ended(t, 3*time.Minute, g, client.ReasonDenied)
		if d < 119*time.Second || d > 121*time.Second {
			t.Fatalf("after %v", d)
		}
		until(t, time.Second, "gone from the list", func() bool { return a.Waiting() == 0 && len(a.Requests()) == 0 })
		err := a.Approve(context.Background(), r, relaywire.DecideOnce, s.once)
		var ae *relayctl.ApproveError
		if !errors.Is(err, relayctl.ErrGone) || !errors.As(err, &ae) || ae.Issued {
			t.Fatalf("approve: %v", err)
		}
	})
}

// Close ends an approval that waits for its receipt.
func TestApproveClose(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{SilenceTimeout: time.Minute})
		s.away()
		a := s.approver()
		g := s.guest("Guest")
		r := requests(t, a, 1)[0]
		s.deaf(g, true)
		time.AfterFunc(2*time.Second, a.Close)
		start := time.Now()
		err := a.Approve(context.Background(), r, relaywire.DecideOnce, s.once)
		if !errors.Is(err, relayctl.ErrClosed) || time.Since(start) != 2*time.Second {
			t.Fatalf("approve: %v after %v", err, time.Since(start))
		}
		a.Close()
		if a.Connected() || a.Deny(context.Background(), r) == nil {
			t.Fatal("still usable")
		}
	})
}

// The approver on the first room also serves as the session that manages rooms.
func TestApproveOnTheFirstRoomManagesRooms(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{MaxRooms: 3})
		s.away()
		a := s.approver()
		g := s.guest("Guest")
		r := requests(t, a, 1)[0]
		m, ok := a.Manager()
		if !ok {
			t.Fatal("no manage session")
		}
		if _, err := m.Create(context.Background(), roomID(2), 0); err != nil {
			t.Fatal(err)
		}
		if list := rooms(t, m); len(list) != 2 || list[0].Waiting != 1 || list[0].Members != 0 {
			t.Fatalf("%+v", list)
		}
		approve(t, a, r, relaywire.DecideOnce, s.once)
		connected(t, g)
	})
}

// The list is sent when it changes and when asked for, and otherwise not.
func TestApproveListIsNotPushed(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		s.away()
		raw := dialRaw(t, s.g, s.g.owner.Key, s.g.r.Addr.Key, proto.ModeManage)
		keep := func(d time.Duration) (lists []relaywire.WaitingList) {
			t.Helper()
			for range int(d / time.Second) {
				time.Sleep(time.Second)
				raw.send(nil)
			}
			for _, pl := range raw.got() {
				l, err := relaywire.ParseWaitingList(pl)
				if err != nil {
					t.Fatalf("type %#x: %v", pl[0], err)
				}
				lists = append(lists, l)
			}
			return lists
		}
		if n := len(keep(5 * time.Second)); n != 0 {
			t.Fatalf("%d lists with nobody waiting", n)
		}
		c, err := s.g.r.DialInvite(relaytest.NewDevice(t), s.invite())
		if err != nil {
			t.Fatal(err)
		}
		l := keep(5 * time.Second)
		if len(l) != 1 || l[0].Request != 0 || len(l[0].Waiting) != 1 || l[0].Flags != 0 {
			t.Fatalf("notices for one arrival: %+v", l)
		}
		raw.send(relaywire.AppendListWaiting(nil, 7))
		got := keep(0)
		if len(got) != 1 || got[0].Request != 7 || got[0].Revision != l[0].Revision || len(got[0].Waiting) != 1 {
			t.Fatalf("the answer: %+v", got)
		}
		// The person leaves: one notice, with a newer revision.
		c.Close()
		gone := keep(5 * time.Second)
		if len(gone) != 1 || gone[0].Request != 0 || gone[0].Revision <= l[0].Revision || len(gone[0].Waiting) != 0 {
			t.Fatalf("when the list emptied: %+v", gone)
		}
	})
}

// Handshakes that reach the approver are rate limited, for one person and for
// all who wait.
func TestApproveHandshakeRateLimit(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		s.away()
		s.approver()
		var mu sync.Mutex
		answers := 0
		var cs []*relayctl.Conn
		for range 4 {
			c, err := s.g.r.DialInvite(relaytest.NewDevice(t), s.invite())
			if err != nil {
				t.Fatal(err)
			}
			c.SetRaw(func(pl []byte) {
				if pl[0] == proto.MsgPairS2C {
					if _, op, err := proto.ParsePairS2C(pl); err == nil && op[0] == 2 {
						mu.Lock()
						answers++
						mu.Unlock()
					}
				}
			})
			cs = append(cs, c)
		}
		synctest.Wait()
		flood := func(c *relayctl.Conn, n int) {
			t.Helper()
			for range n {
				k := relaytest.NewDevice(t).Key
				ch, err := e2e.NewPairInitiator(e2e.PairIK, s.g.owner.Room, k, s.g.owner.Key.Public)
				if err != nil {
					t.Fatal(err)
				}
				msg, _, err := ch.Handshake(nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := c.SendPayload(proto.AppendPairC2S(nil, manageUID, append([]byte{1}, msg...))); err != nil {
					t.Fatal(err)
				}
			}
			synctest.Wait()
		}
		count := func() int { mu.Lock(); defer mu.Unlock(); n := answers; answers = 0; return n }
		flood(cs[0], 30)
		if n := count(); n != 5 {
			t.Fatalf("%d answers to one person's 30 handshakes, want 5", n)
		}
		for _, c := range cs[1:] {
			flood(c, 30)
		}
		if n := count(); n != 11 { // 16 for all, of which the first person had 5
			t.Fatalf("%d answers to the others, want 11", n)
		}
	})
}

// ------------------------------------------------------------------ isolation

// A member of the room cannot reach the manage session, whatever user ID it
// sends to, also while somebody waits.
func TestApproveMemberCannotReachManage(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		d := relaytest.NewDevice(t)
		s.register(relaytest.Entry(d, "M", true))
		s.away()
		a := s.approver()
		g := s.guest("Guest")
		requests(t, a, 1)
		c := s.g.member(d)
		mark := len(s.sent(manageUID))
		for uid := range 256 {
			hs := append([]byte{1}, make([]byte, 96)...)
			if err := c.SendPayload(proto.AppendPairC2S(nil, uint8(uid), hs)); err != nil {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond)
		}
		for _, pl := range s.sent(manageUID)[mark:] {
			if pl[0] == proto.MsgPairS2C {
				if from, _, _ := proto.ParsePairS2C(pl); from != g.status().UserID {
					t.Fatalf("the manage session got a pairwise message from user %d", from)
				}
			}
		}
	})
}

// ModeManage is answered to the owner's key alone, on every room.
func TestApproveManageSilentForOthers(t *testing.T) {
	bothWays(t, relaytest.Options{}, func(t *testing.T, a, b *rig) {
		member, waiting := relaytest.NewDevice(t), relaytest.NewDevice(t)
		a.pushRegistry(1, relaytest.Entry(member, "M", true))
		a.member(member)
		inv := a.invite(invite.Options{})
		if _, err := a.r.DialInvite(waiting, inv); err != nil {
			t.Fatal(err)
		}
		for who, kp := range map[string]proto.Keypair{"a stranger": relaytest.NewDevice(t).Key, "a member": member.Key, "a waiting person": waiting.Key} {
			for _, key := range [][32]byte{a.r.Addr.Key, b.r.Addr.Key} {
				synctest.Wait()
				p := newProbe(t, a, strangerHost)
				mark := a.wire.mark()
				d := initAt(t, kp, key, proto.ModeManage, proto.DefaultStamper.Next()).Datagram()
				p.send(d)
				synctest.Wait()
				for _, out := range a.fromRelay(mark) {
					if out.To == p.addr {
						t.Fatalf("%s was answered", who)
					}
				}
				p.silent(time.Second, who)
			}
		}
	})
}

// On a room that is not the first, a manage session manages nothing.
func TestApproveNoRoomManagementOnFurtherRooms(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{MaxRooms: 4})
		b := addRoom(t, g, roomID(2))
		addRoom(t, g, roomID(3))
		b.ownerAway()
		s := dialRaw(t, b, b.owner.Key, b.r.Addr.Key, proto.ModeManage)
		s.send(nil)
		for _, req := range append(manageRequests(roomID(3)), manageRequests(roomID(7))...) {
			s.send(req)
		}
		time.Sleep(2 * time.Second)
		if got := s.got(); len(got) != 0 {
			t.Fatalf("%d answers, the first of type %#x", len(got), got[0][0])
		}
		if n := len(g.r.Run.ListRooms()); n != 3 {
			t.Fatalf("%d rooms", n)
		}
		m, err := relayctl.DialManage(context.Background(), b.r.DialConfig(b.owner.Device))
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		if _, err := m.List(context.Background()); !errors.Is(err, relayctl.ErrNoAnswer) {
			t.Fatalf("list: %v", err)
		}
	})
}

// Everything that happens when somebody is approved in one room changes nothing
// in the other: its member, its waiting person and a stranger are sent the same,
// datagram for datagram and at the same times.
func TestApproveChangesNothingInAnotherRoom(t *testing.T) {
	member, waiting := relaytest.NewDevice(t), relaytest.NewDevice(t)
	owner := relaytest.NewOwner(t)
	for _, dir := range []string{"first to second", "second to first"} {
		t.Run(dir, func(t *testing.T) {
			run := func(t *testing.T, busy bool) (seen []string) {
				bubble(t, func(t *testing.T) {
					nw := memnet.New(1)
					r := newRelay(t, relaytest.Options{Net: nw})
					first := &rig{t: t, r: r, nw: nw, wire: capture(nw), owner: owner, ctx: context.Background()}
					first.oc = r.Claim(owner)
					from, to := first, addRoom(t, first, roomID(2)) // approve in from, watch to
					if dir == "second to first" {
						from, to = to, from
					}
					s := &apScene{t: t, g: from}
					s.makeInvites(2)
					to.pushRegistry(1, relaytest.Entry(member, "M", true))
					synctest.Wait()
					to.member(member)
					if _, err := to.r.DialInvite(waiting, to.invite(invite.Options{})); err != nil {
						t.Fatal(err)
					}
					from.ownerAway()
					time.Sleep(time.Second)
					info := to.r.Srv().RelayInfo()
					hosts := []netip.Addr{to.host(member), to.host(waiting), strangerHost}
					probe := newProbe(t, from, strangerHost)
					mark, start := from.wire.mark(), time.Now()
					if busy {
						a := approverOf(t, from)
						g1, g2 := s.guest("One"), s.guest("Two")
						r := requests(t, a, 2)
						approve(t, a, r[0], relaywire.DecideRemember, s.remember)
						approve(t, a, r[1], relaywire.DecideOnce, s.once)
						connected(t, g1)
						connected(t, g2)
						probe.send(initAt(t, waiting.Key, from.r.Addr.Key, proto.ModeManage, proto.DefaultStamper.Next()).Datagram())
						a.Close()
						if in := from.r.Srv().RelayInfo(); in.Members != 2 {
							t.Fatalf("setup: %+v", in)
						}
					}
					time.Sleep(30*time.Second - time.Since(start))
					synctest.Wait()
					if after := to.r.Srv().RelayInfo(); after != info {
						t.Fatalf("the other room changed: %+v, was %+v", after, info)
					}
					for _, d := range from.wire.after(mark, func(d memnet.Datagram) bool {
						return d.From.Addr() == relayHost && slices.Contains(hosts, d.To.Addr()) && d.At.Sub(start) > 0 && d.At.Sub(start) < 30*time.Second
					}) {
						seen = append(seen, fmt.Sprintf("%v %v %d %d", d.At.Sub(start), d.To.Addr(), d.Payload[0], len(d.Payload)))
					}
				})
				slices.Sort(seen)
				return seen
			}
			var quietRun, busy []string
			t.Run("alone", func(t *testing.T) { quietRun = run(t, false) })
			t.Run("approving", func(t *testing.T) { busy = run(t, true) })
			if len(quietRun) < 50 {
				t.Fatalf("only %d datagrams", len(quietRun))
			}
			if !slices.Equal(quietRun, busy) {
				i := 0
				for i < min(len(quietRun), len(busy)) && quietRun[i] == busy[i] {
					i++
				}
				t.Errorf("%d datagrams alone, %d while approving elsewhere; first difference at %d: %v / %v",
					len(quietRun), len(busy), i, quietRun[i:min(i+3, len(quietRun))], busy[i:min(i+3, len(busy))])
			}
		})
	}
}

// ------------------------------------------------------------- a forged guest

// rawGuest waits in the room as a session that says what it is told to.
type rawGuest struct {
	t  *testing.T
	d  *relaytest.Device
	c  *relayctl.Conn
	mu sync.Mutex
	in [][]byte // pairwise messages received
}

func (s *apScene) rawGuest() *rawGuest {
	s.t.Helper()
	d := relaytest.NewDevice(s.t)
	c, err := s.g.r.DialInvite(d, s.invite())
	if err != nil {
		s.t.Fatal(err)
	}
	g := &rawGuest{t: s.t, d: d, c: c}
	c.SetRaw(func(pl []byte) {
		if _, op, err := proto.ParsePairS2C(pl); err == nil && pl[0] == proto.MsgPairS2C {
			g.mu.Lock()
			g.in = append(g.in, bytes.Clone(op))
			g.mu.Unlock()
		}
	})
	synctest.Wait()
	return g
}

// join opens a channel to the manage session with the key k and sends a join
// request for the device as over it.
func (g *rawGuest) join(s *apScene, k proto.Keypair, as *relaytest.Device) {
	g.t.Helper()
	ch, err := e2e.NewPairInitiator(e2e.PairIK, s.g.owner.Room, k, s.g.owner.Key.Public)
	if err != nil {
		g.t.Fatal(err)
	}
	msg, _, err := ch.Handshake(nil)
	if err != nil {
		g.t.Fatal(err)
	}
	g.mu.Lock()
	g.in = nil
	g.mu.Unlock()
	if err := g.c.SendPayload(proto.AppendPairC2S(nil, manageUID, pairframe.Frame(pairframe.HS1, msg))); err != nil {
		g.t.Fatal(err)
	}
	synctest.Wait()
	g.mu.Lock()
	defer g.mu.Unlock()
	i := slices.IndexFunc(g.in, func(op []byte) bool { return op[0] == pairframe.HS2 })
	if i < 0 {
		g.t.Fatal("no answer to the handshake")
	}
	if _, done, err := ch.Handshake(g.in[i][1:]); err != nil || !done {
		g.t.Fatal(err)
	}
	jr, err := e2e.NewJoinRequest(as.Sign, as.Key.Public, "Mallory")
	if err != nil {
		g.t.Fatal(err)
	}
	pt, err := jr.Marshal()
	if err != nil {
		g.t.Fatal(err)
	}
	ct, err := ch.Seal(pt)
	if err != nil {
		g.t.Fatal(err)
	}
	frames, err := pairframe.Split(ct, 1)
	if err != nil {
		g.t.Fatal(err)
	}
	for _, f := range frames {
		if err := g.c.SendPayload(proto.AppendPairC2S(nil, manageUID, f)); err != nil {
			g.t.Fatal(err)
		}
	}
	synctest.Wait()
}

// Only a join request whose device is the one of the channel and the one the
// relay says waits is shown.
func TestApproveChecksWhoAsks(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		s.away()
		a := s.approver()
		g := s.rawGuest()
		other := relaytest.NewDevice(t)
		shown := func(what string, n int) {
			t.Helper()
			if r := a.Requests(); len(r) != n {
				t.Fatalf("%s: %d requests", what, len(r))
			}
		}
		g.join(s, g.d.Key, other)
		shown("a request for another device than the channel's", 0)
		g.join(s, other.Key, other)
		shown("a channel of another key than the one that waits", 0)
		g.join(s, g.d.Key, g.d)
		shown("an honest request", 1)
		if a.Waiting() != 1 {
			t.Fatal("waiting")
		}
	})
}

// What a waiting person can make the relay carry to the manage session is what
// it can make it carry to the owner: 256 messages.
func TestApproveWaitingPairLimit(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		s.away()
		raw := dialRaw(t, s.g, s.g.owner.Key, s.g.r.Addr.Key, proto.ModeManage)
		raw.send(nil)
		g := s.rawGuest()
		got := 0
		for range 6 {
			for range 60 {
				if err := g.c.SendPayload(proto.AppendPairC2S(nil, manageUID, []byte{pairframe.Data, 0})); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(time.Second)
			raw.send(nil)
			for _, pl := range raw.got() {
				if pl[0] == proto.MsgPairS2C {
					got++
				}
			}
		}
		if got != 256 {
			t.Fatalf("%d pairwise messages reached the manage session", got)
		}
	})
}

// A lost notice is made up for by the next request for the list.
func TestApproveLostNotice(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		s.away()
		a := s.approver()
		owner := s.g.host(s.g.owner.Device)
		s.g.nw.SetLink(relayHost, owner, memnet.Link{Blackout: true})
		s.guest("Guest")
		time.Sleep(3 * time.Second)
		if a.Waiting() != 0 {
			t.Fatal("setup: the notice arrived")
		}
		s.g.nw.SetLink(relayHost, owner, memnet.Link{})
		if d := until(t, 2*time.Second, "listed", func() bool { return a.Waiting() == 1 }); d > time.Second {
			t.Fatalf("after %v", d)
		}
		// The guest's channel is there or is asked for again.
		until(t, 8*time.Second, "join request", func() bool { return len(a.Requests()) == 1 })
	})
}

// The approver pushes rules, as the owner's session does.
func TestApprovePushRules(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		s.away()
		a := s.approver()
		if err := a.PushRules(context.Background(), s.g.owner.Rules(t, 3, e2e.PolicyNobody, e2e.PolicyEveryone, 0, true)); err != nil {
			t.Fatal(err)
		}
		if in := s.g.r.Srv().RelayInfo(); in.RulesVersion != 3 || !in.Locked {
			t.Fatalf("%+v", in)
		}
		err := a.PushRules(context.Background(), relaytest.NewOwner(t).In(s.g.owner.Room).Rules(t, 4, e2e.PolicyEveryone, e2e.PolicyEveryone, 0, false))
		if !errors.Is(err, relayctl.ErrRejected) {
			t.Fatalf("another owner's rules: %v", err)
		}
	})
}

// The manage session reaches who waits and nobody else: not a member, whatever
// user ID it sends to.
func TestApproveManageCannotReachMembers(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		d := relaytest.NewDevice(t)
		s.register(relaytest.Entry(d, "M", true))
		s.away()
		raw := dialRaw(t, s.g, s.g.owner.Key, s.g.r.Addr.Key, proto.ModeManage)
		raw.send(nil)
		c := s.g.member(d)
		var mu sync.Mutex
		got := 0
		c.SetRaw(func(pl []byte) {
			if pl[0] == proto.MsgPairS2C {
				mu.Lock()
				got++
				mu.Unlock()
			}
		})
		for uid := range 256 {
			raw.send(proto.AppendPairC2S(nil, uint8(uid), []byte{pairframe.Hello}))
			time.Sleep(20 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		if got != 0 {
			t.Fatalf("a member got %d messages of the manage session", got)
		}
	})
}

// While the owner is in the room, the manage session and who waits cannot reach
// each other.
func TestApproveOwnerInRoomComesFirst(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{}) // the owner is in the room
		raw := dialRaw(t, s.g, s.g.owner.Key, s.g.r.Addr.Key, proto.ModeManage)
		raw.send(nil)
		g := s.rawGuest()
		raw.got()
		uid := uint8(0)
		raw.send(relaywire.AppendListWaiting(nil, 1))
		for _, pl := range raw.got() {
			if l, err := relaywire.ParseWaitingList(pl); err == nil && len(l.Waiting) == 1 {
				uid = l.Waiting[0].UID
				if l.Flags != relaywire.WaitingOwnerHere {
					t.Fatal("the list does not say the owner is there")
				}
			}
		}
		if uid == 0 {
			t.Fatal("setup: nobody listed")
		}
		check := func(want int, when string) {
			t.Helper()
			g.mu.Lock()
			g.in = nil
			g.mu.Unlock()
			raw.send(proto.AppendPairC2S(nil, uid, []byte{pairframe.Hello}))
			if err := g.c.SendPayload(proto.AppendPairC2S(nil, manageUID, []byte{pairframe.Data, 0})); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			atManage := 0
			for _, pl := range raw.got() {
				if pl[0] == proto.MsgPairS2C {
					atManage++
				}
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if atManage != want || len(g.in) != want {
				t.Fatalf("%s: %d to the manage session, %d to the person; want %d", when, atManage, len(g.in), want)
			}
		}
		check(0, "owner in the room")
		s.away()
		raw.send(nil)
		check(1, "owner away")
	})
}

// A waiting person who says nothing (they may hold a channel to an approver that
// is gone) is asked to start again, and not more often than every 3 seconds.
func TestApproveAsksSilentPeople(t *testing.T) {
	bubble(t, func(t *testing.T) {
		s := newApScene(t, relaytest.Options{})
		s.away()
		s.approver()
		start := time.Now()
		g := s.rawGuest()
		var at []time.Duration
		for range 100 {
			time.Sleep(100 * time.Millisecond)
			synctest.Wait()
			g.mu.Lock()
			for range g.in {
				at = append(at, time.Since(start).Truncate(time.Second))
			}
			g.in = nil
			g.mu.Unlock()
		}
		if len(at) != 3 || at[0] < 2*time.Second || at[0] > 3*time.Second || at[1]-at[0] != 3*time.Second || at[2]-at[1] != 3*time.Second {
			t.Fatalf("asked at %v", at)
		}
	})
}

// The owner invites people to a room from outside it: the invite opens that room
// and no other, and can be taken back.
func TestApproveInviteFromOutside(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		m := g.manager()
		key, err := m.Create(context.Background(), roomID(2), 0)
		if err != nil {
			t.Fatal(err)
		}
		m.Close()
		g.oc.Close()
		b := g.in(roomID(2), key)
		b.oc.Close()
		first, second := approverOf(t, g), approverOf(t, b)
		synctest.Wait()

		ctx := context.Background()
		inv, err := second.CreateInvite(ctx, invite.Options{Expiry: time.Hour, Uses: 2})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.r.TryDialInvite(relaytest.NewDevice(t), inv); err == nil {
			t.Fatal("the invite of the second room opened the first")
		}
		if _, err := b.r.DialInvite(relaytest.NewDevice(t), inv); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if first.Waiting() != 0 || second.Waiting() != 1 {
			t.Fatalf("waiting: %d in the first room, %d in the second", first.Waiting(), second.Waiting())
		}

		if err := first.RevokeInvite(ctx, inv.ID); err == nil {
			t.Fatal("the first room took back an invite of the second")
		}
		if err := second.RevokeInvite(ctx, inv.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := b.r.TryDialInvite(relaytest.NewDevice(t), inv); err == nil {
			t.Fatal("a revoked invite was taken")
		}
	})
}
