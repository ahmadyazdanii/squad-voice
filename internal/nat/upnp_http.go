package nat

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/huin/goupnp"
)

// A UPnP device is an unauthenticated box on the LAN that chooses the URLs we
// fetch. Everything goupnp does over HTTP therefore goes through one client
// that can only talk to a router-like address, never follows a redirect, and
// never reads more than a description or a SOAP answer can reasonably hold.

// maxUPnPBody caps one HTTP response (a device description is a few KiB).
const maxUPnPBody = 256 << 10

// errUPnPBodyTooLarge is returned when a response runs past maxUPnPBody.
var errUPnPBodyTooLarge = errors.New("upnp: response too large")

// upnpAddrCheck decides whether a UPnP HTTP request may go to an address.
// It is a variable only so that tests, whose fakes live on loopback, can swap
// it; production keeps the strict check.
var upnpAddrCheck = systemUPnPAddrCheck

func init() {
	goupnp.HTTPClientDefault = newUPnPHTTPClient()
}

// systemUPnPAddrCheck is the strict check against this PC's real adapters.
func systemUPnPAddrCheck(a netip.Addr) error { return strictUPnPAddr(SystemInterfaces(), a) }

// strictUPnPAddr accepts only a private (RFC 1918) or link-local IPv4, or a
// link-local or unique-local IPv6 address, that sits on a network one of the
// given adapters is attached to and is not one of the PC's own addresses.
func strictUPnPAddr(ifaces []Iface, a netip.Addr) error {
	a = a.Unmap().WithZone("")
	switch {
	case !a.IsValid():
		return errors.New("not an address")
	case a.IsUnspecified() || a.IsLoopback() || a.IsMulticast():
		return errors.New("loopback, unspecified or multicast address")
	case a.Is4() && !(a.IsPrivate() || a.IsLinkLocalUnicast()):
		return errors.New("not a private IPv4 address")
	case a.Is6() && !(a.IsPrivate() || a.IsLinkLocalUnicast()):
		return errors.New("not a link-local or unique-local IPv6 address")
	}
	onLink := false
	for _, f := range ifaces {
		for _, p := range f.Addrs {
			if p.Addr().Unmap().WithZone("") == a {
				return errors.New("this PC's own address")
			}
			if f.Up && p.Addr().Unmap().Is4() == a.Is4() && p.Masked().Contains(a) {
				onLink = true
			}
		}
	}
	if !onLink {
		return errors.New("not on a network of this PC")
	}
	return nil
}

// hostAddr returns the IP literal of a URL host; a name is refused, so no
// lookup can lead anywhere else.
func hostAddr(host string) (netip.Addr, error) {
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("upnp: host %q is not an IP address", host)
	}
	return a.Unmap().WithZone(""), nil
}

// guardTransport enforces the UPnP request policy on every request.
type guardTransport struct{ next http.RoundTripper }

func (g guardTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "http" {
		return nil, fmt.Errorf("upnp: scheme %q refused", r.URL.Scheme)
	}
	a, err := hostAddr(r.URL.Hostname())
	if err != nil {
		return nil, err
	}
	if err := upnpAddrCheck(a); err != nil {
		return nil, fmt.Errorf("upnp: address %v refused: %w", a, err)
	}
	resp, err := g.next.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		resp.Body.Close()
		return nil, fmt.Errorf("upnp: redirect (%s) refused", resp.Status)
	}
	if resp.ContentLength > maxUPnPBody {
		resp.Body.Close()
		return nil, errUPnPBodyTooLarge
	}
	resp.Body = &cappedBody{rc: resp.Body, left: maxUPnPBody}
	return resp, nil
}

// cappedBody fails, rather than truncates, past its limit: a cut-off XML
// document must not look complete.
type cappedBody struct {
	rc   io.ReadCloser
	left int64
}

func (c *cappedBody) Read(p []byte) (int, error) {
	if c.left < 0 {
		return 0, errUPnPBodyTooLarge
	}
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.rc.Read(p)
	c.left -= int64(n)
	if c.left < 0 {
		return 0, errUPnPBodyTooLarge
	}
	return n, err
}

func (c *cappedBody) Close() error { return c.rc.Close() }

// newUPnPHTTPClient is the one client for UPnP descriptions and SOAP calls:
// no proxy, no connection reuse, no redirects.
func newUPnPHTTPClient() *http.Client {
	tr := &http.Transport{
		Proxy:                  nil,
		DisableKeepAlives:      true,
		DialContext:            (&net.Dialer{Timeout: opTimeout}).DialContext,
		TLSHandshakeTimeout:    opTimeout,
		ResponseHeaderTimeout:  opTimeout,
		MaxResponseHeaderBytes: 32 << 10,
	}
	return &http.Client{
		Transport: guardTransport{tr},
		Timeout:   opTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// checkClientHosts drops a service whose control URL points at another IP than
// the one the device description came from (the port may differ).
func checkClientHosts(sc *goupnp.ServiceClient) error {
	if sc.Location == nil || sc.SOAPClient == nil {
		return errors.New("upnp: client without location")
	}
	loc, err := hostAddr(sc.Location.Hostname())
	if err != nil {
		return err
	}
	ctl, err := hostAddr(sc.SOAPClient.EndpointURL.Hostname())
	if err != nil {
		return err
	}
	if loc != ctl {
		return errors.New("upnp: control URL is on another host than the description")
	}
	if !strings.EqualFold(sc.SOAPClient.EndpointURL.Scheme, "http") {
		return errors.New("upnp: control URL is not http")
	}
	return upnpAddrCheck(loc)
}
