// Package client implements a SquadVoice client session: connecting by
// invite or saved room, reconnecting, roster, status, and voice transport.
package client

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
	"squadvoice/internal/udpsock"
)

// State is the connection state shown to the user.
type State int

// States.
const (
	StateIdle State = iota
	StateConnecting
	StateWaiting // handshaken, waiting for the host's decision; SafetyCode is set
	StateConnected
	StateReconnecting
	StateEnded
)

func (s State) String() string {
	return [...]string{"idle", "connecting", "waiting", "connected", "reconnecting", "ended"}[s]
}

// Reason says why a session ended.
type Reason int

// Reasons.
const (
	ReasonNone Reason = iota
	ReasonLeft
	ReasonUnreachable // no answer: host offline, or invite expired/used/revoked, or no longer a member
	ReasonDenied
	ReasonKicked
	ReasonHostClosed
	ReasonFull
	ReasonLocked
	ReasonInvalidInvite
	// ReasonUpdateRequired: the host runs another protocol version.
	ReasonUpdateRequired
)

func (r Reason) String() string {
	return [...]string{"none", "left", "unreachable", "denied", "kicked", "host closed", "full", "locked", "invalid invite", "update required"}[r]
}

// Timings are protocol timers; tests shorten them.
type Timings struct {
	HandshakeTimeout    time.Duration // default 5s: no Response means unreachable
	HandshakeRetransmit time.Duration // default 250ms
	PingInterval        time.Duration // default 1s
	SilenceTimeout      time.Duration // default 5s: then reconnect
	BackoffStart        time.Duration // default 500ms, doubling
	BackoffMax          time.Duration // default 5s
	ReconnectGiveUp     time.Duration // default 2m of failed reconnects
}

func (t *Timings) fill() {
	def := func(p *time.Duration, v time.Duration) {
		if *p <= 0 {
			*p = v
		}
	}
	def(&t.HandshakeTimeout, 5*time.Second)
	def(&t.HandshakeRetransmit, 250*time.Millisecond)
	def(&t.PingInterval, time.Second)
	def(&t.SilenceTimeout, 5*time.Second)
	def(&t.BackoffStart, 500*time.Millisecond)
	def(&t.BackoffMax, 5*time.Second)
	def(&t.ReconnectGiveUp, 2*time.Minute)
}

// HostConfig makes a session the room authority: it is the member client of the
// hosting user, and it signs the member list. It is set only by the host's app.
type HostConfig struct {
	// Room is the room ID, chosen once by the host (8 random bytes).
	Room e2e.RoomID
	// Epochs hands out the epochs of member lists: strictly increasing, and kept
	// across restarts so no member's tracker ever sees an epoch go back.
	Epochs EpochSource
	// KeyOf returns the transport key of the user the forwarder admitted under
	// uid. A join request counts only if its device key is that key.
	KeyOf func(uid uint8) ([32]byte, bool)
	// Vet, if set, may refuse a device that has asked to join (for example one
	// whose signing key differs from the one saved for it).
	Vet func(id e2e.PublicIdentity, name string) bool
	// Docs, if set, returns the newest signed registry and rules the app keeps
	// (they are handed to the members, docs/02 2.15.4). It is polled and must
	// not block.
	Docs func() (registry, rules []byte)
	// RoomName, if set, returns the signed name of a room on a relay (nil:
	// none), which is handed to the members (docs/14, 14.14). It is polled and
	// must not block.
	RoomName func() []byte
	// RelayMove, if set, returns the signed RelayMove to hand to the members
	// that are in the room (nil: none; docs/02 2.15.8). It is polled.
	RelayMove func() []byte
	// PassEnded, if set, is called (no lock held) when a guest says on its own
	// channel that its pass ends (it leaves): the app ends the pass in the
	// registry it signs.
	PassEnded func(id e2e.PassID, device [32]byte)
	// Relay says the room lives on a private relay (ConnectRelayHost sets it).
	Relay bool
	// GuestName, if set, returns the name the owner approved for a person it
	// allowed once (a guest pass names it); the member list uses it.
	GuestName func(id e2e.PublicIdentity) (string, bool)
}

