package server

// A relay's disk can be busy for seconds. These tests make one write take that
// long on virtual time and check that the room does not notice, and that what
// waits for the write is only done for a session that may still ask for it.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/netip"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/memnet"
	"squadvoice/internal/proto"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaywire"
)

const slowWrite = 3 * time.Second

// slowStore is a RelayStore in memory. It counts the writes, and the writes of
// one kind can be made to take slowWrite.
type slowStore struct {
	mu     sync.Mutex
	slow   string
	writes map[string]int // writes that have finished
}

func (st *slowStore) setSlow(kind string) {
	st.mu.Lock()
	st.slow = kind
	st.mu.Unlock()
}

func (st *slowStore) count(kind string) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.writes[kind]
}

func (st *slowStore) total() (n int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, c := range st.writes {
		n += c
	}
	return n
}

func (st *slowStore) write(kind string) error {
	st.mu.Lock()
	slow := st.slow == kind
	st.mu.Unlock()
	if slow {
		time.Sleep(slowWrite)
	}
	st.mu.Lock()
	st.writes[kind]++
	st.mu.Unlock()
	return nil
}

func (st *slowStore) SaveOwner(OwnerRecord) error       { return st.write("owner") }
func (st *slowStore) SaveClaim(*ClaimRecord) error      { return st.write("claim") }
func (st *slowStore) SaveRegistry([]byte) error         { return st.write("registry") }
func (st *slowStore) SaveRules([]byte) error            { return st.write("rules") }
func (st *slowStore) SaveInvites([]invite.Secret) error { return st.write("invites") }
func (st *slowStore) SavePasses(PassState) error        { return st.write("passes") }
func (st *slowStore) ClearOwnerState() error            { return st.write("clear") }

// anyDocs accepts every claim and signed rules: these tests are not about
// signatures.
type anyDocs struct{}

func (anyDocs) NewDocs(OwnerRecord, []byte, []byte) (OwnerDocs, error) { return anyDocs{}, nil }
func (anyDocs) VerifyBinding(_, _ [32]byte, _ []byte) bool             { return true }
func (anyDocs) CheckRegistry([]byte) (RegistryInfo, error)             { return RegistryInfo{Version: 1}, nil }
func (anyDocs) CommitRegistry([]byte) error                            { return nil }
func (anyDocs) CheckRules([]byte) (RulesInfo, error)                   { return RulesInfo{Version: 1}, nil }
func (anyDocs) CommitRules([]byte) error                               { return nil }
func (anyDocs) CurrentRegistry() (RegistryInfo, bool)                  { return RegistryInfo{}, false }
func (anyDocs) CurrentRules() (RulesInfo, bool)                        { return RulesInfo{}, false }
func (anyDocs) VerifyPass([]byte) (PassInfo, error)                    { return PassInfo{}, ErrNotFound }

type relayDevice struct {
	key  proto.Keypair
	sign ed25519.PrivateKey
	net  *memnet.Host
}

type slowRelay struct {
	t     *testing.T
	nw    *memnet.Network
	srv   *Server
	st    *slowStore
	ident proto.Keypair
	code  string
	room  e2e.RoomID
	ctx   context.Context

	mu      sync.Mutex
	acks    []byte // the code of every Ack the relay sent
	revokes int    // RevokeInvite messages the relay received
}

func newSlowRelay(t *testing.T, with ...func(*RelayConfig)) *slowRelay {
	t.Helper()
	r := &slowRelay{t: t, nw: netOf(t).(*memnet.Network), st: &slowStore{writes: map[string]int{}},
		ident: kp(t), room: e2e.RoomID{1, 2, 3, 4, 5, 6, 7, 8}, ctx: context.Background()}
	var err error
	if r.code, err = relaywire.NewClaimCode(); err != nil {
		t.Fatal(err)
	}
	psk, proof, err := relaywire.ClaimSecrets(r.code)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Identity: r.ident, Listen4: "10.0.0.1:7788", DisableIPv6: true, Network: r.nw, Candidates: []netip.AddrPort{},
		Tap: func(toServer bool, _ uint8, p []byte) {
			r.mu.Lock()
			defer r.mu.Unlock()
			if !toServer && len(p) > 0 && p[0] == relaywire.MsgAck {
				if a, err := relaywire.ParseAck(p); err == nil {
					r.acks = append(r.acks, a.Code)
				}
			}
			if toServer && len(p) > 0 && p[0] == relaywire.MsgRevokeInvite {
				r.revokes++
			}
		},
		Relay: &RelayConfig{Store: r.st, Crypto: anyDocs{},
			Claim: &ClaimRecord{PSK: psk, ProofHash: relaywire.ProofHash(proof), Created: time.Now(), Expires: time.Now().Add(10 * time.Minute)}},
	}
	for _, f := range with {
		f(cfg.Relay)
	}
	r.srv, err = Start(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.srv.Stop)
	return r
}

