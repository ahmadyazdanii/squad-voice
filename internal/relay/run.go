package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strconv"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/server"
	"squadvoice/internal/udpsock"
)

// RunOptions are the arguments of `run`.
type RunOptions struct {
	Dir string
	// Listen is ":port", "ipv4:port" or "[::]:port" (default: ":" and the port
	// saved by init).
	Listen     string
	MaxMembers int     // 0: the default (16)
	MaxMbps    float64 // total send bandwidth cap in Mbit/s (0: none)
	MaxRooms   int     // most rooms, the first included (0: DefaultMaxRooms)
	LogIPs     bool
	Version    string
	Logger     *slog.Logger
	// Timings overrides the forwarder's timers (tests).
	Timings server.Timings
	// Tap is the forwarder's test hook (see server.Config.Tap).
	Tap func(toServer bool, uid uint8, payload []byte)
	// Network opens the sockets (nil: the real network; tests pass an in-memory one).
	Network udpsock.Network
	// Ready, if set, is called with the address the relay listens on.
	Ready func(netip.AddrPort)
	// Watch is how often the claim file is checked for a reset (default 1 s).
	Watch time.Duration
	// StatusEvery is how often the status file is written (default 2 s).
	StatusEvery time.Duration
	// WrapStore, if set, wraps the store of each room as it starts (a test hook:
	// a test makes one room's disk slow with it).
	WrapStore func(first bool, s server.RelayStore) server.RelayStore
}

// Running is a relay that Start started.
type Running struct {
	Srv   *server.Server // the first room
	rooms *roomSet
	Addr  netip.AddrPort
	st    *Store
	log   *slog.Logger
	stop  chan struct{}
	done  chan struct{}
	abort bool

	// the watcher's own state: it logs a problem once, not every second
	badClaimLogged, closedLogged bool

	opt     RunOptions
	started time.Time
}

// Wait blocks until the relay has stopped.
func (r *Running) Wait() { <-r.done }

// Abort stops the relay without a goodbye, as a crash would (tests).
func (r *Running) Abort() {
	r.abort = true
	r.Stop()
}

// Stop says goodbye to everyone, stops the relay and waits.
func (r *Running) Stop() {
	select {
	case <-r.stop:
	default:
		close(r.stop)
	}
	<-r.done
}

// Run starts the relay and blocks until ctx is cancelled; it then stops
// gracefully (every session gets a Bye).
func Run(ctx context.Context, o RunOptions) error {
	r, err := Start(o)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
	case <-r.done:
	}
	r.Stop()
	return nil
}

