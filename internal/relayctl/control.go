// Package relayctl is the owner's side of a private relay (docs/12-relay.md):
// the control messages that replace what the host's app does in local mode
// (invites, allow and deny, remembered members, rules, kick, mute), the claim
// of a new relay, and a small transport session for programs and tests that
// are not the full app.
//
// The Controller is independent of the transport: the app feeds it the relay
// payloads that arrive on its own session to the relay and gives it a function
// that sends a payload on that same session (the owner has one session per
// relay, so control messages travel beside its voice and pairwise traffic).
// Dial opens a session of its own for everything else.
package relayctl

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/relaywire"
)

// Errors for the answers a relay gives.
var (
	ErrNotFound    = errors.New("relayctl: the relay does not know that person, invite or user")
	ErrRejected    = errors.New("relayctl: the relay refused it (invalid, not newer, or not allowed now)")
	ErrFull        = errors.New("relayctl: a limit of the relay was reached")
	ErrUnavailable = errors.New("relayctl: the relay could not save it")
	ErrNoAnswer    = errors.New("relayctl: no answer from the relay")
	ErrClosed      = errors.New("relayctl: closed")
)

func ackError(code byte) error {
	switch code {
	case relaywire.AckOK:
		return nil
	case relaywire.AckNotFound:
		return ErrNotFound
	case relaywire.AckFull:
		return ErrFull
	case relaywire.AckUnavailable:
		return ErrUnavailable
	default:
		return ErrRejected
	}
}

// Snapshot is the newest state the relay reported. Lists are replaced as a
// whole whenever the relay sends them.
type Snapshot struct {
	Status  relaywire.RelayStatus
	Waiting []relaywire.WaitingEntry
	Invites []relaywire.InviteEntry
	Members []relaywire.MemberEntry
	// Updated is when anything was last received.
	Updated time.Time
	// HaveStatus, HaveWaiting, HaveInvites and HaveMembers say which parts have
	// arrived at least once.
	HaveStatus, HaveWaiting, HaveInvites, HaveMembers bool
}

// Controller sends owner control messages and keeps the relay's reported state.
// It is safe for concurrent use.
type Controller struct {
	send func([]byte) error
	// RetryEvery is how often an unanswered message is sent again (default 300 ms).
	RetryEvery time.Duration
	// Timeout is how long an operation waits for the answer in total (default 6 s).
	Timeout time.Duration

	mu      sync.Mutex
	seq     uint16
	waiters map[uint16]chan byte
	snap    Snapshot
	xfer    byte
	change  func()
	observe func([]byte)
}

// New returns a Controller that sends with send.
func New(send func(payload []byte) error) *Controller {
	return &Controller{send: send, RetryEvery: 300 * time.Millisecond, Timeout: 6 * time.Second, waiters: map[uint16]chan byte{}}
}

// Observe sets a function that sees every relay payload before it is handled
// (tests and diagnostics). It must not block.
func (c *Controller) Observe(f func(payload []byte)) {
	c.mu.Lock()
	c.observe = f
	c.mu.Unlock()
}

// OnChange sets a function called (without locks) when the state changed.
func (c *Controller) OnChange(f func()) {
	c.mu.Lock()
	c.change = f
	c.mu.Unlock()
}

// Snapshot returns the reported state.
func (c *Controller) Snapshot() Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.snap
	s.Waiting = append([]relaywire.WaitingEntry(nil), s.Waiting...)
	s.Invites = append([]relaywire.InviteEntry(nil), s.Invites...)
	s.Members = append([]relaywire.MemberEntry(nil), s.Members...)
	return s
}

// Handle processes a payload that arrived from the relay and reports whether it
// was one of the relay's messages (types 0x2A to 0x2E). Malformed ones are
// consumed and ignored.
func (c *Controller) Handle(pl []byte) bool {
	if len(pl) == 0 || !relaywire.IsRelayMsg(pl[0]) {
		return false
	}
	now := time.Now()
	var changed bool
	c.mu.Lock()
	if c.observe != nil {
		c.observe(pl)
	}
	switch pl[0] {
	case relaywire.MsgAck:
		if a, err := relaywire.ParseAck(pl); err == nil {
			if ch := c.waiters[a.Seq]; ch != nil {
				select {
				case ch <- a.Code:
				default:
				}
			}
		}
	case relaywire.MsgRelayStatus:
		if s, err := relaywire.ParseRelayStatus(pl); err == nil {
			c.snap.Status, c.snap.HaveStatus, c.snap.Updated, changed = s, true, now, true
		}
	case relaywire.MsgWaiting:
		if l, err := relaywire.ParseWaiting(pl); err == nil {
			c.snap.Waiting, c.snap.HaveWaiting, c.snap.Updated, changed = l, true, now, true
		}
	case relaywire.MsgInvites:
		if l, err := relaywire.ParseInvites(pl); err == nil {
			c.snap.Invites, c.snap.HaveInvites, c.snap.Updated, changed = l, true, now, true
		}
	case relaywire.MsgMembers:
		if l, err := relaywire.ParseMembers(pl); err == nil {
			c.snap.Members, c.snap.HaveMembers, c.snap.Updated, changed = l, true, now, true
		}
	}
	f := c.change
	c.mu.Unlock()
	if changed && f != nil {
		f()
	}
	return true
}