// EpochSource hands out member list epochs.
type EpochSource interface {
	// Next returns the next epoch, greater than every one returned before,
	// and has stored it durably when it returns.
	Next() (uint32, error)
}

// MemEpochs is an EpochSource that counts in memory (tests).
type MemEpochs struct {
	mu sync.Mutex
	n  uint32
}

// Next implements EpochSource.
func (e *MemEpochs) Next() (uint32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.n++
	return e.n, nil
}

// JoinInfo is a user who asked the host to join, as the host's authority knows
// it from the join request that arrived over the user's pairwise channel.
type JoinInfo struct {
	UID        uint8
	Identity   e2e.PublicIdentity
	Name       string
	SafetyCode string
	Since      time.Time
}

// Config configures a Session.
type Config struct {
	// Key is the transport key: the device identity, or a fresh key for the
	// hosting user.
	Key  proto.Keypair
	Name string
	// E2EKey is the X25519 key of the device in pairwise channels and the member
	// list (default: Key). Sign is its Ed25519 signing key (default: a new one,
	// which makes a throwaway identity; the app passes the device's).
	E2EKey *proto.Keypair
	Sign   ed25519.PrivateKey
	// Host, if set, makes this the room authority (see ConnectDirect).
	Host *HostConfig
	// Rooms, if set, receives the room after the first successful admission.
	Rooms *RoomStore
	// Label names the room in Rooms (default derived from the host key).
	Label   string
	Timings Timings
	// Bind4 is the local address of the IPv4 socket (default 0.0.0.0:0).
	Bind4 string
	// Network opens the sockets (nil: the real network).
	Network udpsock.Network
	// Stamper hands out the timestamps of Init messages: greater than every one
	// the device used before, also after a restart and when the clock went back
	// (docs/02 2.7). The app gives all of a device's sessions one Stamper that keeps
	// its value in a file; nil uses one that lives in this process.
	Stamper *proto.Stamper
	// OnVoice is called on the receive goroutine for each relayed voice
	// frame. opus is only valid during the call and must be copied if kept.
	// The callback must not block.
	OnVoice func(user uint8, seq uint16, flags byte, opus []byte)
	// OnChange is called (coalesced, from its own goroutine, never under a
	// lock) when state, roster, or stats change.
	OnChange func()
	// OnControl, if set, is called on the receive goroutine for the payloads a
	// private relay sends its owner (relaywire.IsRelayMsg: acknowledgements and
	// the relay's state). The payload aliases the datagram buffer and is only
	// valid during the call; it must not block. Send owner control messages with
	// SendControl.
	OnControl func(payload []byte)
	// Registry, Rules and GuestPass are the newest owner-signed documents a
	// member saved with the room; the session verifies them again and uses
	// them to know who is who while the owner is away. MoveVersion is the
	// version of the newest RelayMove the room accepted.
	Registry, Rules, GuestPass []byte
	MoveVersion                uint32
	// RoomName is the signed room name a member saved with the room.
	RoomName []byte
	// OnDocs is called (no lock held) when this member accepted a newer registry
	// or rules, with the newest of both; OnGuestPass when it got its own pass.
	OnDocs      func(registry, rules []byte)
	OnGuestPass func(signed []byte)
	// OnRelayMove is called (no lock held) when the owner's signed RelayMove
	// was verified and is newer than MoveVersion.
	OnRelayMove func(m *e2e.RelayMove, signed []byte)
	// AwayHold and GuestWindow are the timers of the room without its owner
	// (docs/02 2.15.5 and 2.15.6); tests shorten them.
	AwayHold, GuestWindow time.Duration
	// OnCaps is called on the receive goroutine whenever the server sends
	// its screen-sharing Caps (after every roster and when the user's
	// permission changes). It must not block.
	OnCaps func(proto.Caps)
	// OnVideo is called on the receive goroutine for each relayed video
	// fragment of a sharer. data is only valid during the call and must be
	// copied if kept. The callback must not block.
	OnVideo func(sharer uint8, h proto.VideoHeader, data []byte)
	// OnSharerFeedback is called on the receive goroutine with the server's
	// feedback for this client's own share. The Nacks slice is only valid
	// during the call. The callback must not block.
	OnSharerFeedback func(proto.SharerFeedback)
	// OnShareKeyframe is called (not on the receive goroutine, no lock held)
	// when this session's own share needs a keyframe for a reason of its key: a
	// new watcher got the key, or the key was replaced after a watcher left.
	OnShareKeyframe func()
	// OnRoomRekey is called (no lock held) after this session made a new room
	// sender key because the member list changed.
	OnRoomRekey func()
	// OnShareKeyIn is called when the share key of sharer arrived for the first
	// time in this watch: the picture can be decoded from the next keyframe.
	OnShareKeyIn func(sharer uint8)
	// OnShareAudio is called on the receive goroutine for each relayed frame of
	// share sound of a sharer. opus is only valid during the call and must be
	// copied if kept. The callback must not block.
	OnShareAudio func(sharer uint8, h proto.ShareAudioHeader, opus []byte)
	// OnMusicInfo, OnMusicMeta, OnMusicAudio and OnMusicNack are called on the
	// receive goroutine for the music player messages (see docs/09-music-player.md).
	// What they get aliases the datagram buffer and is only valid during the
	// call. They must not block.
	OnMusicInfo  func(proto.MusicInfo)
	OnMusicMeta  func(proto.MusicMeta)
	OnMusicAudio func(player uint8, h proto.MusicAudioHeader, opus []byte)
	OnMusicNack  func(proto.MusicNack)
	// DropIn, if set, is asked for every received video, share sound and music
	// packet before it is opened, and the packet is dropped when it returns true
	// (loss injection in tests: a packet lost on the network never reaches the
	// receiver's replay window, so a repair copy of it still opens).
	DropIn func() bool
	Logger *slog.Logger
	// Meter, if set, counts the bytes the session sends and receives on the
	// network (loopback excluded).
	Meter *udpsock.Meter
}

