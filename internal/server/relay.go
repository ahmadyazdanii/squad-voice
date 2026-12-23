package server

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"squadvoice/internal/invite"
	"squadvoice/internal/relaywire"
	"squadvoice/internal/udpsock"
)

// Relay mode turns the forwarder into the room of a private relay (docs/12). The
// forwarding core is the same; what changes is who decides. Everything the
// host's app does in local mode through in-process calls arrives as owner
// control messages (internal/relaywire) over the owner's authenticated
// transport session, and who may join is decided from owner-signed documents the
// relay verified and keeps: the registry of remembered members, the rules, and
// guest passes. The relay never holds a content key and never sees a name.

// Relay limits.
const (
	// DefaultMaxInvites is the most invites a relay keeps.
	DefaultMaxInvites = 32
	// MaxGuestPasses is the most guest passes active at once.
	MaxGuestPasses = 64
	// maxEndedPasses is how many ended pass IDs are remembered (as e2e.MaxEndedPasses).
	maxEndedPasses = 1024
	// maxRelayXfers bounds the documents being received at once.
	maxRelayXfers = 2
	// ctlRememberSeqs is how many answered sequence numbers the owner session
	// remembers, to answer a retransmission without doing the work twice.
	ctlRememberSeqs = 128
)

// OwnerRecord is the owner a relay stored at claim time.
type OwnerRecord struct {
	X25519  [32]byte
	Ed25519 [32]byte
	Room    [8]byte
	Claimed time.Time
}

// ClaimRecord is a pending claim code as the relay keeps it: the derived
// handshake PSK and the hash of the claim proof, never the code.
type ClaimRecord struct {
	PSK       [32]byte
	ProofHash [32]byte
	Created   time.Time
	Expires   time.Time
	// Reset: written by `reset-owner`; a running relay that sees it forgets its
	// owner.
	Reset bool
}

// PassState is what the relay keeps of guest passes: the signed active passes
// and the IDs of the ended ones.
type PassState struct {
	Active [][]byte
	Ended  [][8]byte
}

// RelayStore persists a relay's state. Every method writes atomically. The
// server calls it without holding Server.mu, one write at a time.
type RelayStore interface {
	SaveOwner(OwnerRecord) error
	// SaveClaim stores the pending claim, or removes it (nil).
	SaveClaim(*ClaimRecord) error
	SaveRegistry([]byte) error
	SaveRules([]byte) error
	SaveInvites([]invite.Secret) error
	SavePasses(PassState) error
	// ClearOwnerState removes everything that belongs to an owner (owner,
	// registry, rules, invites, passes) but not a pending claim.
	ClearOwnerState() error
}

// RelayConfig makes a Server a relay's room. Config.Identity is the relay key.
// State loaded from disk is verified by Start, which fails (and so the relay
// refuses to run) when any of it is inconsistent: the relay must never fall
// back to an empty state that could hand its ownership to someone else.
type RelayConfig struct {
	Store RelayStore
	// Crypto verifies the owner's signed documents (required).
	Crypto RelayCrypto
	// Owner is nil on a relay that has not been claimed.
	Owner *OwnerRecord
	// Claim is the pending claim code (ignored while Owner is set).
	Claim *ClaimRecord
	// Registry and Rules are the newest signed documents (nil: none yet).
	Registry, Rules []byte
	Invites         []invite.Secret
	Passes          PassState

	// MaxMembers caps the room (default and highest: MaxUsers). One place stays
	// free for the owner while the owner is away.
	MaxMembers int
	// MaxInvites caps registered invites (default DefaultMaxInvites).
	MaxInvites int
	// EgressBps caps the total bytes per second the relay sends (0: no cap).
	EgressBps int64
	// Version is shown to the owner and in the logs.
	Version string
	// LogIPs adds the source address to the connection log lines.
	LogIPs bool

	// The rest is for a relay that serves several rooms from one socket: what the
	// rooms have in common. All are optional; a room alone on its socket needs none.

	// SessionIDs hands out session IDs, so that an ID names one room.
	SessionIDs SessionIDs
	// Work is asked before the handshake work of an Init the room's own limits let
	// through: the bound on the work of all rooms together (WorkBound).
	Work func(proven bool, now time.Time) bool
	// Egress is the send cap of all rooms together; EgressBps is then not used.
	Egress *Egress
	// Manage, set on the first room only, lets the owner manage rooms over a
	// manage session. Without it such a session is not answered.
	Manage RoomManager
}

