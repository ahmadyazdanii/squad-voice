package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strconv"
	"time"

	"squadvoice/internal/atomicfile"
	"squadvoice/internal/proto"
	"squadvoice/internal/server"
)

// RunOptions are the arguments of `run`.
type RunOptions struct {
	Dir string
	// Listen is ":port", "ipv4:port" or "[::]:port" (default: ":" and the port
	// saved by init).
	Listen     string
	MaxMembers int     // 0: the default (16)
	MaxMbps    float64 // total send bandwidth cap in Mbit/s (0: none)
	LogIPs     bool
	Version    string
	Logger     *slog.Logger
	// Timings overrides the forwarder's timers (tests).
	Timings server.Timings
	// Tap is the forwarder's test hook (see server.Config.Tap).
	Tap func(toServer bool, uid uint8, payload []byte)
	// Ready, if set, is called with the address the relay listens on.
	Ready func(netip.AddrPort)
	// Watch is how often the claim file is checked for a reset (default 1 s).
	Watch time.Duration
	// StatusEvery is how often the status file is written (default 2 s).
	StatusEvery time.Duration
}

// Running is a relay that Start started.
type Running struct {
	Srv   *server.Server
	Addr  netip.AddrPort
	st    *Store
	log   *slog.Logger
	stop  chan struct{}
	done  chan struct{}
	abort bool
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
	cfg := server.Config{
		Identity: state.Key, Listen4: l4, Listen6: l6, DisableIPv6: no6,
		Candidates: []netip.AddrPort{}, // no address discovery: a relay is silent
		Timings:    o.Timings, Logger: o.Logger, Tap: o.Tap,
		Relay: &server.RelayConfig{
			Store: st, Crypto: Crypto{}, Owner: state.Owner, Claim: state.Claim, Registry: state.Registry, Rules: state.Rules,
			Invites: state.Invites, Passes: state.Passes, MaxMembers: o.MaxMembers,
			EgressBps: int64(o.MaxMbps * 1e6 / 8), Version: o.Version, LogIPs: o.LogIPs,
		},
	}
	srv, err := server.Start(cfg)
	if err != nil {
		return nil, err
	}
	r := &Running{Srv: srv, Addr: srv.Addr(), st: st, log: o.Logger, stop: make(chan struct{}), done: make(chan struct{})}
	info := srv.RelayInfo()
	o.Logger.Info("relay started", "version", o.Version, "protocol", proto.Version, "listen", r.Addr.Port(),
		"claimed", info.OwnerSet, "claim_pending", info.ClaimPending)
	if o.Ready != nil {
		o.Ready(r.Addr)
	}
	started := time.Now()
	go func() {
		defer close(r.done)
		watch := time.NewTicker(o.Watch)
		stat := time.NewTicker(o.StatusEvery)
		defer watch.Stop()
		defer stat.Stop()
		r.writeStatus(o, started, true)
		for {
			select {
			case <-r.stop:
				if r.abort {
					srv.Abort()
				} else {
					srv.Stop()
				}
				_ = st.remove(StatusFile)
				o.Logger.Info("relay stopped")
				return
			case <-watch.C:
				r.checkClaimFile()
			case <-stat.C:
				r.writeStatus(o, started, true)
			}
		}
	}()
	return r, nil
}

// checkClaimFile applies a reset-owner (or a new claim code) made by the
// operator while the relay runs.
func (r *Running) checkClaimFile() {
	claim, err := r.st.LoadClaim()
	if err != nil {
		r.log.Error("claim file unreadable; ignoring it", "err", err)
		return
	}
	info := r.Srv.RelayInfo()
	tag, have := r.Srv.RelayClaimTag()
	switch {
	case claim != nil && claim.Reset && info.OwnerSet:
		if err := r.Srv.RelayApplyReset(claim); err != nil {
			r.log.Error("reset-owner could not be applied", "err", err)
		}
	case claim != nil && !info.OwnerSet && (!have || tag != claim.ProofHash):
		r.Srv.RelaySetClaim(claim)
		r.log.Info("a new claim code is active")
	case claim == nil && !info.OwnerSet && have:
		r.Srv.RelaySetClaim(nil)
	}
}

// StatusJSON is the file a running relay writes for `status`. It holds counts
// only: no keys, no names, no addresses.
type StatusJSON struct {
	Version      int    `json:"version"`
	PID          int    `json:"pid"`
	Updated      int64  `json:"updated"`
	Started      int64  `json:"started"`
	RelayVersion string `json:"relayVersion"`
	Protocol     int    `json:"protocol"`
	Listen       int    `json:"port"`
	OwnerHere    bool   `json:"ownerConnected"`
	Members      int    `json:"members"`
	Waiting      int    `json:"waiting"`
	Invites      int    `json:"invites"`
	Passes       int    `json:"guestPasses"`
}

func (r *Running) writeStatus(o RunOptions, started time.Time, _ bool) {
	in := r.Srv.RelayInfo()
	s := StatusJSON{Version: formatNumber, PID: os.Getpid(), Updated: time.Now().Unix(), Started: started.Unix(),
		RelayVersion: o.Version, Protocol: proto.Version, Listen: int(r.Addr.Port()), OwnerHere: in.OwnerHere,
		Members: in.Members, Waiting: in.Waiting, Invites: in.Invites, Passes: in.Passes}
	b, _ := json.Marshal(s)
	if err := atomicfile.Write(r.st.path(StatusFile), append(b, '\n'), 0o600); err != nil {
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