// Errors.
var (
	// ErrRoomNeedsInvite: a saved room that pins some, but not all, of the
	// host's keys cannot be used; the host has to send a new invite.
	ErrRoomNeedsInvite = errors.New("client: saved room is from an older version, a new invite is needed")
	ErrNotConnected    = errors.New("client: not connected")
	ErrStarted         = errors.New("client: already started")
	ErrTooLarge        = errors.New("client: opus frame too large")
)

type target struct {
	host   [32]byte // the forwarder's key
	cands  []netip.AddrPort
	secret *[32]byte
	save   bool
	// What the member pins about the room authority.
	hostID e2e.PublicIdentity
	room   e2e.RoomID
	direct bool
	// relay: the room lives on a private relay.
	relay bool
}

// Status is a consistent snapshot of the session.
type Status struct {
	State      State
	Reason     Reason // set when State is StateEnded
	SafetyCode string // set while waiting and after
	UserID     uint8
	Roster     []proto.RosterEntry
	// RTT is the smoothed round-trip time to the server.
	RTT time.Duration
	// UpLossPct is the loss of this client's uplink as the server measures
	// it, and DownLossPct the loss of its downlink as measured here, both
	// from the transport packet counters over about 15 s. -1: not known
	// (too little traffic, not connected, or an older server).
	UpLossPct, DownLossPct int
	// UpJitterMs is the interarrival jitter of this client's voice at the
	// server (0 if unknown).
	UpJitterMs int
	// RelayRoom: the room lives on a private relay. OwnerAway: the owner is not
	// here and the members run the room themselves (docs/02 2.15).
	RelayRoom, OwnerAway bool
	// RoomName is the owner's name of a room on a relay as this session holds it
	// (empty: none). It is never logged.
	RoomName string
	// HostRestarting: the host said it restarts for an update and the session
	// waits for it (up to 3 minutes) instead of giving up.
	HostRestarting bool
}

