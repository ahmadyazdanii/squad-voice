package relayctl

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/pairframe"
	"squadvoice/internal/proto"
	"squadvoice/internal/relaywire"
)

// Approving people in a room the owner is not in (docs/14, 14.5 and 14.12). An
// Approver holds a manage session with one room. It answers the pairwise channel
// each waiting person opens to "the owner", learns who they are from their join
// request, and admits or refuses them. It signs nothing: the caller does, since
// the caller owns the room's members, passes and version counters.

// Errors of an Approver.
var (
	// ErrGone: the person does not wait any more (left, timed out, or already
	// answered).
	ErrGone = errors.New("relayctl: that person is not waiting any more")
	// ErrOwnerInRoom: the owner is in the room with an ordinary session, which is
	// where this person is answered.
	ErrOwnerInRoom = errors.New("relayctl: the owner is in that room, approve there")
	// ErrDisconnected: there is no manage session with the room just now.
	ErrDisconnected = errors.New("relayctl: not connected to the room")
	// ErrNoReceipt: the person did not show in time that they hold the document
	// they need to take part.
	ErrNoReceipt = errors.New("relayctl: the person did not confirm the document in time")
	// ErrBusy: that person is being approved already.
	ErrBusy = errors.New("relayctl: that person is being approved already")
	// ErrDocuments: what the caller signed does not fit the person or the room.
	ErrDocuments = errors.New("relayctl: the signed documents do not admit that person")
)

// ApproveStage says how far an approval came.
type ApproveStage uint8

// Stages of an approval, in order.
const (
	StageSign    ApproveStage = iota + 1 // checking the person, signing
	StagePush                            // giving the registry to the relay
	StageReceipt                         // giving the document to the person
	StageDecide                          // telling the relay to let them in
)

// ApproveError is why an approval did not finish.
type ApproveError struct {
	Stage ApproveStage
	// Issued says that what the caller signed for this person may have reached
	// the relay or the person, so it must be undone: push a registry without the
	// entry ("remember"), or one that lists the pass as ended ("once"). After
	// StageDecide with ErrNoAnswer the person may even be in the room; that
	// registry removes them too.
	Issued bool
	Err    error
}

func (e *ApproveError) Error() string {
	return "relayctl: approval failed " + [...]string{"", "before signing", "at the relay", "at the person", "at the decision"}[e.Stage] + ": " + e.Err.Error()
}

// Unwrap gives the cause.
func (e *ApproveError) Unwrap() error { return e.Err }

// Request is a waiting person whose join request checks out: the channel it
// came over, the request and the key the relay says waits are the same device.
type Request struct {
	WaitID   uint32
	Identity e2e.PublicIdentity
	Name     string
	// DuplicateName: another waiting person uses the same name.
	DuplicateName bool
	SafetyCode    string
	Since         time.Time
}

// Documents are what the caller signed for an approval.
type Documents struct {
	// Registry is the signed registry. For "remember" it is required, holds the
	// person with "can join without the owner", and is pushed to the relay before
	// the person gets it. For "once" it is optional and only handed over: the
	// current one lets the person verify the members.
	Registry []byte
	// Pass is the person's signed guest pass ("once" only, required).
	Pass []byte
	// Rules are the current signed rules, handed over if given.
	Rules []byte
}

// ApproverConfig configures an Approver.
type ApproverConfig struct {
	// Dial reaches the room: Relay.Key is the room's public key, Key the owner's
	// device key.
	Dial DialConfig
	Room e2e.RoomID
	// Sign is the owner's signing public key (the private key stays with the
	// caller).
	Sign ed25519.PublicKey
	// OnChange is called, without locks, when Requests, Connected or Err changed.
	// It must not block.
	OnChange func()
	// ReceiptTimeout is how long Approve waits for the person to confirm the
	// document (default 15 s).
	ReceiptTimeout time.Duration
	// RetryMax is the longest pause between two tries to reach a room that does
	// not answer; the pause doubles from 1 s up to it (default 5 s). A relay
	// older than room management never answers, so an app that may run for hours
	// makes this long.
	RetryMax time.Duration
}

