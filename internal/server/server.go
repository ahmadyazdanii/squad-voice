package server

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/invite"
	"squadvoice/internal/members"
	"squadvoice/internal/nat"
	"squadvoice/internal/proto"
	"squadvoice/internal/udpsock"
)

// Errors returned by the management API.
var (
	ErrNotFound     = errors.New("server: no such user or request")
	ErrRoomFull     = errors.New("server: room is full")
	ErrIsHost       = errors.New("server: cannot do that to the host")
	ErrNotPersisted = errors.New("server: the saved member list could not be updated")
	ErrStopped      = errors.New("server: stopped")
	ErrNoAddress    = errors.New("server: no reachable address known yet")
	errInvalidCfg   = errors.New("server: invalid configuration")
)

type endpoint struct {
	addr netip.AddrPort
	conn udpsock.PacketConn
}

const (
	stUnconfirmed uint32 = iota
	stWaiting
	stAdmitted
	stRejected
	stClosed
	// stClaim: a relay session that proved the claim code and has not yet
	// claimed the relay (it is not in the room and gets nothing but the claim
	// answer).
	stClaim
	// stManage: a relay's manage session (relay_manage.go). It is not in the room.
	stManage
)

// sess is one handshaken client. Fields without a comment are immutable after
// creation; atomics are read lock-free on the voice path; the rest are
// guarded by Server.mu.
type sess struct {
	id   uint32
	uid  uint8
	key  [32]byte
	ps   *proto.Session
	init initKey // the Init without its mac2: a retransmit with a cookie is the same Init
	resp []byte

	mode     uint8
	inviteID [8]byte
	reserved bool // holds an invite reservation (guarded by Server.mu)
	approved bool // admitted without waiting (member, host, or admitted this run)
	reject   byte // non-zero: Status code to deliver, then close

	// Relay mode: claimTag is the stored hash of the claim proof a claim session
	// presented; oc is the owner session's control state; waitPair counts the
	// pairwise datagrams a waiting person sent (waitPairBytes their size).
	claimTag      [32]byte
	oc            atomic.Pointer[ownerCtl]
	waitPair      atomic.Uint32
	waitPairBytes atomic.Uint32

	created   int64 // unix nanos
	loc       atomic.Pointer[endpoint]
	state     atomic.Uint32
	confirmed atomic.Bool
	lastRecv  atomic.Int64
	muted     atomic.Bool
	deaf      atomic.Bool
	srvMuted  atomic.Bool
	rttMs     atomic.Uint32
	// downLoss is the downlink loss the client measured from its transport
	// counters, plus one; zero means the client did not say (a v1.0.0
	// client, whose loss figure is not about its own link).
	downLoss atomic.Uint32
	upJit    jitterEst
	vl       voiceLimiter
	cl       voiceLimiter // authenticated control packets (not voice, video, feedback)
	vidl     voiceLimiter // video fragments from a sharer
	audl     voiceLimiter // share sound packets from a sharer
	fbl      voiceLimiter // ViewerFeedback
	musl     voiceLimiter // music frames from the player
	mml      voiceLimiter // track text from the player
	mal      voiceLimiter // album art chunks from the player
	msl      voiceLimiter // MusicState messages (stop and refresh of the stream)
	pairl    voiceLimiter // pairwise messages between members
	ctll     voiceLimiter // owner control messages (relay mode)
	claiml   voiceLimiter // claim messages (relay mode); apart from ctll, which has a larger burst
	apprl    voiceLimiter // approval messages of a manage session
	mnl      voiceLimiter // MusicNack messages from a listener
	mrl      voiceLimiter // music frames repaired for a listener
	nackl    voiceLimiter // video retransmissions served to this viewer
	rml      voiceLimiter // roaming notices (roam.go)

	// Screen sharing; sh and shStopped are guarded by Server.sh.mu.
	sh        *stream
	shStopped bool // stopped by the host: no new share until an inactive ShareState
	capsSent  atomic.Uint64

	// Music player: musicStopped is guarded by Server.mh.mu; musicListen is the
	// PingMusic bit of the last Ping; metaKey is the version of the track data
	// sent to this user.
	musicStopped bool
	musicListen  atomic.Bool
	metaKey      atomic.Uint32

	// Roaming (roam.go): tok is the token a Pong carries, guarded by rm; proven
	// says the current address echoed it (or the session was confirmed there).
	rm     sync.Mutex
	tok    [proto.TokenLen]byte
	proven atomic.Bool

	waitSince  int64 // guarded by Server.mu
	lastStatus int64 // maintenance goroutine only
}