func parseListen(spec string, defPort int) (l4, l6 string, no6 bool, err error) {
	if spec == "" {
		spec = ":" + strconv.Itoa(defPort)
	}
	host, port, err := net.SplitHostPort(spec)
	if err != nil {
		return "", "", false, fmt.Errorf("relay: bad --listen %q (use :port, ipv4:port or [::]:port)", spec)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 0 || n > 65535 {
		return "", "", false, fmt.Errorf("relay: bad port in --listen %q", spec)
	}
	switch host {
	case "", "0.0.0.0", "::":
		l4 = net.JoinHostPort("0.0.0.0", port)
		l6 = net.JoinHostPort("::", port)
		return l4, l6, host == "0.0.0.0", nil
	}
	a, perr := netip.ParseAddr(host)
	if perr != nil {
		return "", "", false, fmt.Errorf("relay: bad address in --listen %q", spec)
	}
	if a.Is4() {
		return net.JoinHostPort(host, port), "", true, nil
	}
	return "", "", false, errors.New("relay: --listen with a single IPv6 address is not supported; use :port or [::]:port")
}

// Start loads the state, checks it and starts serving. It fails, without
// changing anything, when the saved state is damaged.
func Start(o RunOptions) (*Running, error) {
	if o.Logger == nil {
		o.Logger = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	if o.Watch <= 0 {
		o.Watch = time.Second
	}
	if o.StatusEvery <= 0 {
		o.StatusEvery = 2 * time.Second
	}
	if o.MaxMbps < 0 {
		return nil, errors.New("relay: --max-mbps must not be negative")
	}
	if o.MaxRooms == 0 {
		o.MaxRooms = DefaultMaxRooms
	}
	if o.MaxRooms < 1 || o.MaxRooms > MaxRoomsLimit {
		return nil, fmt.Errorf("relay: --max-rooms must be 1 to %d", MaxRoomsLimit)
	}
	st, err := OpenDir(o.Dir)
	if err != nil {
		return nil, err
	}
	state, err := st.Load()
	if err != nil {
		return nil, err
	}
	l4, l6, no6, err := parseListen(o.Listen, state.Config.Port)
	if err != nil {
		return nil, err
	}
	rs, err := startRooms(o, st, state, l4, l6, no6)
	if err != nil {
		return nil, err
	}
	srv := rs.first
	r := &Running{Srv: srv, rooms: rs, Addr: srv.Addr(), st: st, log: o.Logger, stop: make(chan struct{}), done: make(chan struct{}), opt: o}
	info := srv.RelayInfo()
	o.Logger.Info("relay started", "version", o.Version, "protocol", proto.Version, "listen", r.Addr.Port(),
		"claimed", info.OwnerSet, "claim_pending", info.ClaimPending)
	if o.Ready != nil {
		o.Ready(r.Addr)
	}
	started := time.Now()
	r.started = started
	go func() {
		defer close(r.done)
		watch := time.NewTicker(o.Watch)
		stat := time.NewTicker(o.StatusEvery)
		defer watch.Stop()
		defer stat.Stop()
		r.writeStatus(o, started)
		for {
			select {
			case <-r.stop:
				rs.stop(r.abort)
				_ = st.remove(StatusFile)
				o.Logger.Info("relay stopped")
				return
			case <-watch.C:
				r.checkClaimFile()
			case <-stat.C:
				r.writeStatus(o, started)
			}
		}
	}()
	return r, nil
}

// checkClaimFile applies a reset-owner (or a new claim code) made by the
// operator while the relay runs, and fails closed when it can no longer tell
// who its owner is.
func (r *Running) checkClaimFile() {
	info := r.Srv.RelayInfo()
	claim, err := r.st.LoadClaim()
	if err != nil {
		if info.OwnerSet {
			// This is the file in which reset-owner says that the owner must go. If it
			// cannot be read (it was written by root and handed to nobody, it is
			// damaged), the relay cannot tell whether it has been told to forget its
			// owner, and the safe answer is that it has.
			r.failClosed("the claim file cannot be read: " + err.Error())
			return
		}
		if !r.badClaimLogged {
			r.badClaimLogged = true
			r.log.Error("claim file unreadable; ignoring it", "err", err)
		}
		return
	}
	r.badClaimLogged = false
	if info.OwnerSet {
		stale := false
		if claim != nil && claim.Reset {
			if owner, ok := r.Srv.RelayOwner(); ok && StaleReset(claim, &owner) {
				stale = true
			}
		}
		switch {
		case claim != nil && claim.Reset && stale:
			// What is left of a reset that was applied before the current owner claimed.
			r.log.Info("ignoring an old reset-owner record")
			if err := r.st.SaveClaim(nil); err != nil {
				r.log.Error("the old reset-owner record could not be removed; will try again", "err", err)
			}
			return
		case claim != nil && claim.Reset:
			if err := r.rooms.reset(func() error { return r.Srv.RelayApplyReset(claim) }); err != nil {
				r.log.Error("reset-owner could not be applied", "err", err)
				return
			}
			r.clearResetFlag(claim)
			r.writeStatusNow()
			return
		}
		// The owner file is the proof that this relay is claimed. Gone (and no reset
		// says why), the owner was removed by someone: the room must not go on with
		// an owner in memory that the directory no longer has. A reset is looked for
		// first because reset-owner writes its claim before it removes the owner.
		if _, err := os.Stat(r.st.path(OwnerFile)); errors.Is(err, fs.ErrNotExist) {
			r.failClosed("the owner file is gone")
		}
		return
	}
	tag, have := r.Srv.RelayClaimTag()
	switch {
	case claim != nil && (!have || tag != claim.ProofHash):
		r.Srv.RelaySetClaim(claim)
		r.log.Info("a new claim code is active")
		if claim.Reset {
			r.clearResetFlag(claim)
		}
	case claim != nil && claim.Reset:
		r.clearResetFlag(claim) // applied already (by an earlier look, or by a restart)
	case claim == nil && have:
		r.Srv.RelaySetClaim(nil)
	}
}

// clearResetFlag rewrites a claim record without its reset flag: the reset it
// stands for has been applied, and left on disk the flag would be taken for a new
// reset by the owner who claims next.
func (r *Running) clearResetFlag(claim *server.ClaimRecord) {
	applied := *claim
	applied.Reset = false
	if err := r.st.SaveClaim(&applied); err != nil {
		r.log.Error("could not clear the reset flag", "err", err)
	}
}

// failClosed closes every room and says so once.
func (r *Running) failClosed(why string) {
	if !r.closedLogged {
		r.closedLogged = true
		r.log.Error("closing the room: the relay cannot be sure who its owner is; restart it after checking the data directory", "why", why)
	}
	_ = r.rooms.reset(func() error { r.Srv.RelayFailClosed(); return nil })
	r.writeStatusNow()
}

// StatusJSON is the file a running relay writes for `status`. It holds counts
// only: no keys, no names, no addresses.
type StatusJSON struct {
	Version      int    `json:"version"`
	PID          int    `json:"pid"`
	Updated      int64  `json:"updated"`
	UpdatedMs    int64  `json:"updatedMs"` // the same moment to the millisecond: reset-owner compares it with its own start
	Started      int64  `json:"started"`
	RelayVersion string `json:"relayVersion"`
	Protocol     int    `json:"protocol"`
	Listen       int    `json:"port"`
	OwnerHere    bool   `json:"ownerConnected"`
	// OwnerSet is whether the relay has an owner at all: reset-owner waits for it
	// to turn false to know that a running relay has applied the reset.
	OwnerSet bool `json:"ownerSet"`
	Members  int  `json:"members"`
	Waiting  int  `json:"waiting"`
	Invites  int  `json:"invites"`
	Passes   int  `json:"guestPasses"`
	Rooms    int  `json:"rooms,omitempty"` // only with several; the counts are over all
}

// writeStatusNow writes the status file at once (after something happened that a
// waiting reset-owner wants to see). It is only called from the watcher.
func (r *Running) writeStatusNow() { r.writeStatus(r.opt, r.started) }

func (r *Running) writeStatus(o RunOptions, started time.Time) {
	in, rooms := r.rooms.totals()
	s := StatusJSON{Version: formatNumber, PID: os.Getpid(), Updated: time.Now().Unix(), UpdatedMs: time.Now().UnixMilli(), Started: started.Unix(),
		RelayVersion: o.Version, Protocol: proto.Version, Listen: int(r.Addr.Port()), OwnerHere: in.OwnerHere, OwnerSet: in.OwnerSet,
		Members: in.Members, Waiting: in.Waiting, Invites: in.Invites, Passes: in.Passes}
	if rooms > 1 {
		s.Rooms = rooms // left out with one room: the file is then what it was before rooms
	}
	b, _ := json.Marshal(s)
	if err := r.st.writeFile(StatusFile, append(b, '\n'), false); err != nil {
		r.log.Warn("writing the status file failed", "err", err)
	}
}

// readStatus returns the running relay's status file if it is fresh.
func (s *Store) readStatus(now time.Time) (*StatusJSON, bool) {
	var st StatusJSON
	if ok, err := s.readJSON(StatusFile, &st); err != nil || !ok {
		return nil, false
	}
	if st.Version != formatNumber || now.Sub(time.Unix(st.Updated, 0)) > 10*time.Second {
		return nil, false
	}
	return &st, true
}

// startRooms opens the sockets and starts every saved room on them. No datagram
// is read before all of them have started: a room that cannot start makes the
// relay refuse to run, and nothing was answered by then.
func startRooms(o RunOptions, st *Store, state *State, l4, l6 string, no6 bool) (*roomSet, error) {
	m, err := openMux(o.Network, l4, l6, no6, o.Logger)
	if err != nil {
		return nil, err
	}
	rs := &roomSet{mu: make(roomLock, 1), mux: m, st: st, log: o.Logger, firstKey: state.Key.Public,
		maxRooms: o.MaxRooms, maxMembers: o.MaxMembers, retired: state.Retired}
	work := server.NewWorkBound()
	var egress *server.Egress
	if bps := int64(o.MaxMbps * 1e6 / 8); bps > 0 {
		egress = server.NewEgress(bps)
	}
	rs.start = func(key proto.Keypair, store server.RelayStore, rel server.RelayConfig) (*server.Server, *muxRoom, error) {
		seat := m.newRoom(key.Public)
		if o.WrapStore != nil {
			store = o.WrapStore(key.Public == state.Key.Public, store)
		}
		rel.Store, rel.Crypto, rel.Version, rel.LogIPs = store, Crypto{}, o.Version, o.LogIPs
		rel.SessionIDs, rel.Work, rel.Egress = seat, work.Room(), egress
		at := m.socks[0].LocalAddrPort()
		cfg := server.Config{
			Identity: key, Listen4: netip.AddrPortFrom(at.Addr().Unmap(), at.Port()).String(), DisableIPv6: len(m.socks) < 2,
			Candidates: []netip.AddrPort{}, // no address discovery: a relay is silent
			Network:    seat, Timings: o.Timings, Logger: o.Logger, Tap: o.Tap, Relay: &rel,
		}
		srv, err := server.Start(cfg)
		return srv, seat, err
	}
	first, seat, err := rs.start(state.Key, st, server.RelayConfig{
		Owner: state.Owner, Claim: state.Claim, Registry: state.Registry, Rules: state.Rules,
		Invites: state.Invites, Passes: state.Passes, MaxMembers: o.MaxMembers,
		Manage: rs, // the first room's alone: rooms are managed with its key
	})
	if err != nil {
		m.close()
		return nil, err
	}
	rs.first = first
	m.add(seat)
	for _, saved := range state.Rooms {
		r, err := rs.open(saved, *state.Owner)
		if err != nil {
			rs.stop(true)
			return nil, fmt.Errorf("room directory %s/%s: %w", RoomsDir, saved.name, err)
		}
		rs.list = append(rs.list, r)
		m.add(r.seat)
	}
	m.serve()
	return rs, nil
}