const (
	approvePoll     = time.Second
	approveDead     = 10 * time.Second // nothing answered: the relay dropped the session
	approveReceipt  = 15 * time.Second
	approveRedial   = time.Second
	approveRedialUp = 5 * time.Second
	// helloAfter is how long a waiting person may be silent before it is asked to
	// open its channel again (it may hold one to an Approver that is gone), and
	// helloGap the least time between two such asks of one user ID.
	helloAfter = 2 * time.Second
	helloGap   = 3 * time.Second
	// Limits on the first handshake messages, each of which costs public key work:
	// per user ID and for all.
	apHSRate, apHSBurst   = 2.0, 5.0
	apAllRate, apAllBurst = 8.0, 16.0
	// maxApPeers bounds the channels kept.
	maxApPeers = 32
)

// repeatAfter spaces the repeats of a document until the person confirms it. The
// last one is well inside the time a part of a long message is kept (5 s).
var repeatAfter = [...]time.Duration{300 * time.Millisecond, 700 * time.Millisecond, 1500 * time.Millisecond, 2 * time.Second}

type apBucket struct {
	tokens float64
	last   time.Time
}

func (b *apBucket) take(now time.Time, rate, burst float64) bool {
	if b.last.IsZero() {
		b.tokens, b.last = burst, now
	}
	b.tokens = min(burst, b.tokens+now.Sub(b.last).Seconds()*rate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// apPeer is the channel to one user ID.
type apPeer struct {
	key      [32]byte // the device the handshake proved
	ch       *e2e.PairChannel
	hs1, hs2 []byte
	in       pairframe.Joiner
	msgNo    uint16
	at       time.Time
	listed   bool // the waiting list has held it
	join     *e2e.JoinRequest
	haveReg  uint32
	pass     []byte // the guest pass the person showed back
}

// Approver approves the people who wait in one room. It connects by itself and
// again after the session is lost, and is safe for concurrent use.
type Approver struct {
	cfg    ApproverConfig
	owner  e2e.PublicIdentity
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	// wake ends a pause between two tries (Redial); abandoned makes the last
	// session end without a word (Abandon).
	wake      chan struct{}
	abandoned atomic.Bool
	// pushing lets one approval at a time sign and push, so that the versions of
	// the registries reach the relay in the order they were made. A channel, not a
	// mutex, so that a test on virtual time sees a waiter as blocked.
	pushing chan struct{}

	mu      sync.Mutex
	epoch   uint64 // of the session whose datagrams count
	m       *Manager
	ctl     *Controller
	err     error
	listed  bool // this session has sent a waiting list
	rev     uint32
	flags   byte
	waiting []relaywire.WaitingEntry
	since   map[uint32]time.Time
	heard   time.Time
	poll    uint32
	peers   map[uint8]*apPeer
	hello   map[uint8]time.Time
	hs      map[uint8]*apBucket
	hsAll   apBucket
	busy    map[uint32]bool
	changed chan struct{} // closed and replaced whenever something changed
}

// StartApprover starts an Approver. It returns at once; Connected and Err tell
// how the connection goes. Close it.
func StartApprover(cfg ApproverConfig) (*Approver, error) {
	if cfg.Dial.Relay == nil || len(cfg.Dial.Relay.Candidates) == 0 || cfg.Room == (e2e.RoomID{}) || len(cfg.Sign) != ed25519.PublicKeySize {
		return nil, errors.New("relayctl: an approver needs the room's address and ID and the owner's signing key")
	}
	if cfg.ReceiptTimeout <= 0 {
		cfg.ReceiptTimeout = approveReceipt
	}
	if cfg.RetryMax <= 0 {
		cfg.RetryMax = approveRedialUp
	}
	a := *cfg.Dial.Relay
	a.Candidates = slices.Clone(a.Candidates)
	cfg.Dial.Relay = &a
	ap := &Approver{cfg: cfg, owner: e2e.PublicIdentity{X25519: cfg.Dial.Key.Public, Ed25519: bytes.Clone(cfg.Sign)},
		wake: make(chan struct{}, 1), pushing: make(chan struct{}, 1), since: map[uint32]time.Time{}, peers: map[uint8]*apPeer{},
		hello: map[uint8]time.Time{}, hs: map[uint8]*apBucket{}, busy: map[uint32]bool{}, changed: make(chan struct{})}
	ap.ctx, ap.cancel = context.WithCancel(context.Background())
	ap.wg.Add(1)
	go ap.run()
	return ap, nil
}

// Close ends the session; approvals still under way fail with ErrClosed. The
// relay is told, so that who waits learns at once that nobody will answer.
func (a *Approver) Close() {
	a.cancel()
	a.wg.Wait()
}

// Abandon is Close without telling the relay. The relay keeps the session until
// it has been silent too long, so who waits stays: it is for an owner who is
// about to enter the room, or to approve from there again at once.
func (a *Approver) Abandon() {
	a.abandoned.Store(true)
	a.Close()
}

// Redial ends the pause before the next try, if there is no session: somebody is
// waiting for one.
func (a *Approver) Redial() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *Approver) run() {
	defer a.wg.Done()
	backoff := time.Duration(0)
	for a.ctx.Err() == nil {
		if backoff > 0 {
			select {
			case <-a.ctx.Done():
				return
			case <-a.wake:
			case <-time.After(backoff):
			}
		}
		if a.session() {
			backoff = 0 // it was up: dial again at once
			continue
		}
		backoff = min(max(2*backoff, approveRedial), a.cfg.RetryMax)
	}
}

// session dials and serves one manage session. It reports whether it was up.
func (a *Approver) session() bool {
	a.mu.Lock()
	a.epoch++
	epoch := a.epoch
	a.mu.Unlock()
	m, err := dialManage(a.ctx, a.cfg.Dial, func(pl []byte) { a.receive(epoch, pl) })
	a.mu.Lock()
	if err != nil {
		changed := !errors.Is(a.err, err) && a.ctx.Err() == nil
		if changed {
			a.err = err
			a.signalLocked()
		}
		a.mu.Unlock()
		a.notify(changed)
		return false
	}
	a.m, a.ctl, a.err = m, New(m.send), nil
	a.listed, a.rev, a.heard = false, 0, time.Now()
	a.signalLocked()
	a.mu.Unlock()
	a.notify(true)

	t := time.NewTicker(approvePoll)
	defer t.Stop()
	for alive := true; alive; {
		a.tick(m)
		select {
		case <-a.ctx.Done():
			alive = false
		case <-m.Done():
			alive = false
		case <-t.C:
			a.mu.Lock()
			alive = time.Since(a.heard) < approveDead
			a.mu.Unlock()
		}
	}
	ended := m.Err()
	if a.abandoned.Load() {
		m.abandon()
	} else {
		m.Close()
	}
	a.mu.Lock()
	a.epoch++
	a.m, a.ctl = nil, nil
	a.listed, a.waiting, a.flags = false, nil, 0
	clear(a.since)
	if a.ctx.Err() == nil {
		if ended == nil {
			ended = ErrNoAnswer
		}
		a.err = ended
	}
	a.signalLocked()
	a.mu.Unlock()
	a.notify(true)
	return true
}

// tick asks for the waiting list, which also keeps the session, and asks silent
// waiting people to open their channel.
func (a *Approver) tick(m *Manager) {
	a.mu.Lock()
	a.poll++
	if a.poll == 0 {
		a.poll++
	}
	out := [][]byte{relaywire.AppendListWaiting(nil, a.poll)}
	now := time.Now()
	if a.flags&relaywire.WaitingOwnerHere == 0 {
		for _, e := range a.waiting {
			if p := a.peers[e.UID]; (p == nil || p.key != e.Key) && now.Sub(a.since[e.ID]) >= helloAfter {
				if h := a.helloLocked(e.UID, now); h != nil {
					out = append(out, h)
				}
			}
		}
	}
	a.mu.Unlock()
	for _, pl := range out {
		_ = m.send(pl)
	}
}

func (a *Approver) helloLocked(uid uint8, now time.Time) []byte {
	if t, ok := a.hello[uid]; ok && now.Sub(t) < helloGap {
		return nil
	}
	a.hello[uid] = now
	return proto.AppendPairC2S(nil, uid, []byte{pairframe.Hello})
}

func (a *Approver) signalLocked() {
	close(a.changed)
	a.changed = make(chan struct{})
}

func (a *Approver) notify(changed bool) {
	if changed && a.cfg.OnChange != nil {
		a.cfg.OnChange()
	}
}

// receive takes a datagram of the session with this number (read goroutine).
func (a *Approver) receive(epoch uint64, pl []byte) {
	a.mu.Lock()
	if epoch != a.epoch || a.m == nil {
		a.mu.Unlock()
		return
	}
	m, ctl := a.m, a.ctl
	var out [][]byte
	changed := false
	switch pl[0] {
	case relaywire.MsgAck:
		a.mu.Unlock()
		ctl.Handle(pl)
		return
	case relaywire.MsgWaitingList:
		if l, err := relaywire.ParseWaitingList(pl); err == nil {
			changed = a.listLocked(l)
		}
	case proto.MsgPairS2C:
		if from, op, err := proto.ParsePairS2C(pl); err == nil {
			out, changed = a.pairLocked(from, op, time.Now())
		}
	}
	if changed {
		a.signalLocked()
	}
	a.mu.Unlock()
	for _, p := range out {
		_ = m.send(p)
	}
	a.notify(changed)
}

func (a *Approver) listLocked(l relaywire.WaitingList) (changed bool) {
	now := time.Now()
	a.heard = now
	if a.listed && l.Revision < a.rev {
		return false // late
	}
	same := func(x, y relaywire.WaitingEntry) bool { return x.ID == y.ID && x.UID == y.UID && x.Key == y.Key }
	changed = !a.listed || l.Flags != a.flags || !slices.EqualFunc(l.Waiting, a.waiting, same)
	a.listed, a.rev, a.flags, a.waiting = true, l.Revision, l.Flags, l.Waiting
	present := map[uint8][32]byte{}
	since := make(map[uint32]time.Time, len(l.Waiting))
	for _, e := range l.Waiting {
		present[e.UID] = e.Key
		if t, ok := a.since[e.ID]; ok {
			since[e.ID] = t
		} else {
			since[e.ID] = now.Add(-time.Duration(e.AgeSec) * time.Second)
		}
	}
	a.since = since
	for uid, p := range a.peers {
		if k, ok := present[uid]; ok && k == p.key {
			p.listed = true
		} else if p.listed || now.Sub(p.at) > approveDead {
			// It waited and is gone. One that was never listed may only be ahead of
			// the list.
			delete(a.peers, uid)
		}
	}
	return changed
}

// pairLocked handles one opaque pairwise message from user ID from, and returns
// the payloads to send.
func (a *Approver) pairLocked(from uint8, op []byte, now time.Time) (out [][]byte, changed bool) {
	p := a.peers[from]
	switch op[0] {
	case pairframe.HS1:
		msg := op[1:]
		if p != nil && bytes.Equal(p.hs1, msg) {
			return [][]byte{proto.AppendPairC2S(nil, from, p.hs2)}, false // repeated
		}
		b := a.hs[from]
		if b == nil {
			b = &apBucket{}
			a.hs[from] = b
		}
		if !b.take(now, apHSRate, apHSBurst) || !a.hsAll.take(now, apAllRate, apAllBurst) {
			return nil, false
		}
		ch, err := e2e.NewPairResponder(e2e.PairIK, a.cfg.Room, a.cfg.Dial.Key, nil)
		if err != nil {
			return nil, false
		}
		reply, done, err := ch.Handshake(msg)
		if err != nil || !done {
			return nil, false
		}
		key, ok := ch.RemoteStatic()
		if !ok || (p == nil && len(a.peers) >= maxApPeers) {
			return nil, false
		}
		n := &apPeer{key: key, ch: ch, hs1: bytes.Clone(msg), hs2: pairframe.Frame(pairframe.HS2, reply), at: now}
		if p != nil && p.key == key {
			n.join, n.listed = p.join, p.listed // the same person over a new channel
		}
		a.peers[from] = n
		return [][]byte{proto.AppendPairC2S(nil, from, n.hs2)}, p != nil && p.key != key
	case pairframe.Data:
		if p == nil {
			if h := a.helloLocked(from, now); h != nil {
				out = append(out, h)
			}
			return out, false
		}
		ct, ok := p.in.Feed(op[1:], now)
		if !ok {
			return nil, false
		}
		pt, err := p.ch.Open(ct)
		if err != nil {
			return nil, false
		}
		return nil, p.message(pt)
	}
	return nil, false
}

// message takes what the person sent over the channel.
func (p *apPeer) message(pt []byte) (changed bool) {
	switch typ, _ := e2e.PairMessageType(pt); typ {
	case e2e.MsgJoinRequest:
		j, err := e2e.DecodeJoinRequest(pt)
		if err != nil || j.Identity.X25519 != p.key {
			return false
		}
		changed = p.join == nil || !p.join.Identity.Equal(j.Identity) || p.join.Name != j.Name
		p.join = j
	case e2e.MsgDocHave:
		if reg, _, err := e2e.DecodeDocHave(pt); err == nil && reg > p.haveReg {
			p.haveReg, changed = reg, true
		}
	case e2e.MsgGuestPass:
		if signed, err := e2e.DecodeGuestPass(pt); err == nil && !bytes.Equal(signed, p.pass) {
			p.pass, changed = bytes.Clone(signed), true
		}
	}
	return changed
}

// Connected reports whether the manage session is up.
func (a *Approver) Connected() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.m != nil
}