// Session is one connection to a host. Create with New, start with one of
// the Connect methods, end with Close.
type Session struct {
	cfg Config
	log *slog.Logger
	t0  time.Time

	startOnce sync.Once
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	change    chan struct{}
	pingNow   chan struct{}
	closeOnce sync.Once
	runDone   chan struct{}

	tgt target

	mp atomic.Pointer[member] // the end-to-end layer, set when the session starts
	// fwdAdmitted: the forwarder said this link is admitted (guarded by mu).
	fwdAdmitted bool
	// fwdRoster is the forwarder's last roster (routing data, no names).
	fwdRoster []proto.RosterEntry
	// leaveReason is the Bye reason sent when the session closes.
	leaveReason atomic.Uint32

	mu          sync.Mutex
	state       State
	reason      Reason
	uid         uint8
	rosterRev   uint32
	haveRoster  bool
	admittedOne bool            // reconnect in member mode from now on
	cookies     proto.CookieJar // what hosts gave this session for mac2 (docs/02 2.5.3)

	// restartUntil is when the wait for a restarting host ends (unix nanos; 0 none).
	restartUntil atomic.Int64

	connected atomic.Bool
	muted     atomic.Bool
	deaf      atomic.Bool
	rttMs     atomic.Int64
	link      atomic.Pointer[link]
	upLoss    atomic.Int32 // server's uplink loss report, plus one; 0 = unknown
	upJitter  atomic.Int32

	caps        atomic.Pointer[proto.Caps] // nil until the server sent Caps
	videoUp     atomic.Uint64              // video datagram bytes sent, with IP and UDP headers
	videoDown   atomic.Uint64              // video datagram bytes received, likewise
	musicUp     atomic.Uint64              // music datagram bytes sent, likewise
	musicDown   atomic.Uint64              // music datagram bytes received, likewise
	musicListen atomic.Bool                // the PingMusic bit
}

// New creates an idle Session.
func New(cfg Config) *Session {
	cfg.Timings.fill()
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.Bind4 == "" {
		cfg.Bind4 = "0.0.0.0:0"
	}
	cfg.Name = proto.SanitizeName(cfg.Name)
	if cfg.E2EKey == nil {
		k := cfg.Key
		cfg.E2EKey = &k
	}
	if len(cfg.Sign) != ed25519.PrivateKeySize {
		_, cfg.Sign, _ = ed25519.GenerateKey(rand.Reader)
	}
	s := &Session{cfg: cfg, log: cfg.Logger, t0: time.Now(),
		change: make(chan struct{}, 1), pingNow: make(chan struct{}, 1), runDone: make(chan struct{})}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s
}

// ConnectInvite connects using an invite code. It returns immediately; watch
// State or OnChange.
func (s *Session) ConnectInvite(code string) error {
	inv, err := invite.Decode(code)
	if err != nil {
		return err
	}
	secret := inv.Secret
	// A person who has this room saved (and joins it again with an invite) starts
	// with what it held: the owner's newest documents, its pass and the newest move
	// it accepted. Starting with nothing would let an older registry in again, and
	// the documents saved afterwards would be older than the ones that were there.
	if s.cfg.Rooms != nil {
		if r, ok := s.cfg.Rooms.Get(inv.HostKey); ok && r.Pinned() && r.Relay == (inv.Mode == invite.ModeRelay) &&
			r.HostSign == inv.HostSign && r.HostDevice == inv.HostDevice && r.RoomID == e2e.RoomID(inv.Room) {
			if r.Relay {
				s.cfg.Registry, s.cfg.Rules, s.cfg.GuestPass = r.Registry, r.Rules, r.Pass
				s.cfg.RoomName = r.NameDoc
			}
			s.cfg.MoveVersion = max(s.cfg.MoveVersion, r.MoveVersion)
		}
	}
	return s.start(target{
		host: inv.HostKey, cands: inv.Candidates, secret: &secret, save: true,
		hostID: e2e.PublicIdentity{X25519: inv.HostDevice, Ed25519: append(ed25519.PublicKey(nil), inv.HostSign[:]...)},
		room:   e2e.RoomID(inv.Room), relay: inv.Mode == invite.ModeRelay,
	})
}