// SessionIDs keeps the session IDs of several rooms apart. Its methods are called
// with the room's state locked, so they must not block.
type SessionIDs interface {
	// Claim takes an ID for this room, or reports false when another room has it.
	Claim(id uint32) bool
	// Release gives an ID back.
	Release(id uint32)
}

type passEntry struct {
	id     [8]byte
	issue  uint32
	signed []byte
}

// relayState is the relay-only part of a Server. Fields marked "s.mu" are
// guarded by Server.mu.
type relayState struct {
	cfg     RelayConfig
	store   RelayStore
	started time.Time

	// ctlQ holds the owner messages and claims for relayWorker, flushQ asks it
	// to write what changed.
	ctlQ   chan ctlMsg
	flushQ chan struct{}
	// writes is held by whoever writes the state or changes the owner: the
	// worker (for one message or flush) and a reset. They do disk I/O before
	// they commit to memory, so no reader or forwarder may ever take it. It is a
	// channel so that a waiting reset is the next to get it.
	writes chan struct{}

	// manageQ holds the requests of the manage session for manageWorker.
	manageQ chan ctlMsg

	dirty     atomic.Bool // the owner's view changed: send the state soon
	invDirty  atomic.Bool
	passDirty atomic.Bool

	// s.mu:
	manage *sess // the confirmed manage session (nil: none)
	// The waiting list as it was last made (its revision and contents), and what
	// the manage session toldTo was last sent (relay_approve.go).
	waitRev   uint32
	waitFlags byte
	waitLast  []relaywire.WaitingEntry
	toldTo    *sess
	toldRev   uint32
	toldSome  bool
	// manageStamps are the newest Init timestamps of manage sessions per owner
	// key. They outlive a reset, so an owner who claims again cannot be replayed.
	manageStamps map[[32]byte]uint64
	owner        *OwnerRecord
	claim        *ClaimRecord
	docs         OwnerDocs
	regVersion   uint32
	rulesVersion uint32
	regSigned    []byte
	rulesSigned  []byte
	regFlags     map[[32]byte]uint16
	passes       map[[32]byte]*passEntry
	// minPass: guest passes with a lower issue number are dead for good (from the
	// newest registry).
	minPass   uint32
	ended     map[[8]byte]struct{}
	endedList [][8]byte
	// provisional: people the owner allowed (and remembered) whose registry may
	// not have arrived yet; admitLocked turns them into an admission for the run.
	provisional map[[32]byte]struct{}

	// maintenance goroutine only:
	lastHere  bool
	lastCount int
	lastState time.Time
	lastLog   time.Time
}

// ErrBadRelayState is returned by Start for state that fails verification.
var ErrBadRelayState = errors.New("server: relay state is inconsistent")

func (s *Server) hostKeyV() [32]byte {
	if p := s.hostKeyP.Load(); p != nil {
		return *p
	}
	return [32]byte{}
}

func (s *Server) setHostKey(k [32]byte) { s.hostKeyP.Store(&k) }

// ownerHereLocked reports whether the owner (relay mode) or the hosting user
// is connected and admitted. s.mu must be held.
func (s *Server) ownerHereLocked() bool {
	hk := s.hostKeyV()
	if hk == ([32]byte{}) {
		return false
	}
	h := s.byKey[hk]
	return h != nil && h.confirmed.Load() && h.state.Load() == stAdmitted
}

// capLocked is how many users the room holds now. A relay keeps one place for
// its owner while the owner is away. s.mu must be held.
func (s *Server) capLocked() int {
	if s.rel != nil && !s.ownerHereLocked() {
		return max(s.maxUsers-1, 1)
	}
	return s.maxUsers
}

// dropAdmissionLocked ends a person's "allow once" admission; in relay mode it
// also ends their guest pass for good. s.mu must be held.
func (s *Server) dropAdmissionLocked(key [32]byte) {
	delete(s.admittedRun, key)
	if s.rel != nil {
		s.rel.endPassLocked(key)
	}
}