// Err says why there is no session (nil while there is one, and at the start).
func (a *Approver) Err() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.err
}

// Waiting is how many people the relay says wait, those whose join request has
// not arrived yet included.
func (a *Approver) Waiting() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.waiting)
}

// OwnerInRoom reports whether people wait while the owner is in the room, where
// they are then answered.
func (a *Approver) OwnerInRoom() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.flags&relaywire.WaitingOwnerHere != 0
}

// Requests are the waiting people whose join request checks out, longest
// waiting first.
func (a *Approver) Requests() []Request {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.requestsLocked()
}

func (a *Approver) requestsLocked() []Request {
	var out []Request
	names := map[string]int{}
	for _, e := range a.waiting {
		p := a.peers[e.UID]
		if p == nil || p.key != e.Key || p.join == nil {
			continue
		}
		name := proto.SanitizeName(p.join.Name)
		names[proto.NameKey(name)]++
		out = append(out, Request{WaitID: e.ID, Identity: p.join.Identity, Name: name,
			SafetyCode: e2e.SafetyCode(a.owner, p.join.Identity), Since: a.since[e.ID]})
	}
	for i := range out {
		out[i].DuplicateName = names[proto.NameKey(out[i].Name)] > 1
	}
	return out
}

// Manager is the manage session in use (ok false: none). With the first room it
// is also how rooms are created, listed and deleted while its Approver runs,
// since a second session would replace this one. Do not close it.
func (a *Approver) Manager() (m *Manager, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.m, a.m != nil
}

