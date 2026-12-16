package nat

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

// Method is the protocol that opened the port.
type Method string

// Port mapping protocols.
const (
	MethodPCP    Method = "PCP"
	MethodNATPMP Method = "NAT-PMP"
	MethodUPnP   Method = "UPnP"
)

// Timing holds every wait of the port mapping; the zero value means the
// defaults. Tests shrink it.
type Timing struct {
	// Lease is the lifetime we ask for.
	Lease time.Duration
	// RenewAfter says when to renew a lease of the given length (default: at
	// half of it).
	RenewAfter func(lease time.Duration) time.Duration
	// Retries are the waits after a failed renewal (default 1, 2, 5 minutes;
	// the last one repeats). The mapping is lost when the lease has run out.
	Retries []time.Duration
	// UDPFirst and UDPTries are the PCP and NAT-PMP retransmit schedule: the
	// first wait, doubling, for this many tries.
	UDPFirst time.Duration
	UDPTries int
	// DiscoverTimeout bounds the UPnP search; OpTimeout one UPnP request.
	DiscoverTimeout time.Duration
	OpTimeout       time.Duration
	// MinRenew is the shortest wait before a renewal, however short the lease a
	// router grants: a hostile or broken one must not make us hammer it
	// (default 30 s).
	MinRenew time.Duration
	// MapTimeout bounds the whole of MapUDP (default 20 s).
	MapTimeout time.Duration
}

func (t Timing) norm() Timing {
	if t.Lease <= 0 {
		t.Lease = time.Hour
	}
	if t.RenewAfter == nil {
		t.RenewAfter = func(l time.Duration) time.Duration { return l / 2 }
	}
	if len(t.Retries) == 0 {
		t.Retries = []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute}
	}
	if t.UDPFirst <= 0 {
		t.UDPFirst = 250 * time.Millisecond
	}
	if t.UDPTries <= 0 {
		t.UDPTries = 3
	}
	if t.DiscoverTimeout <= 0 {
		t.DiscoverTimeout = DiscoverTimeout
	}
	if t.OpTimeout <= 0 {
		t.OpTimeout = opTimeout
	}
	if t.MinRenew <= 0 {
		t.MinRenew = 30 * time.Second
	}
	if t.MapTimeout <= 0 {
		t.MapTimeout = 20 * time.Second
	}
	return t
}

// MapConfig configures MapUDP and CleanStale. The zero value uses the real
// system; tests replace Gateway and UPnPSearch with fakes, so that they never
// talk to a real router.
type MapConfig struct {
	// Description is shown in the router's list of mappings. It must not hold
	// personal data (default "SquadVoice").
	Description string
	// StorePath is portmap.json ("" keeps no record, so leftovers cannot be
	// found later).
	StorePath string
	// Gateway finds the default gateway for PCP and NAT-PMP (default
	// SystemGateway).
	Gateway func() (Gateway, error)
	// UPnPSearch looks for UPnP gateways (default: SSDP).
	UPnPSearch func(ctx context.Context) []IGDClient
	// LocalAddrs lists this PC's addresses, to tell whether a leftover mapping
	// still points here (default: the system's adapters).
	LocalAddrs func() []netip.Addr
	Timing     Timing

	st *store
}

// norm fills the defaults and opens the store once.
func (c MapConfig) norm() MapConfig {
	c.Timing = c.Timing.norm()
	if c.Description == "" {
		c.Description = "SquadVoice"
	}
	if c.Gateway == nil {
		c.Gateway = SystemGateway
	}
	if c.UPnPSearch == nil {
		c.UPnPSearch = discover
	}
	if c.LocalAddrs == nil {
		c.LocalAddrs = systemAddrs
	}
	if c.st == nil {
		c.st = newStore(c.StorePath)
	}
	return c
}

func (c MapConfig) store() *store { return c.st }

func systemAddrs() []netip.Addr {
	var out []netip.Addr
	for _, i := range SystemInterfaces() {
		for _, p := range i.Addrs {
			out = append(out, p.Addr().Unmap())
		}
	}
	return out
}

// active is one live mapping at a gateway.
type active interface {
	method() Method
	external() (netip.Addr, uint16)
	// renew refreshes the lease and returns the new one; the external port may
	// change.
	renew(ctx context.Context) (time.Duration, error)
	remove(ctx context.Context) error
	entry() Entry
}

// ErrNoGateway means no gateway answered.
var ErrNoGateway = errors.New("nat: no gateway answered")

// Mapping is an open UDP port, kept renewed until Close.
type Mapping struct {
	cfg MapConfig
	a   active

	mu      sync.Mutex
	ip      netip.Addr
	port    uint16
	warn    bool
	lost    bool
	changed chan struct{}

	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
	closed atomic.Bool
}

// Method returns the protocol that opened the port.
func (m *Mapping) Method() Method { return m.a.method() }