// do sends the message built by build(seq) until the relay answers it.
func (c *Controller) do(ctx context.Context, build func(seq uint16) []byte) (byte, error) {
	c.mu.Lock()
	c.seq++
	if c.seq == 0 {
		c.seq++
	}
	seq := c.seq
	ch := make(chan byte, 1)
	c.waiters[seq] = ch
	retry, total := c.RetryEvery, c.Timeout
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.waiters, seq)
		c.mu.Unlock()
	}()
	msg := build(seq)
	deadline := time.NewTimer(total)
	defer deadline.Stop()
	tick := time.NewTicker(retry)
	defer tick.Stop()
	for {
		if err := c.send(msg); err != nil {
			return 0, err
		}
		select {
		case code := <-ch:
			return code, nil
		case <-tick.C:
		case <-deadline.C:
			return 0, ErrNoAnswer
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
}

func (c *Controller) run(ctx context.Context, build func(seq uint16) []byte) error {
	code, err := c.do(ctx, build)
	if err != nil {
		return err
	}
	return ackError(code)
}

// RegisterInvite registers an invite secret with the relay (see NewInvite).
func (c *Controller) RegisterInvite(ctx context.Context, secret [32]byte, ttl time.Duration, uses int) error {
	if ttl <= 0 || ttl > invite.MaxExpiry || uses < 1 || uses > invite.MaxUses {
		return ErrRejected
	}
	return c.run(ctx, func(seq uint16) []byte {
		return relaywire.AppendRegisterInvite(nil, relaywire.RegisterInvite{Seq: seq, ID: invite.ID(secret), Secret: secret,
			TTLSeconds: uint32(ttl / time.Second), Uses: uint8(uses)})
	})
}

// RevokeInvite deletes an invite on the relay.
func (c *Controller) RevokeInvite(ctx context.Context, id [8]byte) error {
	return c.run(ctx, func(seq uint16) []byte {
		return relaywire.AppendRevokeInvite(nil, relaywire.RevokeInvite{Seq: seq, ID: id})
	})
}

// Allow admits a waiting person for good as far as the relay is concerned; the
// owner's registry (PushRegistry) is what remembers them.
func (c *Controller) Allow(ctx context.Context, waitID uint32) error {
	return c.decide(ctx, waitID, relaywire.DecideRemember, nil)
}

// AllowOnce admits a waiting person with a guest pass signed by the owner (see
// NewGuestPass).
func (c *Controller) AllowOnce(ctx context.Context, waitID uint32, pass []byte) error {
	return c.decide(ctx, waitID, relaywire.DecideOnce, pass)
}

// Deny refuses a waiting person.
func (c *Controller) Deny(ctx context.Context, waitID uint32) error {
	return c.decide(ctx, waitID, relaywire.DecideDeny, nil)
}

func (c *Controller) decide(ctx context.Context, waitID uint32, d byte, pass []byte) error {
	return c.run(ctx, func(seq uint16) []byte {
		return relaywire.AppendDecide(nil, relaywire.Decide{Seq: seq, WaitID: waitID, Decision: d, Pass: pass})
	})
}

// PushRegistry sends the newest signed registry; the relay checks the owner's
// signature, the room and that the version is newer.
func (c *Controller) PushRegistry(ctx context.Context, signed []byte) error {
	return c.pushDoc(ctx, relaywire.DocRegistry, signed)
}

// PushRules sends the newest signed rules.
func (c *Controller) PushRules(ctx context.Context, signed []byte) error {
	return c.pushDoc(ctx, relaywire.DocRules, signed)
}

func (c *Controller) pushDoc(ctx context.Context, kind byte, doc []byte) error {
	chunks, err := relaywire.Chunks(doc)
	if err != nil {
		return ErrRejected
	}
	c.mu.Lock()
	c.xfer++
	xfer := c.xfer
	c.mu.Unlock()
	var last byte
	for i, ch := range chunks {
		code, err := c.do(ctx, func(seq uint16) []byte {
			return relaywire.AppendPushDoc(nil, relaywire.PushDoc{Seq: seq, Kind: kind, Xfer: xfer, Index: byte(i), Count: byte(len(chunks)), Chunk: ch})
		})
		if err != nil {
			return err
		}
		last = code
		if code != relaywire.AckMore && code != relaywire.AckOK {
			return ackError(code)
		}
	}
	if last == relaywire.AckMore {
		return ErrRejected // the relay never completed the document
	}
	return nil
}

// Kick disconnects a user and bans their key until the relay restarts.
func (c *Controller) Kick(ctx context.Context, uid uint8) error {
	return c.userCmd(ctx, relaywire.MsgKick, uid)
}

// StopShare ends a user's screen share.
func (c *Controller) StopShare(ctx context.Context, uid uint8) error {
	return c.userCmd(ctx, relaywire.MsgStopShare, uid)
}

// StopMusic ends a user's music.
func (c *Controller) StopMusic(ctx context.Context, uid uint8) error {
	return c.userCmd(ctx, relaywire.MsgStopMusic, uid)
}

func (c *Controller) userCmd(ctx context.Context, t byte, uid uint8) error {
	return c.run(ctx, func(seq uint16) []byte { return relaywire.AppendUserCmd(nil, t, relaywire.UserCmd{Seq: seq, UID: uid}) })
}

// ServerMute mutes or unmutes a user for everyone.
func (c *Controller) ServerMute(ctx context.Context, uid uint8, on bool) error {
	return c.run(ctx, func(seq uint16) []byte {
		return relaywire.AppendServerMute(nil, relaywire.ServerMute{Seq: seq, UID: uid, On: on})
	})
}

// Sync asks the relay to send its state now.
func (c *Controller) Sync(ctx context.Context) error {
	return c.run(ctx, func(seq uint16) []byte { return relaywire.AppendSync(nil, relaywire.Sync{Seq: seq}) })
}

// ---------------------------------------------------------------- helpers

// Invite is a new relay invite: the text to give out and what the relay needs.
type Invite struct {
	Code   string
	ID     [8]byte
	Secret [32]byte
	TTL    time.Duration
	Uses   int
}

// NewInvite makes an invite for the room of owner on the relay at addr. It is
// not known to the relay until Register (or Controller.CreateInvite) is called.
func NewInvite(addr *relaywire.Address, owner e2e.PublicIdentity, room e2e.RoomID, opts invite.Options) (*Invite, error) {
	if opts.Expiry == 0 {
		opts.Expiry = invite.DefaultExpiry
	}
	if opts.Uses == 0 {
		opts.Uses = 1
	}
	if opts.Expiry < 0 || opts.Expiry > invite.MaxExpiry || opts.Uses < 1 || opts.Uses > invite.MaxUses || len(owner.Ed25519) != ed25519.PublicKeySize {
		return nil, invite.ErrBadOptions
	}
	inv := invite.Invite{Mode: invite.ModeRelay, HostKey: addr.Key, HostDevice: owner.X25519, Room: room, Candidates: addr.Candidates}
	copy(inv.HostSign[:], owner.Ed25519)
	if _, err := rand.Read(inv.Secret[:]); err != nil {
		return nil, err
	}
	code, err := inv.Encode()
	if err != nil {
		return nil, err
	}
	return &Invite{Code: code, ID: inv.ID(), Secret: inv.Secret, TTL: opts.Expiry, Uses: opts.Uses}, nil
}

// CreateInvite makes an invite and registers it with the relay. The code is
// only returned once the relay has the secret.
func (c *Controller) CreateInvite(ctx context.Context, addr *relaywire.Address, owner e2e.PublicIdentity, room e2e.RoomID, opts invite.Options) (*Invite, error) {
	inv, err := NewInvite(addr, owner, room, opts)
	if err != nil {
		return nil, err
	}
	if err := c.RegisterInvite(ctx, inv.Secret, inv.TTL, inv.Uses); err != nil {
		return nil, fmt.Errorf("registering the invite: %w", err)
	}
	return inv, nil
}

// NewGuestPass signs a guest pass for a person the owner allows once. sign is
// the owner's signing key; issue is the number of the pass (from the room's counter, never 0); guest is the identity the person proved in their
// join request; name is the name the owner approved for them (members show it
// while the owner is away).
func NewGuestPass(sign ed25519.PrivateKey, room e2e.RoomID, guest e2e.PublicIdentity, name string, issue uint32) (signed []byte, id e2e.PassID, err error) {
	if _, err = rand.Read(id[:]); err != nil {
		return nil, id, err
	}
	p := &e2e.GuestPass{Room: room, ID: id, Issue: issue, Guest: guest, Name: name}
	signed, err = p.Sign(sign)
	return signed, id, err
}