func (a *Approver) controller() (*Controller, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ctl == nil {
		return nil, ErrDisconnected
	}
	return a.ctl, nil
}

// PushRegistry gives the relay a signed registry of the room, for example one
// that undoes an approval.
func (a *Approver) PushRegistry(ctx context.Context, signed []byte) error {
	c, err := a.controller()
	if err != nil {
		return err
	}
	return c.PushRegistry(ctx, signed)
}

// PushRules gives the relay the signed rules of the room.
func (a *Approver) PushRules(ctx context.Context, signed []byte) error {
	c, err := a.controller()
	if err != nil {
		return err
	}
	return c.PushRules(ctx, signed)
}

// CreateInvite makes an invite for the room, as Controller.CreateInvite does.
func (a *Approver) CreateInvite(ctx context.Context, opts invite.Options) (*Invite, error) {
	c, err := a.controller()
	if err != nil {
		return nil, err
	}
	inv, err := c.CreateInvite(ctx, a.cfg.Dial.Relay, a.owner, a.cfg.Room, opts)
	return inv, asked(err)
}

// RevokeInvite takes an invite of the room back.
func (a *Approver) RevokeInvite(ctx context.Context, id [8]byte) error {
	c, err := a.controller()
	if err != nil {
		return err
	}
	return asked(c.RevokeInvite(ctx, id))
}