type pendingEntry struct {
	id   uint32
	sess *sess
}

type tsEntry struct {
	ts   uint64
	seen int64
}

type initJob struct {
	d    [proto.InitLen]byte
	from netip.AddrPort
	conn udpsock.PacketConn
}

// Server is a running relay.
type Server struct {
	cfg      Config
	log      *slog.Logger
	mac1     [32]byte
	meter    *udpsock.Meter
	members  *members.Store
	invites  *invite.Manager
	tm       Timings
	hostKeyP atomic.Pointer[[32]byte] // the hosting user's key (relay mode: the owner's), see hostKeyV
	maxUsers int
	rel      *relayState // non-nil in relay mode
	egress   *egressRoom // optional total bandwidth cap (relay mode)

	conns   []udpsock.PacketConn
	addr4   netip.AddrPort
	stun    *nat.STUN
	lim     *handshakeLimiter
	cookies proto.CookieSecrets
	hsQ     chan initJob
	room    atomic.Pointer[[]*sess]
	wake    chan struct{}
	change  chan struct{}
	qosQ    chan *sess

	done      chan struct{}
	wg        sync.WaitGroup
	stopOnce  sync.Once
	stopped   atomic.Bool
	natCtx    context.Context // ends with the server: address discovery
	natCancel context.CancelFunc

	mu          sync.RWMutex
	sessions    map[uint32]*sess
	byKey       map[[32]byte]*sess // confirmed session per key
	byInit      map[initKey]*sess
	pending     map[[32]byte]*pendingEntry
	nextPendID  uint32
	admittedRun map[[32]byte]struct{}
	banned      map[[32]byte]struct{}
	stamps      map[[32]byte]tsEntry
	locked      bool
	// departed is when an admitted key was last seen leaving without saying
	// goodbye (a network loss, or a leave for an update restart): an "allow
	// once" admission lapses ReconnectWindow after that.
	departed    map[[32]byte]time.Time
	revoked     map[[32]byte]struct{} // removal not persisted: unapproved this run
	mutedKeys   map[[32]byte]struct{} // server-mute outlives reconnects
	rosterSends atomic.Uint64
	rosterRev   uint32

	sh    shareHub
	mh    musicHub
	vp    *videoPacer
	vwake chan struct{}

	netMu sync.Mutex
	netSt NetworkStatus
	// srcMu guards src, the address sources behind the candidates.
	srcMu sync.Mutex
	src   addrSources
	// The port mapping: pmMu guards the permission and the running attempt.
	pmMu     sync.Mutex
	pmPerm   PortMapPerm
	pmSet    bool
	pmClosed bool
	pmCancel context.CancelFunc
	pmDone   chan struct{}
}