func (r *slowRelay) device() *relayDevice {
	r.t.Helper()
	_, sign, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		r.t.Fatal(err)
	}
	return &relayDevice{key: kp(r.t), sign: sign, net: device(r.t).(*memnet.Host)}
}

func (r *slowRelay) cfg(d *relayDevice) relayctl.DialConfig {
	return relayctl.DialConfig{Relay: &relaywire.Address{Key: r.ident.Public, Candidates: []netip.AddrPort{r.srv.Addr()}},
		Key: d.key, Network: d.net, HandshakeTimeout: 3 * time.Second}
}

func (r *slowRelay) claim(d *relayDevice) *relayctl.Conn {
	r.t.Helper()
	c, err := relayctl.Claim(r.ctx, r.cfg(d), r.code, d.sign, r.room)
	if err != nil {
		r.t.Fatalf("claim: %v", err)
	}
	r.t.Cleanup(c.Abandon)
	settle()
	return c
}

// member brings d in with an invite of the owner's, to be remembered.
func (r *slowRelay) member(owner *relayDevice, oc *relayctl.Conn, d *relayDevice) *relayctl.Conn {
	r.t.Helper()
	addr := relaywire.Address{Key: r.ident.Public, Candidates: []netip.AddrPort{r.srv.Addr()}}
	id := e2e.PublicIdentity{X25519: owner.key.Public, Ed25519: owner.sign.Public().(ed25519.PublicKey)}
	inv, err := oc.Controller().CreateInvite(r.ctx, &addr, id, r.room, invite.Options{})
	if err != nil {
		r.t.Fatalf("invite: %v", err)
	}
	c, err := relayctl.DialInvite(r.ctx, r.cfg(d), inv.Secret, inv.ID)
	if err != nil {
		r.t.Fatalf("invite dial: %v", err)
	}
	r.t.Cleanup(c.Abandon)
	pend := r.srv.Pending()
	for len(pend) == 0 {
		time.Sleep(10 * time.Millisecond)
		settle()
		pend = r.srv.Pending()
	}
	if err := oc.Controller().Allow(r.ctx, pend[0].ID); err != nil {
		r.t.Fatalf("allow: %v", err)
	}
	time.Sleep(time.Second) // the status, the roster and the saves that follow
	settle()
	return c
}

// sentTo counts the datagrams the relay sends to d from now on.
func (r *slowRelay) sentTo(d *relayDevice) func() int {
	var mu sync.Mutex
	n := 0
	r.nw.Observe(func(g memnet.Datagram) {
		if g.From.Addr() == r.srv.Addr().Addr() && g.To.Addr() == d.net.IP() {
			mu.Lock()
			n++
			mu.Unlock()
		}
	})
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return n
	}
}

type timed struct {
	err   error
	after time.Duration
}

// inBackground runs f and reports its error and how long it took.
func inBackground(f func() error) <-chan timed {
	c := make(chan timed, 1)
	start := time.Now()
	go func() { err := f(); c <- timed{err, time.Since(start)} }()
	return c
}

func testInviteSecret(b byte) (s [32]byte) {
	s[0] = b
	return s
}

