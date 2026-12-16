package nat

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/huin/goupnp"
	"github.com/huin/goupnp/dcps/internetgateway1"
	"github.com/huin/goupnp/dcps/internetgateway2"
	"github.com/huin/goupnp/soap"
)

// IGD is the subset of the UPnP WAN connection services we use. Every IGD1
// and IGD2 client type satisfies it.
type IGD interface {
	AddPortMappingCtx(ctx context.Context, remoteHost string, externalPort uint16, protocol string,
		internalPort uint16, internalClient string, enabled bool, description string, lease uint32) error
	DeletePortMappingCtx(ctx context.Context, remoteHost string, externalPort uint16, protocol string) error
	GetExternalIPAddressCtx(ctx context.Context) (string, error)
	GetSpecificPortMappingEntryCtx(ctx context.Context, remoteHost string, externalPort uint16, protocol string) (
		internalPort uint16, internalClient string, enabled bool, description string, lease uint32, err error)
}

// IGDClient is one UPnP gateway service and the local address that reaches it.
type IGDClient struct {
	IGD
	Local netip.Addr
	// Router is the address the device description came from; zero when unknown.
	Router netip.Addr
	Key    string // control URL and service type, for deduplication
}

// Timeouts for UPnP; kept short so a missing or slow router never delays
// anything the user sees.
const (
	DiscoverTimeout = 6 * time.Second
	opTimeout       = 3 * time.Second
)

// UPnP error codes we act on (UPnP IGD 1.0 section 2.4.x).
const (
	upnpNoSuchEntry         = 714
	upnpConflict            = 718
	upnpOnlyPermanentLeases = 725
)

// upnpCode returns the UPnP error code of a SOAP fault, or 0.
func upnpCode(err error) int {
	var f *soap.SOAPFaultError
	if errors.As(err, &f) {
		return f.Detail.UPnPError.Errorcode
	}
	return 0
}

// errPortTaken means another device holds the external port.
var errPortTaken = errors.New("upnp: the external port belongs to another device")

// searchFn performs one SSDP search and returns the gateways it found.
type searchFn func(ctx context.Context) []IGDClient

func wrap[T interface {
	IGD
	LocalAddr() net.IP
	GetServiceClient() *goupnp.ServiceClient
}](cs []T) []IGDClient {
	var out []IGDClient
	for _, c := range cs {
		sc := c.GetServiceClient()
		// A device that points its control URL at another host is not a router
		// we talk to: drop it.
		if checkClientHosts(sc) != nil {
			continue
		}
		sc.SOAPClient.HTTPClient = *newUPnPHTTPClient()
		key := ""
		if sc.Service != nil {
			key = sc.Location.String() + "|" + sc.Service.ServiceType
		}
		a, _ := netip.AddrFromSlice(c.LocalAddr())
		r, _ := hostAddr(sc.Location.Hostname())
		out = append(out, IGDClient{IGD: c, Local: a.Unmap(), Router: r, Key: key})
	}
	return out
}