// ConnectRoom connects to a saved room as a remembered member.
func (s *Session) ConnectRoom(r Room) error {
	if len(r.Candidates) == 0 {
		return errors.New("client: room has no addresses")
	}
	if !r.Pinned() {
		if r.HostSign != ([32]byte{}) || r.HostDevice != ([32]byte{}) || r.HostKey == ([32]byte{}) {
			return ErrRoomNeedsInvite
		}
		// A room saved by protocol v1 pins the host's device key only (the key
		// the forwarder uses, which is the device key). The host's signing key
		// and the room ID are learned from the host over that key's channel
		// (docs/11 section 11.7.2) and saved when the join succeeded.
		return s.start(target{
			host: r.HostKey, cands: r.Candidates, save: true,
			hostID: e2e.PublicIdentity{X25519: r.HostKey},
		})
	}
	if r.Relay {
		s.cfg.Registry, s.cfg.Rules, s.cfg.GuestPass, s.cfg.MoveVersion = r.Registry, r.Rules, r.Pass, r.MoveVersion
		s.cfg.RoomName = r.NameDoc
	}
	s.cfg.MoveVersion = max(s.cfg.MoveVersion, r.MoveVersion)
	return s.start(target{
		host: r.HostKey, cands: r.Candidates, save: true,
		hostID: e2e.PublicIdentity{X25519: r.HostDevice, Ed25519: append(ed25519.PublicKey(nil), r.HostSign[:]...)},
		room:   r.RoomID, relay: r.Relay,
	})
}

// ConnectRelayHost connects the owner's member client to its private relay: the
// relay's key and addresses come from the saved relay, the transport key is the
// device's (the relay knows the owner by it). The owner's app drives the relay
// itself with SendControl and OnControl.
func (s *Session) ConnectRelayHost(relayKey [32]byte, cands []netip.AddrPort) error {
	if s.cfg.Host == nil || s.cfg.Host.Epochs == nil || s.cfg.Host.KeyOf == nil {
		return errors.New("client: ConnectRelayHost needs Config.Host")
	}
	if len(cands) > 0 && cands[0].Addr().IsLoopback() {
		s.cfg.Bind4 = "127.0.0.1:0"
	}
	s.cfg.Host.Relay = true
	return s.start(target{host: relayKey, cands: cands, direct: true, relay: true, room: s.cfg.Host.Room})
}

// ConnectDirect connects the hosting user's client to its own server.
func (s *Session) ConnectDirect(hostKey [32]byte, addr netip.AddrPort) error {
	if s.cfg.Host == nil || s.cfg.Host.Epochs == nil || s.cfg.Host.KeyOf == nil {
		return errors.New("client: ConnectDirect needs Config.Host")
	}
	if addr.Addr().IsLoopback() {
		s.cfg.Bind4 = "127.0.0.1:0"
	}
	return s.start(target{host: hostKey, cands: []netip.AddrPort{addr}, direct: true, room: s.cfg.Host.Room})
}

func (s *Session) start(t target) error {
	started := false
	s.startOnce.Do(func() {
		started = true
		if len(t.cands) > invite.MaxCandidates {
			t.cands = t.cands[:invite.MaxCandidates]
		}
		s.tgt = t
		s.state = StateConnecting
		host := t.hostID
		if t.direct {
			host = e2e.PublicIdentity{X25519: s.cfg.E2EKey.Public, Ed25519: append(ed25519.PublicKey(nil), s.cfg.Sign.Public().(ed25519.PublicKey)...)}
		}
		m := newMember(s, *s.cfg.E2EKey, s.cfg.Sign, t.room, host, t.direct)
		s.mp.Store(m)
		s.wg.Add(3)
		go func() { defer s.wg.Done(); m.run(s.ctx.Done()) }()
		go func() { defer s.wg.Done(); defer close(s.runDone); s.run() }()
		go func() { defer s.wg.Done(); s.notifier() }()
	})
	if !started {
		return ErrStarted
	}
	s.notify()
	return nil
}