// External returns the address friends reach, as the router reports it.
func (m *Mapping) External() netip.AddrPort {
	m.mu.Lock()
	defer m.mu.Unlock()
	return netip.AddrPortFrom(m.ip, m.port)
}

// Lost reports that the lease ran out without a successful renewal; the
// mapping is no longer kept alive and the caller should look for the router
// again.
func (m *Mapping) Lost() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lost
}

// Warning reports that the last renewal failed (the lease still holds).
func (m *Mapping) Warning() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.warn
}

// Changed signals (without blocking) that External, Lost or Warning changed.
func (m *Mapping) Changed() <-chan struct{} { return m.changed }

func (m *Mapping) poke() {
	select {
	case m.changed <- struct{}{}:
	default:
	}
}

func newMapping(cfg MapConfig, a active, lease time.Duration) *Mapping {
	ip, port := a.external()
	rctx, cancel := context.WithCancel(context.Background())
	m := &Mapping{cfg: cfg, a: a, ip: ip, port: port, changed: make(chan struct{}, 1),
		cancel: cancel, done: make(chan struct{})}
	go m.renewLoop(rctx, lease)
	return m
}

// renewIn is the wait before renewing a lease of length l.
func (t Timing) renewIn(l time.Duration) time.Duration {
	return max(t.RenewAfter(l), t.MinRenew)
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// renewLoop renews at the time the timing says. After a failure it retries
// after 1, 2 and 5 minutes (then every 5); when the lease has run out it marks
// the mapping lost and stops.
func (m *Mapping) renewLoop(ctx context.Context, lease time.Duration) {
	defer close(m.done)
	tm := m.cfg.Timing
	// A router may grant more than we asked for; we plan with what we asked.
	lease = min(lease, tm.Lease)
	expiry := time.Now().Add(lease)
	next := tm.renewIn(lease)
	attempt := 0
	for {
		if !sleepCtx(ctx, next) {
			return
		}
		octx, cancel := context.WithTimeout(ctx, tm.DiscoverTimeout)
		before := m.a.entry()
		l, err := m.a.renew(octx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			l = min(l, tm.Lease)
			expiry = time.Now().Add(l)
			next = tm.renewIn(l)
			attempt = 0
			// The record follows the port, and its age counts from now.
			if after := m.a.entry(); !after.same(before) {
				m.cfg.store().Remove(before)
			}
			_ = m.cfg.store().Put(m.a.entry())
			ip, port := m.a.external()
			m.mu.Lock()
			if m.warn || m.ip != ip || m.port != port {
				m.warn, m.ip, m.port = false, ip, port
				m.poke()
			}
			m.mu.Unlock()
			continue
		}
		if !time.Now().Before(expiry) {
			m.mu.Lock()
			m.lost, m.warn = true, true
			m.poke()
			m.mu.Unlock()
			return
		}
		m.mu.Lock()
		if !m.warn {
			m.warn = true
			m.poke()
		}
		m.mu.Unlock()
		d := tm.Retries[min(attempt, len(tm.Retries)-1)]
		attempt++
		next = min(d, max(time.Until(expiry), time.Millisecond))
	}
}

// Close stops renewal and removes the mapping from the router (best effort,
// bounded by a short timeout). Only the mapping we made is removed, and the
// record of it is forgotten once the router confirmed.
func (m *Mapping) Close() {
	m.once.Do(func() {
		m.closed.Store(true)
		m.cancel()
		<-m.done
		ctx, cancel := context.WithTimeout(context.Background(), m.cfg.Timing.OpTimeout+time.Second)
		defer cancel()
		if err := m.a.remove(ctx); err == nil {
			m.cfg.store().Remove(m.a.entry())
		}
	})
}

// MapUDP opens internalPort on the router: PCP first, then NAT-PMP when the
// gateway answers UNSUPP_VERSION or stays silent, then UPnP. The UPnP search
// runs at the same time as the PCP and NAT-PMP attempt, but nothing is mapped
// through UPnP unless the others failed, so exactly one mapping is made.
//
// It sends nothing unless it is called; the caller is responsible for the
// user's permission. It blocks for at most a few seconds: call it from a
// background goroutine.
func MapUDP(ctx context.Context, internalPort uint16, cfg MapConfig) (*Mapping, error) {
	cfg = cfg.norm()
	parent := ctx
	ctx, mcancel := context.WithTimeout(ctx, cfg.Timing.MapTimeout)
	defer mcancel()
	type found struct{ cs []IGDClient }
	upnp := make(chan found, 1)
	dctx, dcancel := context.WithTimeout(ctx, cfg.Timing.DiscoverTimeout)
	defer dcancel()
	go func() { upnp <- found{cfg.UPnPSearch(dctx)} }()

	var lastErr error
	var gwAddr netip.Addr
	if gw, err := cfg.Gateway(); err == nil && gw.Addr.IsValid() {
		gwAddr = gw.Addr.Unmap()
		a, lease, err := tryPCP(ctx, cfg, gw, internalPort)
		if errors.Is(err, errPCPUnsupp) || errors.Is(err, ErrNoAnswer) {
			a, lease, err = tryNATPMP(ctx, cfg, gw, internalPort)
		}
		if err == nil {
			dcancel() // the UPnP search result is not needed
			return newMapping(cfg, a, lease), nil
		}
		lastErr = err
	}
	if parent.Err() != nil {
		return nil, parent.Err()
	}
	var r found
	select {
	case r = <-upnp:
	case <-ctx.Done():
		return nil, mapDeadline(parent, lastErr)
	}
	if len(r.cs) == 0 {
		if lastErr != nil && !errors.Is(lastErr, ErrNoAnswer) {
			return nil, lastErr
		}
		return nil, ErrNoGateway
	}
	var upErr error
	for _, c := range candidates(r.cs, gwAddr) {
		a, lease, err := tryUPnP(ctx, cfg, c, internalPort)
		if err == nil {
			return newMapping(cfg, a, lease), nil
		}
		upErr = err
		if ctx.Err() != nil {
			return nil, mapDeadline(parent, upErr)
		}
	}
	if upErr == nil {
		upErr = ErrNoGateway
	}
	return nil, upErr
}

// maxUPnPCandidates is how many gateways MapUDP tries: a LAN has a few routers
// at most, and every try costs time.
const maxUPnPCandidates = 4

// candidates keeps the usable gateways, those on the default gateway's address
// first, at most maxUPnPCandidates of them.
func candidates(cs []IGDClient, gw netip.Addr) []IGDClient {
	var first, rest []IGDClient
	for _, c := range cs {
		if !c.Local.IsValid() {
			continue
		}
		if gw.IsValid() && c.Router == gw {
			first = append(first, c)
		} else {
			rest = append(rest, c)
		}
	}
	return append(first, rest...)[:min(len(first)+len(rest), maxUPnPCandidates)]
}

// mapDeadline picks the error when MapUDP ran out of time: the caller's own
// cancellation as it is, otherwise what went wrong last.
func mapDeadline(parent context.Context, last error) error {
	if parent.Err() != nil {
		return parent.Err()
	}
	if last != nil {
		return last
	}
	return ErrNoGateway
}

// CleanStale removes mappings an earlier run left behind (its record is in
// portmap.json), if they still point to this PC. A mapping that belongs to
// another device, or that cannot be checked, is never touched; its record is
// dropped. With nothing recorded it sends nothing at all. Bounded in time.
func CleanStale(ctx context.Context, cfg MapConfig) {
	cfg = cfg.norm()
	es := cfg.store().All()
	if len(es) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.Timing.DiscoverTimeout+3*cfg.Timing.OpTimeout)
	defer cancel()
	var gw Gateway
	var gwErr error
	gwDone := false
	var clients []IGDClient
	searched := false
	for _, e := range es {
		if ctx.Err() != nil {
			return
		}
		switch Method(e.Method) {
		case MethodPCP, MethodNATPMP:
			if !gwDone {
				gw, gwErr = cfg.Gateway()
				gwDone = true
			}
			if gwErr != nil || gw.Addr.Unmap().String() != e.Control || !cfg.ours(e) {
				continue // another network, or not ours any more: keep (or age out)
			}
			var err error
			if Method(e.Method) == MethodPCP {
				err = removeStalePCP(ctx, cfg, gw, e)
			} else {
				err = removeStalePMP(ctx, cfg, gw, e)
			}
			// Silence does not prove nothing is open (the request may have arrived
			// and only the answer been lost), so the record is kept for as long as
			// a lease can last; after that the mapping is gone in any case.
			if err == nil || (errors.Is(err, ErrNoAnswer) && time.Since(time.Unix(e.At, 0)) > cfg.Timing.Lease) {
				cfg.store().Remove(e)
			}
		case MethodUPnP:
			if !searched {
				sctx, c := context.WithTimeout(ctx, cfg.Timing.DiscoverTimeout)
				clients = cfg.UPnPSearch(sctx)
				c()
				searched = true
			}
			for _, c := range clients {
				if c.Key == e.Control {
					if cleanStaleUPnP(ctx, cfg, c, e) {
						cfg.store().Remove(e)
					}
					break
				}
			}
		}
	}
}

// ours reports that the internal address of a record is one this PC has now.
func (c MapConfig) ours(e Entry) bool {
	a, err := netip.ParseAddr(e.InternalAddr)
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, l := range c.LocalAddrs() {
		if l.Unmap() == a {
			return true
		}
	}
	return false
}

// IsRefusal reports that a gateway answered and said no (as opposed to not
// answering at all).
func IsRefusal(err error) bool {
	var p pcpError
	var q pmpError
	return errors.As(err, &p) || errors.As(err, &q) || upnpCode(err) != 0
}