// Start opens the sockets and begins serving. It returns once the server is
// listening; address discovery (UPnP, STUN) continues in the background.
func Start(cfg Config) (*Server, error) {
	cfg.Timings.fill()
	if cfg.Identity.Public == ([32]byte{}) {
		return nil, errInvalidCfg
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.Members == nil {
		cfg.Members, _ = members.Open("")
	}
	if cfg.Relay != nil {
		cfg.Resume = nil
		cfg.HostClientKey = [32]byte{}
		if cfg.Meter == nil {
			cfg.Meter = new(udpsock.Meter)
		}
	}
	if cfg.Listen4 == "" {
		cfg.Listen4 = netip.AddrPortFrom(netip.IPv4Unspecified(), DefaultPort).String()
	}
	a4, err := netip.ParseAddrPort(cfg.Listen4)
	if err != nil || !a4.Addr().Is4() {
		return nil, errInvalidCfg
	}
	nw := udpsock.Or(cfg.Network)
	c4, err := nw.Listen("udp4", a4)
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:         cfg,
		log:         cfg.Logger,
		mac1:        proto.MAC1Key(cfg.Identity.Public),
		meter:       cfg.Meter,
		members:     cfg.Members,
		invites:     invite.NewManager(cfg.Clock),
		tm:          cfg.Timings,
		conns:       []udpsock.PacketConn{c4},
		lim:         newLimiter(),
		hsQ:         make(chan initJob, handshakeQueueSize),
		wake:        make(chan struct{}, 1),
		change:      make(chan struct{}, 1),
		qosQ:        make(chan *sess, 64),
		vp:          newVideoPacer(),
		vwake:       make(chan struct{}, 1),
		done:        make(chan struct{}),
		sessions:    map[uint32]*sess{},
		byKey:       map[[32]byte]*sess{},
		byInit:      map[initKey]*sess{},
		pending:     map[[32]byte]*pendingEntry{},
		admittedRun: map[[32]byte]struct{}{},
		banned:      map[[32]byte]struct{}{},
		mutedKeys:   map[[32]byte]struct{}{},
		revoked:     map[[32]byte]struct{}{},
		stamps:      map[[32]byte]tsEntry{},
		departed:    map[[32]byte]time.Time{},
		maxUsers:    MaxUsers,
	}
	s.setHostKey(cfg.HostClientKey)
	s.sh.policy = cfg.SharePolicy
	if s.sh.policy > SharePolicyNobody {
		s.sh.policy = SharePolicyEveryone
	}
	s.mh.policy = cfg.MusicPolicy
	if s.mh.policy > SharePolicyNobody {
		s.mh.policy = SharePolicyEveryone
	}
	s.sh.limit = max(cfg.ShareUploadLimitKbps, 0)
	if cfg.Resume != nil {
		s.restore(cfg.Resume)
	}
	if cfg.Relay != nil {
		rel, err := newRelayState(s, cfg.Relay)
		if err != nil {
			c4.Close()
			return nil, err
		}
		s.rel = rel
		// Joined only now that nothing can fail the room's start: a room that
		// never ran must not stay in the list of those that share the cap.
		if shared := cfg.Relay.Egress; shared != nil {
			s.egress = shared.c.join()
		} else if cfg.Relay.EgressBps > 0 {
			s.egress = newEgressCap(cfg.Relay.EgressBps).join()
		}
	}
	s.vp.limitBps.Store(int64(s.sh.limit) * 125)
	empty := []*sess{}
	s.room.Store(&empty)
	s.addr4 = c4.LocalAddrPort()
	s.addr4 = netip.AddrPortFrom(s.addr4.Addr().Unmap(), s.addr4.Port())

	if !cfg.DisableIPv6 {
		l6 := cfg.Listen6
		if l6 == "" {
			l6 = netip.AddrPortFrom(netip.IPv6Unspecified(), s.addr4.Port()).String()
		}
		if a6, err := netip.ParseAddrPort(l6); err == nil && a6.Addr().Is6() {
			if c6, err := nw.Listen("udp6", a6); err == nil {
				s.conns = append(s.conns, c6)
			} else {
				s.log.Info("ipv6 listener unavailable", "err", err)
			}
		}
	}
	for _, c := range s.conns {
		ap := c.LocalAddrPort()
		s.netSt.Listen = append(s.netSt.Listen, netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()))
	}
	s.stun = nat.NewSTUN(func(to netip.AddrPort, b []byte) error {
		_, err := c4.WriteToUDPAddrPort(b, to)
		if err == nil {
			s.meter.Sent(to.Addr(), len(b))
		}
		return err
	})

	if cfg.Candidates != nil {
		// Explicit candidates are used verbatim (loopback is allowed here).
		s.netSt.Candidates = append([]netip.AddrPort(nil), cfg.Candidates...)
	}
	for _, c := range s.conns {
		r := &reader{s: s, conn: c, out: make([]byte, 0, proto.MaxDatagram), dg: make([]byte, 0, proto.MaxDatagram)}
		s.wg.Add(1)
		go func() { defer s.wg.Done(); r.loop() }()
	}
	if s.rel != nil {
		s.wg.Add(1)
		go func() { defer s.wg.Done(); s.relayWorker() }()
	}
	if s.rel != nil && s.rel.cfg.Manage != nil {
		s.wg.Add(1)
		go func() { defer s.wg.Done(); s.manageWorker() }()
	}
	s.wg.Add(5)
	go func() { defer s.wg.Done(); s.qosWorker() }()
	go func() { defer s.wg.Done(); s.handshakeWorker() }()
	go func() { defer s.wg.Done(); s.maintain() }()
	go func() { defer s.wg.Done(); s.notifier() }()
	go func() { defer s.wg.Done(); s.videoLoop() }()

	ctx, cancel := context.WithCancel(context.Background())
	s.natCtx, s.natCancel = ctx, cancel
	s.wg.Add(1)
	go func() { defer s.wg.Done(); s.discover(ctx) }()
	s.SetPortMapping(cfg.NAT.PortMapping)
	return s, nil
}