func newRelayState(s *Server, cfg *RelayConfig) (*relayState, error) {
	if cfg.Store == nil || cfg.Crypto == nil {
		return nil, errInvalidCfg
	}
	rel := &relayState{cfg: *cfg, store: cfg.Store, started: time.Now(),
		regFlags: map[[32]byte]uint16{}, passes: map[[32]byte]*passEntry{}, ended: map[[8]byte]struct{}{},
		provisional: map[[32]byte]struct{}{},
		manageQ:     make(chan ctlMsg, manageQueueLen), manageStamps: map[[32]byte]uint64{},
		ctlQ: make(chan ctlMsg, ctlQueueLen), flushQ: make(chan struct{}, 1), writes: make(chan struct{}, 1)}
	if rel.cfg.MaxMembers == 0 {
		rel.cfg.MaxMembers = MaxUsers
	}
	if rel.cfg.MaxMembers < 2 || rel.cfg.MaxMembers > MaxUsers {
		return nil, fmt.Errorf("%w: max members must be 2 to %d", errInvalidCfg, MaxUsers)
	}
	if rel.cfg.MaxInvites <= 0 || rel.cfg.MaxInvites > invite.MaxActive {
		rel.cfg.MaxInvites = DefaultMaxInvites
	}
	s.maxUsers = rel.cfg.MaxMembers
	if cfg.Owner == nil {
		if cfg.Registry != nil || cfg.Rules != nil || len(cfg.Invites) > 0 || len(cfg.Passes.Active) > 0 {
			return nil, fmt.Errorf("%w: state without an owner", ErrBadRelayState)
		}
		if cfg.Claim != nil {
			c := *cfg.Claim
			rel.claim = &c
		}
		return rel, nil
	}
	o := *cfg.Owner
	if o.X25519 == ([32]byte{}) || o.Ed25519 == ([32]byte{}) || o.Room == ([8]byte{}) {
		return nil, fmt.Errorf("%w: bad owner", ErrBadRelayState)
	}
	rel.owner = &o
	docs, err := cfg.Crypto.NewDocs(o, cfg.Registry, cfg.Rules)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadRelayState, err)
	}
	rel.docs = docs
	rel.regSigned, rel.rulesSigned = append([]byte(nil), cfg.Registry...), append([]byte(nil), cfg.Rules...)
	if reg, ok := docs.CurrentRegistry(); ok {
		rel.applyRegistryLocked(reg)
	}
	if r, ok := docs.CurrentRules(); ok {
		rel.rulesVersion = r.Version
		s.sh.policy, s.mh.policy = SharePolicy(r.Share), MusicPolicy(r.Music)
		s.sh.limit = int(r.VideoLimitKbps)
		s.vp.limitBps.Store(int64(s.sh.limit) * 125)
		s.locked = r.Locked
	}
	for _, id := range cfg.Passes.Ended {
		rel.markEndedLocked(id)
	}
	if len(cfg.Passes.Active) > MaxGuestPasses {
		return nil, fmt.Errorf("%w: too many guest passes", ErrBadRelayState)
	}
	now := time.Now()
	for _, b := range cfg.Passes.Active {
		p, err := docs.VerifyPass(b)
		if err != nil {
			return nil, fmt.Errorf("%w: guest pass: %v", ErrBadRelayState, err)
		}
		if _, ended := rel.ended[p.ID]; ended || p.Issue < rel.minPass {
			continue
		}
		rel.passes[p.GuestX25519] = &passEntry{id: p.ID, issue: p.Issue, signed: append([]byte(nil), b...)}
		// The guest was admitted before the restart: it has the reconnect window
		// to come back, as after a lost connection.
		s.admittedRun[p.GuestX25519] = struct{}{}
		s.departed[p.GuestX25519] = now
	}
	if err := s.invites.RestoreSecrets(cfg.Invites, rel.cfg.MaxInvites); err != nil {
		return nil, fmt.Errorf("%w: invites: %v", ErrBadRelayState, err)
	}
	s.setHostKey(o.X25519)
	return rel, nil
}

func (r *relayState) lockWrites()   { r.writes <- struct{}{} }
func (r *relayState) unlockWrites() { <-r.writes }

// applyRegistryLocked takes a verified registry as the current one.
func (r *relayState) applyRegistryLocked(reg RegistryInfo) {
	r.regVersion = reg.Version
	r.minPass = max(r.minPass, reg.MinPass)
	r.regFlags = make(map[[32]byte]uint16, len(reg.Entries))
	for _, e := range reg.Entries {
		r.regFlags[e.X25519] = e.Flags
	}
}