// CloseWithoutBye ends the session without telling the host, as if the program
// had crashed or the network had gone: an "allow once" admission then stays for
// the reconnect window.
func (s *Session) CloseWithoutBye() {
	s.leaveReason.Store(noBye)
	s.Close()
}

// noBye is the leaveReason that sends no Bye.
const noBye = 0xFF

// CloseForUpdate is Close for a leave that the app will follow with a restart of
// itself and a return to the same room: the Bye tells the host so, which keeps a
// person admitted "allow once" admitted for the reconnect window.
func (s *Session) CloseForUpdate() {
	s.leaveReason.Store(proto.ByeRestart)
	s.Close()
}

// Close leaves the room (sending Bye) and releases all resources. It is safe
// to call more than once and from any goroutine except OnChange/OnVoice.
func (s *Session) Close() {
	s.closeOnce.Do(func() {
		s.cancel()
		s.wg.Wait()
		s.mu.Lock()
		if s.state != StateEnded {
			s.state, s.reason = StateEnded, ReasonLeft
		}
		s.mu.Unlock()
		s.connected.Store(false)
	})
}

func (s *Session) notify() {
	select {
	case s.change <- struct{}{}:
	default:
	}
}

func (s *Session) notifier() {
	for {
		select {
		case <-s.runDone:
			// Deliver a final notification for the Ended state.
			if f := s.cfg.OnChange; f != nil {
				f()
			}
			return
		case <-s.change:
			if f := s.cfg.OnChange; f != nil {
				f()
			}
		}
	}
}

// Status returns a snapshot.
func (s *Session) Status() Status {
	names, code := s.rosterNames()
	owners := s.rosterOwners()
	away := s.Away()
	_, roomName := s.roomName()
	s.mu.Lock()
	defer s.mu.Unlock()
	return Status{
		State: s.state, Reason: s.reason, SafetyCode: code, UserID: s.uid,
		Roster:    s.displayRosterLocked(names, owners),
		RTT:       time.Duration(s.rttMs.Load()) * time.Millisecond,
		UpLossPct: int(s.upLoss.Load()) - 1, DownLossPct: s.downLoss(), UpJitterMs: int(s.upJitter.Load()), HostRestarting: s.hostRestarting() && s.state != StateConnected,
		RelayRoom: s.tgt.relay, OwnerAway: away, RoomName: roomName,
	}
}

// downLoss is the downlink loss measured from the transport counters, or -1.
func (s *Session) downLoss() int {
	if l := s.link.Load(); l != nil {
		if ps := l.ps.Load(); ps != nil {
			if pct, ok := ps.RecvLoss(time.Now()); ok {
				return pct
			}
		}
	}
	return -1
}

// State returns the current state.
func (s *Session) State() State { s.mu.Lock(); defer s.mu.Unlock(); return s.state }

// Roster returns the latest roster.
// Joins lists the users who asked the host to join and are not in the signed
// member list yet, with the name and device each asked with. Only the host's
// session has any.
func (s *Session) Joins() []JoinInfo {
	m := s.mp.Load()
	if m == nil || !m.isHost {
		return nil
	}
	var out []JoinInfo
	for _, j := range m.joinInfos(time.Now()) {
		if !m.inList(j.UID, j.Identity) {
			out = append(out, j)
		}
	}
	return out
}

func (s *Session) Roster() []proto.RosterEntry {
	names, _ := s.rosterNames()
	owners := s.rosterOwners()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.displayRosterLocked(names, owners)
}

// rosterNames returns the names of the host-signed member list and the safety
// code. It takes the e2e lock, so s.mu must not be held.
func (s *Session) rosterNames() (map[uint8]string, string) {
	m := s.mp.Load()
	if m == nil {
		return nil, ""
	}
	code := ""
	if !m.isHost {
		code = m.safetyCode()
	}
	return m.names(), code
}