// searches lists the gateway services in order of preference.
var searches = []searchFn{
	func(ctx context.Context) []IGDClient {
		cs, _, _ := internetgateway2.NewWANIPConnection2ClientsCtx(ctx)
		return wrap(cs)
	},
	func(ctx context.Context) []IGDClient {
		cs, _, _ := internetgateway2.NewWANIPConnection1ClientsCtx(ctx)
		return wrap(cs)
	},
	func(ctx context.Context) []IGDClient {
		cs, _, _ := internetgateway2.NewWANPPPConnection1ClientsCtx(ctx)
		return wrap(cs)
	},
	func(ctx context.Context) []IGDClient {
		cs, _, _ := internetgateway1.NewWANIPConnection1ClientsCtx(ctx)
		return wrap(cs)
	},
	func(ctx context.Context) []IGDClient {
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
func discoverWith(ctx context.Context, fns []searchFn, grace time.Duration) []IGDClient {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type res struct {
		i  int
		cs []IGDClient
	}
	ch := make(chan res, len(fns))
	for i, f := range fns {
		go func() { ch <- res{i, f(ctx)} }()
	}
	got := make([][]IGDClient, len(fns))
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
	var out []IGDClient
	for _, cs := range got {
		for _, c := range cs {
			if c.Key != "" {
				if seen[c.Key] {
					continue
				}
				seen[c.Key] = true
			}
			out = append(out, c)
		}
	}
	return out
}

func discover(ctx context.Context) []IGDClient { return discoverWith(ctx, searches, discoverGrace) }

type owner int

const (
	ownerFree    owner = iota // nobody holds the port (error 714)
	ownerOurs                 // the same internal client and port
	ownerOther                // a different device or port
	ownerUnknown              // the router cannot answer the question
)

// whoOwns asks the router who holds an external port.
func whoOwns(ctx context.Context, tm Timing, c IGD, ext, internal uint16, client string) owner {
	o, _ := whoOwnsDesc(ctx, tm, c, ext, internal, client)
	return o
}

// whoOwnsDesc is whoOwns that also returns the description the router shows
// for the entry.
func whoOwnsDesc(ctx context.Context, tm Timing, c IGD, ext, internal uint16, client string) (owner, string) {
	octx, cancel := context.WithTimeout(ctx, tm.OpTimeout)
	defer cancel()
	ip, ic, _, desc, _, err := c.GetSpecificPortMappingEntryCtx(octx, "", ext, "UDP")
	if err != nil {
		if upnpCode(err) == upnpNoSuchEntry {
			return ownerFree, ""
		}
		return ownerUnknown, ""
	}
	if ic == client && ip == internal {
		return ownerOurs, desc
	}
	return ownerOther, desc
}

// addMapping adds (or refreshes) a mapping. A permanent lease is tried only
// after the router said it supports nothing else (error 725); any other error
// is returned.
func addMapping(ctx context.Context, tm Timing, c IGDClient, ext, internal uint16, desc string) (permanent bool, err error) {
	secs := uint32((tm.Lease + time.Second - 1) / time.Second)
	octx, cancel := context.WithTimeout(ctx, tm.OpTimeout)
	defer cancel()
	err = c.AddPortMappingCtx(octx, "", ext, "UDP", internal, c.Local.String(), true, desc, secs)
	if upnpCode(err) != upnpOnlyPermanentLeases {
		return false, err
	}
	octx2, cancel2 := context.WithTimeout(ctx, tm.OpTimeout)
	defer cancel2()
	return true, c.AddPortMappingCtx(octx2, "", ext, "UDP", internal, c.Local.String(), true, desc, 0)
}

type upnpMapping struct {
	c         IGDClient
	tm        Timing
	desc      string
	internal  uint16
	ext       uint16
	extIP     netip.Addr
	permanent bool
	rec       Entry
}

func (u *upnpMapping) method() Method { return MethodUPnP }

func (u *upnpMapping) external() (netip.Addr, uint16) { return u.extIP, u.ext }

func (u *upnpMapping) entry() Entry { return u.rec }

func (u *upnpMapping) renew(ctx context.Context) (time.Duration, error) {
	if whoOwns(ctx, u.tm, u.c, u.ext, u.internal, u.c.Local.String()) == ownerOther {
		return 0, errPortTaken
	}
	p, err := addMapping(ctx, u.tm, u.c, u.ext, u.internal, u.desc)
	if err != nil {
		return 0, err
	}
	u.permanent, u.rec.Permanent = p, p
	// The provider may have given the router another address since.
	if ip, err := externalAddr(ctx, u.tm, u.c); err == nil {
		u.extIP = ip
	}
	return u.tm.Lease, nil
}

// remove deletes the mapping unless the router says it is another device's.
func (u *upnpMapping) remove(ctx context.Context) error {
	switch whoOwns(ctx, u.tm, u.c, u.ext, u.internal, u.c.Local.String()) {
	case ownerFree, ownerOther:
		return nil // nothing of ours is there
	}
	octx, cancel := context.WithTimeout(ctx, u.tm.OpTimeout)
	defer cancel()
	err := u.c.DeletePortMappingCtx(octx, "", u.ext, "UDP")
	if upnpCode(err) == upnpNoSuchEntry {
		return nil
	}
	return err
}

// externalAddr asks the router for its address on the internet side.
func externalAddr(ctx context.Context, tm Timing, c IGD) (netip.Addr, error) {
	octx, cancel := context.WithTimeout(ctx, tm.OpTimeout)
	defer cancel()
	s, err := c.GetExternalIPAddressCtx(octx)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("external address: %w", err)
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil || !plausibleExternal(ip) {
		return netip.Addr{}, errors.New("gateway reported no usable external address")
	}
	return ip.Unmap(), nil
}

// plausibleExternal reports whether a router's claimed internet-side address
// can be a unicast host address. Private and 100.64/10 addresses pass: a router
// behind another NAT is real, and the CGNAT message needs to see them.
func plausibleExternal(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsValid() && ip.Zone() == "" && !ip.IsUnspecified() && !ip.IsLoopback() &&
		!ip.IsMulticast() && !ip.IsLinkLocalUnicast() && ip != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}

// tryUPnP maps internalPort on one gateway. It never overwrites a mapping of
// another device: a taken external port makes it try the next one.
func tryUPnP(ctx context.Context, cfg MapConfig, c IGDClient, internalPort uint16) (active, time.Duration, error) {
	tm := cfg.Timing
	ext, err := externalAddr(ctx, tm, c)
	if err != nil {
		return nil, 0, err
	}
	var lastErr error
	for i := 0; i < 4; i++ {
		port := uint32(internalPort) + uint32(i)
		if port == 0 || port > 65535 {
			break
		}
		if whoOwns(ctx, tm, c, uint16(port), internalPort, c.Local.String()) == ownerOther {
			lastErr = errPortTaken
			continue
		}
		rec := Entry{Method: string(MethodUPnP), Control: c.Key, Proto: "UDP", ExternalPort: uint16(port),
			InternalPort: internalPort, InternalAddr: c.Local.String()}
		_ = cfg.store().Put(rec)
		permanent, err := addMapping(ctx, tm, c, uint16(port), internalPort, cfg.Description)
		if err != nil {
			if upnpCode(err) != 0 {
				cfg.store().Remove(rec) // the router said no: nothing is open
			} else if permanent {
				// No answer: it may be open all the same, so the record stays.
				rec.Permanent = true
				_ = cfg.store().Put(rec)
			}
			lastErr = err
			if upnpCode(err) == upnpConflict {
				continue // taken: another device holds it
			}
			return nil, 0, fmt.Errorf("add port mapping: %w", err)
		}
		if permanent {
			rec.Permanent = true
			_ = cfg.store().Put(rec)
		}
		return &upnpMapping{c: c, tm: tm, desc: cfg.Description, internal: internalPort, ext: uint16(port),
			extIP: ext, permanent: permanent, rec: rec}, tm.Lease, nil
	}
	if lastErr == nil {
		lastErr = ErrNoGateway
	}
	return nil, 0, fmt.Errorf("add port mapping: %w", lastErr)
}

// cleanStaleUPnP removes a mapping of an earlier run if the router says it
// still points to this PC. It returns whether the record can be dropped.
func cleanStaleUPnP(ctx context.Context, cfg MapConfig, c IGDClient, e Entry) bool {
	o, desc := whoOwnsDesc(ctx, cfg.Timing, c, e.ExternalPort, e.InternalPort, e.InternalAddr)
	switch o {
	case ownerOurs:
		// A permanent entry never ends by itself, so one that still carries our
		// description and our old address is removed even if the address has
		// moved to another device since: leaving it would keep that device open
		// for good. Anything else of an address that is not ours is left alone.
		if !cfg.ours(e) && !(e.Permanent && desc == cfg.Description) {
			return true // the address now belongs to another device
		}
		octx, cancel := context.WithTimeout(ctx, cfg.Timing.OpTimeout)
		defer cancel()
		err := c.DeletePortMappingCtx(octx, "", e.ExternalPort, "UDP")
		return err == nil || upnpCode(err) == upnpNoSuchEntry
	case ownerUnknown:
		// Cannot be checked, so it is not deleted blindly. It ends with its
		// lease; a permanent one does not, so that record is kept for a later try.
		return !e.Permanent
	}
	return true
}