func (r *relayState) markEndedLocked(id [8]byte) {
	if _, ok := r.ended[id]; ok {
		return
	}
	r.ended[id] = struct{}{}
	r.endedList = append(r.endedList, id)
	if len(r.endedList) > maxEndedPasses {
		delete(r.ended, r.endedList[0])
		r.endedList = r.endedList[1:]
	}
}

// keepsAdmissionLocked reports whether admitting key now counts as an admission
// for the run (a guest pass, or an allow whose registry is still on its way).
func (r *relayState) keepsAdmissionLocked(key [32]byte) bool {
	if r.passes[key] != nil {
		return true
	}
	_, ok := r.provisional[key]
	delete(r.provisional, key)
	if ok && r.inRegistryLocked(key) {
		// The registry already holds them (the owner pushes it before it decides):
		// the registry alone admits them, so removing them from it ends their right.
		return false
	}
	return ok
}

// endPassLocked ends the guest pass held by key, if any. s.mu must be held.
func (r *relayState) endPassLocked(key [32]byte) {
	delete(r.provisional, key)
	p := r.passes[key]
	if p == nil {
		return
	}
	delete(r.passes, key)
	r.markEndedLocked(p.id)
	r.passDirty.Store(true)
}

func (r *relayState) registryAllowsLocked(key [32]byte, ownerHere bool) bool {
	f, ok := r.regFlags[key]
	return ok && (ownerHere || f&RegistryFlagJoinWithoutOwner != 0)
}

func (r *relayState) inRegistryLocked(key [32]byte) bool {
	_, ok := r.regFlags[key]
	return ok
}

// claimCheckLocked reports whether proof opens the pending claim, and returns
// the PSK to answer with and the tag that ties the session to this claim.
func (r *relayState) claimCheckLocked(proof [32]byte, now time.Time) (psk, tag [32]byte, ok bool) {
	c := r.claim
	if r.owner != nil || c == nil || !now.Before(c.Expires) || !relaywire.CheckProof(proof, c.ProofHash) {
		return psk, tag, false
	}
	return c.PSK, c.ProofHash, true
}

// ------------------------------------------------------------- accessors

// RelayInfo is a snapshot of a relay for the program that runs it.
type RelayInfo struct {
	OwnerSet        bool
	OwnerHere       bool
	ClaimPending    bool
	ClaimExpires    time.Time
	Members         int // users in the room, the owner included
	Waiting         int
	Invites         int
	Passes          int
	RegistryVersion uint32
	RulesVersion    uint32
	Locked          bool
	MaxMembers      int
}

// RelayInfo reports the relay's state. It holds no secret.
func (s *Server) RelayInfo() RelayInfo {
	if s.rel == nil {
		return RelayInfo{}
	}
	rel := s.rel
	s.mu.RLock()
	info := RelayInfo{
		OwnerSet: rel.owner != nil, OwnerHere: s.ownerHereLocked(),
		Members: len(*s.room.Load()), Waiting: len(s.pending), Passes: len(rel.passes),
		Locked: s.locked, MaxMembers: s.maxUsers,
	}
	if rel.claim != nil {
		info.ClaimPending, info.ClaimExpires = rel.owner == nil && time.Now().Before(rel.claim.Expires), rel.claim.Expires
	}
	info.RegistryVersion, info.RulesVersion = rel.regVersion, rel.rulesVersion
	s.mu.RUnlock()
	info.Invites = len(s.invites.List())
	return info
}

// RelayOwner returns the owner identity the relay stored (ok false: unclaimed).
func (s *Server) RelayOwner() (o OwnerRecord, ok bool) {
	if s.rel == nil {
		return o, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.rel.owner == nil {
		return o, false
	}
	return *s.rel.owner, true
}

// ownerKeyIs reports, in constant time, whether key is the owner's.
func (s *Server) ownerKeyIs(key [32]byte) bool {
	hk := s.hostKeyV()
	return hk != ([32]byte{}) && subtle.ConstantTimeCompare(key[:], hk[:]) == 1
}

func (s *Server) relayMeter() *udpsock.Meter { return s.meter }