// rosterOwners returns the user IDs the host-signed list marks as the owner. It
// takes the e2e lock, so s.mu must not be held.
func (s *Session) rosterOwners() map[uint8]bool {
	m := s.mp.Load()
	if m == nil {
		return nil
	}
	return m.ownerUIDs()
}

// displayRosterLocked is the forwarder's roster (routing data) with the names of
// the host-signed list: a user the list does not hold is not shown. Who is the
// owner is the list's word too, not the forwarder's flag: a forwarder that
// flags another member as the host changes nothing that is shown.
func (s *Session) displayRosterLocked(names map[uint8]string, owners map[uint8]bool) []proto.RosterEntry {
	out := make([]proto.RosterEntry, 0, len(s.fwdRoster))
	for _, u := range s.fwdRoster {
		if n, ok := names[u.ID]; ok {
			u.Name = n
			u.Flags &^= proto.FlagHost
			if owners[u.ID] {
				u.Flags |= proto.FlagHost
			}
			out = append(out, u)
		}
	}
	return out
}

// SafetyCode returns the code to compare with the host (empty before the
// handshake completes).
func (s *Session) SafetyCode() string { _, code := s.rosterNames(); return code }

// RTT returns the smoothed round-trip time.
func (s *Session) RTT() time.Duration { return time.Duration(s.rttMs.Load()) * time.Millisecond }

// DownLoss returns the loss of this client's downlink in percent, measured
// from the transport counters over about 15 s. ok is false while there is too
// little traffic to say.
func (s *Session) DownLoss() (pct int, ok bool) {
	pct = s.downLoss()
	return max(pct, 0), pct >= 0
}

// UpLoss returns the loss of this client's uplink as measured by the server
// (ok is false if the server did not say, e.g. an older server).
func (s *Session) UpLoss() (pct int, ok bool) {
	v := int(s.upLoss.Load()) - 1
	return max(v, 0), v >= 0
}

// SetState announces mute and deafen state to the server immediately.
func (s *Session) SetState(muted, deafened bool) {
	changed := s.muted.Swap(muted) != muted
	changed = s.deaf.Swap(deafened) != deafened || changed
	if changed {
		select {
		case s.pingNow <- struct{}{}:
		default:
		}
	}
}

// SendControl sends one owner control payload (relaywire) to a private relay on
// this session. It fails unless the session is connected.
func (s *Session) SendControl(payload []byte) error {
	if !s.connected.Load() {
		return ErrNotConnected
	}
	l := s.link.Load()
	if l == nil {
		return ErrNotConnected
	}
	return l.sendPayload(payload)
}

// SendVoice sends one Opus frame. seq must count only frames actually sent.
// It is a no-op error unless the session is admitted and connected.
func (s *Session) SendVoice(seq uint16, flags byte, opus []byte) error {
	if !s.connected.Load() {
		return ErrNotConnected
	}
	if len(opus) == 0 || len(opus) > proto.MaxOpus {
		return ErrTooLarge
	}
	l, m := s.link.Load(), s.mp.Load()
	if l == nil || m == nil {
		return ErrNotConnected
	}
	epoch, sealed, err := m.sealRoom(e2e.StreamVoice, func(ep uint32) []byte { return aadVoice(ep, seq, flags) }, opus)
	if err != nil {
		return err
	}
	return l.sendVoice(proto.Voice{Epoch: epoch, Seq: seq, Flags: flags, Sealed: sealed})
}

func (s *Session) setState(st State, r Reason) {
	s.mu.Lock()
	if s.state == StateEnded {
		s.mu.Unlock()
		return
	}
	changed := s.state != st || s.reason != r
	s.state, s.reason = st, r
	s.connected.Store(st == StateConnected)
	s.mu.Unlock()
	if changed {
		s.notify()
	}
}

func (s *Session) nowMs() uint64 { return uint64(time.Since(s.t0).Milliseconds()) }

// hostRestarting reports whether the host announced a restart that has not
// run out yet.
func (s *Session) hostRestarting() bool {
	u := s.restartUntil.Load()
	return u != 0 && time.Now().UnixNano() < u
}