func TestRelayVoiceAndPingsDoNotWaitForTheDisk(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newSlowRelay(t)
		owner, a, b := r.device(), r.device(), r.device()
		oc := r.claim(owner)
		ac := r.member(owner, oc, a)
		bc := r.member(owner, oc, b)

		var mu sync.Mutex
		heard := 0
		bc.SetRaw(func(p []byte) {
			if len(p) > 0 && p[0] == proto.MsgVoiceS2C {
				mu.Lock()
				heard++
				mu.Unlock()
			}
		})
		toB := r.sentTo(b)

		r.st.setSlow("rules")
		push := inBackground(func() error { return oc.Controller().PushRules(r.ctx, []byte("rules")) })
		settle()
		const packets = 150 // 3 s of voice
		for i := range packets {
			if err := ac.SendPayload(proto.AppendVoiceC2S(nil, proto.Voice{Seq: uint16(i), Sealed: make([]byte, proto.SealedOverhead+60)})); err != nil {
				t.Fatal(err)
			}
			settle()
			mu.Lock()
			got := heard
			mu.Unlock()
			if got != i+1 {
				t.Fatalf("packet %d, %v into the write: %d arrived", i+1, time.Duration(i)*20*time.Millisecond, got)
			}
			if i%10 == 0 {
				n := toB()
				if err := bc.SendPayload(proto.AppendPing(nil, proto.Ping{})); err != nil {
					t.Fatal(err)
				}
				settle()
				if d := toB() - n; d != 1 {
					t.Fatalf("a ping %v into the write got %d answers", time.Duration(i)*20*time.Millisecond, d)
				}
			}
			if i < packets-1 {
				select {
				case res := <-push:
					t.Fatalf("answered before the write was done: %+v", res)
				default:
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		res := <-push
		if res.err != nil || res.after != slowWrite {
			t.Fatalf("the owner's request: err %v after %v, want an answer after %v", res.err, res.after, slowWrite)
		}
		if n := r.st.count("rules"); n != 1 {
			t.Fatalf("%d writes of the rules", n)
		}
	})
}

func TestRelayAnswersOthersWhileAClaimIsSaved(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newSlowRelay(t)
		a, b := r.device(), r.device()
		toA := r.sentTo(a)
		r.st.setSlow("owner")
		var ac *relayctl.Conn
		claim := inBackground(func() (err error) {
			ac, err = relayctl.Claim(r.ctx, r.cfg(a), r.code, a.sign, r.room)
			return err
		})
		settle()
		before := toA()
		time.Sleep(2500 * time.Millisecond)
		settle()
		// The pings at 1 s and 2 s, and the one the client sends at once when the
		// first answer brings its roaming token.
		if n := toA() - before; n != 3 {
			t.Fatalf("%d answers to the claimer's pings, want 3", n)
		}
		// Somebody else with the code gets a handshake while the owner is saved.
		bctx, cancel := context.WithCancel(r.ctx)
		toB := r.sentTo(b)
		second := inBackground(func() error {
			c, err := relayctl.Claim(bctx, r.cfg(b), r.code, b.sign, r.room)
			if err == nil {
				c.Abandon()
			}
			return err
		})
		settle()
		if toB() == 0 {
			t.Fatal("no handshake answer while the claim is being saved")
		}
		res := <-claim
		if res.err != nil || res.after != slowWrite {
			t.Fatalf("claim: err %v after %v, want %v", res.err, res.after, slowWrite)
		}
		t.Cleanup(ac.Abandon)
		cancel()
		if res := <-second; res.err == nil {
			t.Fatal("the code worked twice")
		}
		if o, ok := r.srv.RelayOwner(); !ok || o.X25519 != a.key.Public {
			t.Fatal("wrong owner")
		}
		if n := r.st.count("owner"); n != 1 {
			t.Fatalf("%d writes of the owner", n)
		}
	})
}

// The owner is on disk once the write is done, so memory must say the same even
// when the claimer has left meanwhile.
func TestRelayClaimerWhoLeavesDuringTheSave(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newSlowRelay(t)
		a := r.device()
		r.st.setSlow("owner")
		ctx, cancel := context.WithCancel(r.ctx)
		claim := inBackground(func() error {
			_, err := relayctl.Claim(ctx, r.cfg(a), r.code, a.sign, r.room)
			return err
		})
		time.Sleep(time.Second)
		cancel() // says goodbye
		<-claim
		time.Sleep(slowWrite)
		settle()
		in := r.srv.RelayInfo()
		if !in.OwnerSet || in.OwnerHere || in.Members != 0 || r.st.count("owner") != 1 {
			t.Fatalf("after the save: %+v, %d owner writes", in, r.st.count("owner"))
		}
	})
}

func TestRelayQueuedMessageOfAGoneSessionIsNotExecuted(t *testing.T) {
	for _, how := range []string{"left", "replaced", "failed closed", "reset"} {
		t.Run(how, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				r := newSlowRelay(t)
				owner := r.device()
				oc := r.claim(owner)
				r.st.setSlow("rules")
				push := inBackground(func() error { return oc.Controller().PushRules(r.ctx, []byte("rules")) })
				settle()
				queued := inBackground(func() error {
					return oc.Controller().RegisterInvite(r.ctx, testInviteSecret(1), time.Hour, 1)
				})
				settle()
				forgotten := make(chan struct{})
				switch how {
				case "left":
					oc.Close()
				case "replaced":
					c, err := relayctl.Dial(r.ctx, r.cfg(owner))
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(c.Abandon)
				case "failed closed":
					go func() { r.srv.RelayFailClosed(); close(forgotten) }()
				case "reset":
					go func() {
						if err := r.srv.RelayApplyReset(&ClaimRecord{Expires: time.Now().Add(time.Minute)}); err != nil {
							t.Error(err)
						}
						close(forgotten)
					}()
				}
				time.Sleep(2 * slowWrite)
				settle()
				if how == "failed closed" || how == "reset" {
					<-forgotten
					if _, ok := r.srv.RelayOwner(); ok {
						t.Fatal("still owned")
					}
				}
				if r.st.count("rules") != 1 {
					t.Fatal("the write in progress did not finish")
				}
				if n, m := r.st.count("invites"), len(r.srv.Invites()); n != 0 || m != 0 {
					t.Fatalf("the queued message was executed: %d writes, %d invites", n, m)
				}
				<-push
				<-queued
			})
		})
	}
}

