package nat

import (
	"context"
	"errors"
	"fmt"
	"github.com/huin/goupnp"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/huin/goupnp/dcps/internetgateway1"
	"github.com/huin/goupnp/dcps/internetgateway2"
)

// igd is the subset of the UPnP WAN connection services we use. Every IGD1
// and IGD2 client type satisfies it.
type igd interface {
	AddPortMappingCtx(ctx context.Context, remoteHost string, externalPort uint16, protocol string,
		internalPort uint16, internalClient string, enabled bool, description string, lease uint32) error
	DeletePortMappingCtx(ctx context.Context, remoteHost string, externalPort uint16, protocol string) error
	GetExternalIPAddressCtx(ctx context.Context) (string, error)
}

type igdClient struct {
	igd
	local netip.Addr
	key   string // control URL and service type, for deduplication
}

// Timeouts for UPnP; kept short so a missing or slow router never delays
// anything the user sees.
const (
	DiscoverTimeout = 6 * time.Second
	opTimeout       = 3 * time.Second
	leaseSeconds    = 3600
)

// Mapping is an active UDP port mapping.
type Mapping struct {
	ExternalIP   netip.Addr
	ExternalPort uint16

	c        igdClient
	internal uint16
	cancel   context.CancelFunc
	done     chan struct{}
	once     sync.Once
}

// ErrNoGateway means no UPnP gateway answered.
var ErrNoGateway = errors.New("nat: no UPnP gateway found")

// searchFn performs one SSDP search and returns the gateways it found.
type searchFn func(ctx context.Context) []igdClient

func wrap[T interface {
	igd
	LocalAddr() net.IP
	GetServiceClient() *goupnp.ServiceClient
}](cs []T) []igdClient {
	var out []igdClient
	for _, c := range cs {
		sc := c.GetServiceClient()
		key := ""
		if sc.Location != nil && sc.Service != nil {
			key = sc.Location.String() + "|" + sc.Service.ServiceType
		}
		a, _ := netip.AddrFromSlice(c.LocalAddr())
		out = append(out, igdClient{igd: c, local: a.Unmap(), key: key})
	}
	return out
}

// searches lists the gateway services in order of preference.
var searches = []searchFn{
	func(ctx context.Context) []igdClient {
		cs, _, _ := internetgateway2.NewWANIPConnection2ClientsCtx(ctx)
		return wrap(cs)
	},
	func(ctx context.Context) []igdClient {
		cs, _, _ := internetgateway2.NewWANIPConnection1ClientsCtx(ctx)
		return wrap(cs)
	},
	func(ctx context.Context) []igdClient {
		cs, _, _ := internetgateway2.NewWANPPPConnection1ClientsCtx(ctx)
		return wrap(cs)
	},
	func(ctx context.Context) []igdClient {
		cs, _, _ := internetgateway1.NewWANIPConnection1ClientsCtx(ctx)
		return wrap(cs)
	},
	func(ctx context.Context) []igdClient {
		cs, _, _ := internetgateway1.NewWANPPPConnection1ClientsCtx(ctx)
		return wrap(cs)
	},
}

// discoverGrace is how long other searches may keep running after the first
// one has found a gateway.
const discoverGrace = time.Second

// discoverWith runs the searches concurrently (each SSDP search takes about
// two seconds, so running them one after another would exhaust the timeout
// before the later, more common router types were even tried). Results keep
// the order of fns and are deduplicated by control URL.
func discoverWith(ctx context.Context, fns []searchFn, grace time.Duration) []igdClient {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type res struct {
		i  int
		cs []igdClient
	}
	ch := make(chan res, len(fns))
	for i, f := range fns {
		go func() { ch <- res{i, f(ctx)} }()
	}
	got := make([][]igdClient, len(fns))
	var graceC <-chan time.Time
	for n := 0; n < len(fns); {
		select {
		case r := <-ch:
			n++
			got[r.i] = r.cs
			if len(r.cs) > 0 && graceC == nil {
				graceC = time.After(grace)
			}
		case <-graceC:
			n = len(fns)
		case <-ctx.Done():
			n = len(fns)
		}
	}
	seen := map[string]bool{}
	var out []igdClient
	for _, cs := range got {
		for _, c := range cs {
			if c.key != "" {
				if seen[c.key] {
					continue
				}
				seen[c.key] = true
			}
			out = append(out, c)
		}
	}
	return out
}

func discover(ctx context.Context) []igdClient { return discoverWith(ctx, searches, discoverGrace) }

// MapUDP maps internalPort on the first gateway that accepts it, then keeps
// the lease renewed until Close. It blocks for at most about DiscoverTimeout
// plus a few operation timeouts, so call it from a background goroutine.
func MapUDP(ctx context.Context, internalPort uint16, description string) (*Mapping, error) {
	dctx, cancel := context.WithTimeout(ctx, DiscoverTimeout)
	clients := discover(dctx)
	cancel()
	if len(clients) == 0 {
		return nil, ErrNoGateway
	}
	var lastErr error
	for _, c := range clients {
		if !c.local.IsValid() {
			continue
		}
		m, err := tryMap(ctx, c, internalPort, description)
		if err == nil {
			return m, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = ErrNoGateway
	}
	return nil, lastErr
}

func tryMap(ctx context.Context, c igdClient, internalPort uint16, desc string) (*Mapping, error) {
	octx, cancel := context.WithTimeout(ctx, opTimeout)
	ip, err := c.GetExternalIPAddressCtx(octx)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("external address: %w", err)
	}
	ext, err := netip.ParseAddr(ip)
	if err != nil || ext.IsUnspecified() {
		return nil, errors.New("gateway reported no external address")
	}
	// Try the same external port first, then a few alternatives if taken.
	var lastErr error
	for i := 0; i < 4; i++ {
		port := internalPort + uint16(i)
		if port == 0 {
			break
		}
		if err := addMapping(ctx, c, port, internalPort, desc); err != nil {
			lastErr = err
			continue
		}
		rctx, rcancel := context.WithCancel(context.Background())
		m := &Mapping{ExternalIP: ext, ExternalPort: port, c: c, internal: internalPort,
			cancel: rcancel, done: make(chan struct{})}
		go m.renew(rctx, desc)
		return m, nil
	}
	return nil, fmt.Errorf("add port mapping: %w", lastErr)
}

func addMapping(ctx context.Context, c igdClient, ext, internal uint16, desc string) error {
	octx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	err := c.AddPortMappingCtx(octx, "", ext, "UDP", internal, c.local.String(), true, desc, leaseSeconds)
	if err != nil {
		// Some routers only support permanent leases (error 725).
		octx2, cancel2 := context.WithTimeout(ctx, opTimeout)
		defer cancel2()
		if err2 := c.AddPortMappingCtx(octx2, "", ext, "UDP", internal, c.local.String(), true, desc, 0); err2 == nil {
			return nil
		}
	}
	return err
}

func (m *Mapping) renew(ctx context.Context, desc string) {
	defer close(m.done)
	t := time.NewTicker(leaseSeconds / 2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = addMapping(ctx, m.c, m.ExternalPort, m.internal, desc)
		}
	}
}

// Close stops renewal and removes the mapping from the router (best effort,
// bounded by a short timeout).
func (m *Mapping) Close() {
	m.once.Do(func() {
		m.cancel()
		<-m.done
		ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
		defer cancel()
		_ = m.c.DeletePortMappingCtx(ctx, "", m.ExternalPort, "UDP")
	})
}