// liveLocked returns the channel to the person of req, if they still wait and it
// is up. err is set when an approval cannot go on: without it, a nil peer means
// "not just now" (the session or the channel is being set up again).
func (a *Approver) liveLocked(req Request) (p *apPeer, uid uint8, err error) {
	if !a.listed {
		return nil, 0, nil
	}
	i := slices.IndexFunc(a.waiting, func(e relaywire.WaitingEntry) bool { return e.ID == req.WaitID && e.Key == req.Identity.X25519 })
	if i < 0 {
		return nil, 0, ErrGone
	}
	if a.flags&relaywire.WaitingOwnerHere != 0 {
		return nil, 0, ErrOwnerInRoom
	}
	uid = a.waiting[i].UID
	if p = a.peers[uid]; p == nil || p.key != req.Identity.X25519 || p.join == nil || !p.join.Identity.Equal(req.Identity) {
		return nil, uid, nil
	}
	return p, uid, nil
}

// ready is liveLocked for a step that needs the person now.
func (a *Approver) ready(req Request) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.listed {
		return ErrDisconnected
	}
	p, _, err := a.liveLocked(req)
	if err == nil && p == nil {
		err = ErrGone
	}
	return err
}

// Deny refuses a waiting person.
func (a *Approver) Deny(ctx context.Context, req Request) error {
	a.mu.Lock()
	c := a.ctl
	listed := a.listed
	i := slices.IndexFunc(a.waiting, func(e relaywire.WaitingEntry) bool { return e.ID == req.WaitID && e.Key == req.Identity.X25519 })
	a.mu.Unlock()
	switch {
	case !listed:
		return ErrDisconnected
	case i < 0:
		return ErrGone
	}
	err := c.Deny(ctx, req.WaitID)
	if errors.Is(err, ErrNotFound) {
		err = ErrGone
	}
	return err
}