func TestRelayRepeatDuringASlowWriteIsExecutedOnce(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newSlowRelay(t)
		oc := r.claim(r.device())
		secret := testInviteSecret(1)
		if err := oc.Controller().RegisterInvite(r.ctx, secret, time.Hour, 1); err != nil {
			t.Fatal(err)
		}
		settle()
		writes := r.st.count("invites")
		r.mu.Lock()
		r.acks = nil
		r.mu.Unlock()

		r.st.setSlow("invites")
		res := <-inBackground(func() error { return oc.Controller().RevokeInvite(r.ctx, invite.ID(secret)) })
		if res.err != nil || res.after != slowWrite {
			t.Fatalf("revoke: err %v after %v, want %v", res.err, res.after, slowWrite)
		}
		settle()
		if n := r.st.count("invites") - writes; n != 1 {
			t.Fatalf("%d writes for one revocation", n)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		// A second execution would find nothing to revoke and answer "not found".
		if r.revokes < 2 || len(r.acks) != r.revokes {
			t.Fatalf("%d messages, %d acks", r.revokes, len(r.acks))
		}
		for _, c := range r.acks {
			if c != relaywire.AckOK {
				t.Fatalf("acks %v", r.acks)
			}
		}
	})
}

func TestRelayStopDuringASlowWrite(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newSlowRelay(t)
		oc := r.claim(r.device())
		r.st.setSlow("rules")
		push := inBackground(func() error { return oc.Controller().PushRules(r.ctx, []byte("rules")) })
		settle()
		queued := inBackground(func() error {
			return oc.Controller().RegisterInvite(r.ctx, testInviteSecret(1), time.Hour, 1)
		})
		time.Sleep(time.Second)
		start := time.Now()
		r.srv.Stop()
		if d := time.Since(start); d != slowWrite-time.Second {
			t.Fatalf("Stop took %v, want the rest of the write", d)
		}
		n := r.st.total()
		time.Sleep(time.Minute)
		settle()
		if r.st.total() != n || r.st.count("rules") != 1 || r.st.count("invites") != 0 {
			t.Fatalf("writes after Stop, or a queued message executed: %d, %d rules, %d invites",
				r.st.total(), r.st.count("rules"), r.st.count("invites"))
		}
		<-push
		<-queued
	})
}

// A user ID is free again as soon as its person leaves, and the next one to join
// gets it. A kick that waited for the disk meanwhile must not hit the newcomer.
func TestRelayQueuedKickDoesNotHitTheNextPersonWithTheUserID(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newSlowRelay(t)
		owner := r.device()
		oc := r.claim(owner)
		alice := r.device()
		ac := r.member(owner, oc, alice)
		uid := ac.UserID()

		// Alice leaves while the relay is writing, with the kick for her in the queue
		// behind the write, and Bob joins, so that he has her user ID when the kick's
		// turn comes.
		r.st.setSlow("rules")
		push := inBackground(func() error { return oc.Controller().PushRules(r.ctx, []byte("rules")) })
		settle()
		kick := inBackground(func() error { return oc.Controller().Kick(r.ctx, uid) })
		settle()
		ac.Close()
		settle()
		bob := r.device()
		r.srv.mu.Lock()
		r.srv.rel.provisional[bob.key.Public] = struct{}{} // remembered: let in without a decision
		r.srv.admittedRun[bob.key.Public] = struct{}{}
		r.srv.mu.Unlock()
		bc, err := relayctl.Dial(r.ctx, r.cfg(bob))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(bc.Abandon)
		settle()
		if k, ok := r.srv.UserKey(uid); !ok || k != bob.key.Public {
			t.Fatalf("the test needs Bob to have Alice's user ID %d", uid)
		}
		<-push
		if res := <-kick; res.err != relayctl.ErrNotFound {
			t.Fatalf("kick of a person who has left: %v, want %v", res.err, relayctl.ErrNotFound)
		}
		settle()
		if k, ok := r.srv.UserKey(uid); !ok || k != bob.key.Public {
			t.Fatal("Bob was kicked in place of Alice")
		}
	})
}