// Addr returns the IPv4 address the server listens on.
func (s *Server) Addr() netip.AddrPort { return s.addr4 }

// Stop tells connected clients the host closed, releases the UPnP mapping,
// closes the sockets, and waits for all goroutines.
func (s *Server) Stop() { s.shutdown(true) }

// Abort stops without notifying clients, as if the process had crashed.
func (s *Server) Abort() { s.shutdown(false) }

func (s *Server) shutdown(bye bool) { s.shutdownWith(bye, 0) }

// Handoff stops the server for a restart that brings the room back (an
// update): instead of Bye(HostClosed), every connected client is told the host
// is restarting and should be waited for.
func (s *Server) Handoff() { s.shutdownWith(false, proto.MaxHostRestartSeconds) }

func (s *Server) shutdownWith(bye bool, restartSeconds uint16) {
	s.stopOnce.Do(func() {
		s.stopped.Store(true)
		if restartSeconds > 0 {
			s.mu.RLock()
			all := make([]*sess, 0, len(s.sessions))
			for _, sc := range s.sessions {
				if sc.confirmed.Load() {
					all = append(all, sc)
				}
			}
			s.mu.RUnlock()
			var p [3]byte
			pl := proto.AppendHostRestarting(p[:0], restartSeconds)
			for i := 0; i < 3; i++ {
				for _, sc := range all {
					s.sendPayload(sc, pl)
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		if bye {
			s.mu.RLock()
			all := make([]*sess, 0, len(s.sessions))
			for _, sc := range s.sessions {
				if sc.confirmed.Load() {
					all = append(all, sc)
				}
			}
			s.mu.RUnlock()
			reason := byte(proto.ByeHostClosed)
			if s.rel != nil {
				reason = proto.ByeRelayStopped
			}
			for _, sc := range all {
				s.sendBye(sc, reason)
			}
		}
		close(s.done)
		s.natCancel()
		s.pmMu.Lock()
		s.pmClosed = true
		if s.pmCancel != nil {
			s.pmCancel()
		}
		s.pmMu.Unlock()
		for _, c := range s.conns {
			c.Close()
		}
		s.wg.Wait()
		s.egress.leave()
		if s.rel != nil {
			s.rel.lockWrites()
			s.relayFlush()
			s.rel.unlockWrites()
		}
	})
}

func (s *Server) nowNs() int64 { return time.Now().UnixNano() }

func (s *Server) notify() {
	if s.rel != nil {
		s.rel.dirty.Store(true)
	}
	select {
	case s.change <- struct{}{}:
	default:
	}
}

func (s *Server) notifier() {
	for {
		select {
		case <-s.done:
			return
		case <-s.change:
			if f := s.cfg.OnChange; f != nil {
				f()
			}
		}
	}
}

func (s *Server) kickMaintenance() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Server) lookup(id uint32) *sess {
	s.mu.RLock()
	sc := s.sessions[id]
	s.mu.RUnlock()
	return sc
}

// setDownLoss records the downlink loss a client reported (pct < 0: none).
func (sc *sess) setDownLoss(pct int) {
	if pct < 0 {
		sc.downLoss.Store(0)
		return
	}
	sc.downLoss.Store(uint32(min(pct, 100)) + 1)
}

// uplinkLoss is the loss of the client's uplink, measured here from the
// transport counters. ok is false while there is too little traffic.
func (sc *sess) uplinkLoss(now time.Time) (pct int, ok bool) {
	if sc.ps == nil {
		return 0, false
	}
	return sc.ps.RecvLoss(now)
}

// linkLoss is the loss shown for this user: the worse of the uplink measured
// here and the downlink the client reports. Clients that do not report their
// downlink from counters (v1.0.0) count by uplink only.
func (sc *sess) linkLoss(now time.Time) int {
	pct, _ := sc.uplinkLoss(now)
	if d := sc.downLoss.Load(); d > 0 {
		pct = max(pct, int(d-1))
	}
	return min(pct, 100)
}

// sendPayload seals and sends one control payload to a session (not the voice
// path, so a pooled buffer is fine).
func (s *Server) sendPayload(sc *sess, payload []byte) { s.sendPayloadKind(sc, payload, kindControl) }

// trafficKind says which part of the meter a payload is counted in.
type trafficKind uint8

const (
	kindControl trafficKind = iota // voice and everything else
	kindVideo                      // relayed screen share video and its sound
	kindMusic                      // relayed music player audio, track data and repairs
)

// sendPayloadKind is sendPayload; kind says which part of the meter counts it
// besides the total: relayed screen share video (fragments, repairs and sound)
// or music.
func (s *Server) sendPayloadKind(sc *sess, payload []byte, kind trafficKind) {
	ep := sc.loc.Load()
	if ep == nil {
		return
	}
	if len(payload) > 0 && bulkType(payload[0]) && !sc.proven.Load() {
		return // the address has not shown that it receives (roam.go)
	}
	if t := s.cfg.Tap; t != nil {
		t(false, sc.uid, payload)
	}
	if s.egress != nil {
		class := egressControl
		if kind != kindControl {
			class = egressBulk
		}
		if !s.egress.allow(len(payload)+proto.DataHeaderLen+proto.TagLen, class) {
			return // over the relay's total bandwidth cap
		}
	}
	bp := bufPool.Get().(*[]byte)
	dg, err := sc.ps.AppendData((*bp)[:0], payload)
	if err == nil {
		if _, err := ep.conn.WriteToUDPAddrPort(dg, ep.addr); err == nil {
			s.meter.Sent(ep.addr.Addr(), len(dg))
			switch kind {
			case kindVideo:
				s.meter.VideoSent(ep.addr.Addr(), len(dg))
			case kindMusic:
				s.meter.MusicSent(ep.addr.Addr(), len(dg))
			}
		}
	}
	bufPool.Put(bp)
}

var bufPool = sync.Pool{New: func() any { b := make([]byte, 0, proto.MaxDatagram); return &b }}

func (s *Server) sendBye(sc *sess, reason byte) {
	var p [2]byte
	pl := proto.AppendBye(p[:0], reason)
	for i := 0; i < 3; i++ {
		s.sendPayload(sc, pl)
	}
}

// hostUID is the user ID of the host's own member client (0 while it has not
// connected yet).
func (s *Server) hostUID() uint8 {
	hk := s.hostKeyV()
	if hk == ([32]byte{}) {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if h := s.byKey[hk]; h != nil && h.confirmed.Load() {
		return h.uid
	}
	return 0
}

func (s *Server) sendStatus(sc *sess, status byte) {
	var p [proto.StatusLen]byte
	s.sendPayload(sc, proto.AppendStatus(p[:0], status, s.statusHostUID(status)))
}

// UserKey returns the transport key of the admitted user with this ID. The
// host's authority uses it to check that the device that opened a pairwise
// channel is the one the forwarder admitted.
func (s *Server) UserKey(uid uint8) ([32]byte, bool) {
	for _, rc := range *s.room.Load() {
		if rc.uid == uid {
			return rc.key, true
		}
	}
	return [32]byte{}, false
}

func randUint32() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:])
}

// initKey identifies an Init for retransmits: its bytes before mac2. A sender
// that resends its Init with a cookie changes only mac2.
type initKey [proto.InitBodyLen]byte

func initKeyOf(d *[proto.InitLen]byte) (k initKey) {
	copy(k[:], d[:proto.InitBodyLen])
	return k
}