// Approve lets a waiting person in: relaywire.DecideRemember or
// relaywire.DecideOnce. sign is called to sign the documents for them. The order
// is what makes them able to take part: the registry goes to the relay
// ("remember"), then the registry or pass to the person, and only when they have
// shown that they hold it the relay is told to let them in. Every failure is an
// *ApproveError.
func (a *Approver) Approve(ctx context.Context, req Request, decision byte, sign func(Request) (Documents, error)) error {
	if decision != relaywire.DecideOnce && decision != relaywire.DecideRemember {
		return &ApproveError{Stage: StageSign, Err: ErrDocuments}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(a.ctx, cancel)
	defer stop()
	stage, issued := StageSign, false
	fail := func(err error) error {
		if a.ctx.Err() != nil {
			err = ErrClosed
		}
		return &ApproveError{Stage: stage, Issued: issued, Err: err}
	}

	a.mu.Lock()
	busy := a.busy[req.WaitID]
	a.busy[req.WaitID] = true
	a.mu.Unlock()
	if busy {
		return fail(ErrBusy)
	}
	defer func() {
		a.mu.Lock()
		delete(a.busy, req.WaitID)
		a.mu.Unlock()
	}()

	select {
	case a.pushing <- struct{}{}:
	case <-ctx.Done():
		return fail(ctx.Err())
	}
	unlock := sync.OnceFunc(func() { <-a.pushing })
	defer unlock()
	if err := a.ready(req); err != nil {
		return fail(err)
	}
	docs, err := sign(req)
	if err != nil {
		return fail(err)
	}
	msgs, version, err := a.messages(req, decision, docs)
	if err != nil {
		return fail(err)
	}
	if decision == relaywire.DecideRemember {
		stage = StagePush
		c, err := a.controller()
		if err != nil {
			return fail(err)
		}
		if err := asked(c.PushRegistry(ctx, docs.Registry)); err != nil {
			// A refusal means the relay did not take it; anything else may have.
			issued = !errors.Is(err, ErrRejected) && !errors.Is(err, ErrUnavailable) && !errors.Is(err, ErrFull)
			return fail(err)
		}
		issued = true
	}
	unlock()

	stage, issued = StageReceipt, true
	if err := a.handOver(ctx, req, msgs, func(p *apPeer) bool {
		if decision == relaywire.DecideOnce {
			return bytes.Equal(p.pass, docs.Pass)
		}
		return p.haveReg >= version
	}); err != nil {
		return fail(err)
	}

	stage = StageDecide
	if err := a.ready(req); err != nil {
		return fail(err)
	}
	c, err := a.controller()
	if err != nil {
		return fail(err)
	}
	if decision == relaywire.DecideOnce {
		err = asked(c.AllowOnce(ctx, req.WaitID, docs.Pass))
	} else {
		err = asked(c.Allow(ctx, req.WaitID))
	}
	if errors.Is(err, ErrNotFound) {
		err = ErrGone
	}
	if err != nil {
		return fail(err)
	}
	return nil
}

// asked gives the error of a request made over a manage session its meaning:
// one that was sent on a session that ended meanwhile says so.
func asked(err error) error {
	if errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("%w: %w", ErrDisconnected, err)
	}
	return err
}

// messages checks what the caller signed and returns the pairwise messages that
// hand it over, and the registry's version ("remember").
func (a *Approver) messages(req Request, decision byte, docs Documents) (msgs [][]byte, version uint32, err error) {
	add := func(m []byte, e error) {
		if e != nil {
			err = ErrDocuments
			return
		}
		msgs = append(msgs, m)
	}
	switch decision {
	case relaywire.DecideRemember:
		reg, e := e2e.ParseSignedRegistry(docs.Registry, a.owner)
		if e != nil || reg.Room != a.cfg.Room || docs.Pass != nil {
			return nil, 0, ErrDocuments
		}
		en, ok := reg.Find(req.Identity.X25519)
		if !ok || !en.Identity.Equal(req.Identity) || en.Flags&e2e.RegistryCanJoinWithoutOwner == 0 {
			return nil, 0, ErrDocuments
		}
		version = reg.Version
	case relaywire.DecideOnce:
		p, e := e2e.VerifyGuestPass(docs.Pass, a.cfg.Room, a.owner.Ed25519)
		if e != nil || !p.Guest.Equal(req.Identity) {
			return nil, 0, ErrDocuments
		}
		add(e2e.MarshalGuestPass(docs.Pass))
	}
	if docs.Registry != nil {
		add(e2e.MarshalDocRegistry(docs.Registry))
	}
	if docs.Rules != nil {
		add(e2e.MarshalDocRules(docs.Rules))
	}
	return msgs, version, err
}

// seal seals the messages and cuts them into datagram payloads.
func (p *apPeer) seal(msgs [][]byte) (frames [][]byte, err error) {
	for _, pt := range msgs {
		ct, err := p.ch.Seal(pt)
		if err != nil {
			return nil, err
		}
		p.msgNo++
		f, err := pairframe.Split(ct, p.msgNo)
		if err != nil {
			return nil, err
		}
		frames = append(frames, f...)
	}
	return frames, nil
}

// handOver sends msgs to the person until have says they hold what they need.
func (a *Approver) handOver(ctx context.Context, req Request, msgs [][]byte, have func(*apPeer) bool) error {
	deadline := time.NewTimer(a.cfg.ReceiptTimeout)
	defer deadline.Stop()
	next := time.NewTimer(0)
	defer next.Stop()
	// A message is sealed once for a channel and its datagrams are sent again as
	// they are: what arrived before is kept, so a long document gets through a
	// network that loses some of every try.
	var sealedOn *e2e.PairChannel
	var frames [][]byte
	for tries, send := 0, false; ; {
		a.mu.Lock()
		changed, m := a.changed, a.m
		p, uid, err := a.liveLocked(req)
		if err != nil {
			a.mu.Unlock()
			return err
		}
		var out [][]byte
		if p != nil {
			if have(p) {
				a.mu.Unlock()
				return nil
			}
			if send {
				send = false
				if sealedOn != p.ch {
					if frames, err = p.seal(msgs); err != nil {
						a.mu.Unlock()
						return err
					}
					sealedOn = p.ch
				}
				for _, f := range frames {
					out = append(out, proto.AppendPairC2S(nil, uid, f))
				}
			}
		}
		a.mu.Unlock()
		for _, pl := range out {
			_ = m.send(pl)
		}
		select {
		case <-next.C:
			send = true
			next.Reset(repeatAfter[min(tries, len(repeatAfter)-1)])
			tries++
		case <-changed:
		case <-deadline.C:
			return ErrNoReceipt
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
