package nat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/huin/goupnp"
	"github.com/huin/goupnp/dcps/internetgateway1"
)

// allowLoopback lets the UPnP HTTP client reach the loopback fakes of a test;
// production keeps the strict check (see TestStrictUPnPAddressDefault).
func allowLoopback(t *testing.T) {
	t.Helper()
	old := upnpAddrCheck
	upnpAddrCheck = func(a netip.Addr) error {
		if a.IsLoopback() {
			return nil
		}
		return errors.New("not loopback")
	}
	t.Cleanup(func() { upnpAddrCheck = old })
}

var lanIfaces = []Iface{
	{Name: "Ethernet", Up: true, Addrs: []netip.Prefix{
		netip.MustParsePrefix("192.168.1.20/24"), netip.MustParsePrefix("fe80::20/64"), netip.MustParsePrefix("fd00::20/64")}},
	{Name: "Down", Up: false, Addrs: []netip.Prefix{netip.MustParsePrefix("10.9.0.5/24")}},
}

func TestStrictUPnPAddress(t *testing.T) {
	ok := []string{"192.168.1.1", "192.168.1.254", "fe80::1", "fd00::1", "::ffff:192.168.1.1"}
	bad := map[string]string{
		"127.0.0.1": "loopback", "0.0.0.0": "unspecified", "::1": "loopback v6", "::": "unspecified v6",
		"224.0.0.251": "multicast", "ff02::c": "multicast v6", "192.168.1.20": "own address", "fe80::20": "own v6 address",
		"192.168.2.1": "private but not on-link", "10.9.0.1": "on a network that is down",
		"8.8.8.8": "public", "100.64.0.1": "CGNAT is not private", "169.254.1.1": "link-local, no such network here",
		"fd01::1": "ULA, not on-link", "2001:db8::1": "global v6", "192.168.1.255": "ok range but...",
	}
	for _, s := range ok {
		if err := strictUPnPAddr(lanIfaces, netip.MustParseAddr(s)); err != nil {
			t.Errorf("%s refused: %v", s, err)
		}
	}
	delete(bad, "192.168.1.255") // an address of the subnet; the broadcast is not special here
	for s, why := range bad {
		if err := strictUPnPAddr(lanIfaces, netip.MustParseAddr(s)); err == nil {
			t.Errorf("%s accepted (%s)", s, why)
		}
	}
	if strictUPnPAddr(lanIfaces, netip.Addr{}) == nil {
		t.Error("invalid address accepted")
	}
}

// The production default must be the strict one: a fake on loopback is refused.
func TestStrictUPnPAddressDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("a request reached a loopback server")
	}))
	defer srv.Close()
	resp, err := newUPnPHTTPClient().Get(srv.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatal("loopback was reachable with the default check")
	}
	if goupnp.HTTPClientDefault == nil || goupnp.HTTPClientDefault.Transport == nil {
		t.Fatal("description client is not the guarded one")
	}
	if _, err := goupnp.HTTPClientDefault.Get(srv.URL); err == nil {
		t.Fatal("description client reached loopback")
	}
}

func TestUPnPHTTPRefusals(t *testing.T) {
	allowLoopback(t)
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()
	c := newUPnPHTTPClient()
	for _, u := range []string{
		"https://127.0.0.1:1/", "ftp://127.0.0.1/", "http://localhost:" + strings.Split(srv.URL, ":")[2] + "/",
		"http://[::1]:1/", "http://192.0.2.1:1/", // not loopback: the injected check refuses it
	} {
		if resp, err := c.Get(u); err == nil {
			resp.Body.Close()
			t.Errorf("%s was fetched", u)
		}
	}
	if hits.Load() != 0 {
		t.Fatal("a refused URL reached the server")
	}
}

func TestUPnPHTTPNeverFollowsARedirect(t *testing.T) {
	allowLoopback(t)
	var victim atomic.Int64
	v := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { victim.Add(1) }))
	defer v.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, v.URL+"/admin", http.StatusFound)
	}))
	defer srv.Close()
	resp, err := newUPnPHTTPClient().Get(srv.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatal("a 3xx answer was not an error")
	}
	if victim.Load() != 0 {
		t.Fatal("the redirect was followed")
	}
}

func TestUPnPHTTPCapsTheBody(t *testing.T) {
	allowLoopback(t)
	chunk := bytes.Repeat([]byte("A"), 1<<16)
	var sent atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for { // endless, with no Content-Length
			n, err := w.Write(chunk)
			sent.Add(int64(n))
			if err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	resp, err := newUPnPHTTPClient().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	n, err := io.Copy(io.Discard, resp.Body)
	if !errors.Is(err, errUPnPBodyTooLarge) || n > maxUPnPBody {
		t.Fatalf("read %d bytes, err %v", n, err)
	}
	// A declared size past the cap is refused before anything is read.
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(maxUPnPBody+1))
		w.Write(make([]byte, maxUPnPBody+1))
	}))
	defer big.Close()
	if resp, err := newUPnPHTTPClient().Get(big.URL); err == nil {
		resp.Body.Close()
		t.Fatal("an oversized declared body was accepted")
	}
	// Right at the cap is fine.
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(make([]byte, maxUPnPBody))
	}))
	defer ok.Close()
	resp2, err := newUPnPHTTPClient().Get(ok.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if n, err := io.Copy(io.Discard, resp2.Body); err != nil || n != maxUPnPBody {
		t.Fatalf("read %d, %v", n, err)
	}
}

func TestUPnPHTTPClientShape(t *testing.T) {
	c := newUPnPHTTPClient()
	g, ok := c.Transport.(guardTransport)
	if !ok {
		t.Fatalf("transport %T", c.Transport)
	}
	tr := g.next.(*http.Transport)
	if tr.Proxy != nil || !tr.DisableKeepAlives {
		t.Fatal("proxy or keep-alives are on")
	}
	if c.Timeout <= 0 || c.Timeout > opTimeout || c.CheckRedirect == nil {
		t.Fatalf("timeout %v, redirect policy set: %v", c.Timeout, c.CheckRedirect != nil)
	}
}

// A description whose control URL is on another IP is dropped; another port on
// the same IP is fine.
func TestWrapDropsControlOnAnotherHost(t *testing.T) {
	allowLoopback(t)
	var ctlURL atomic.Value
	desc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<?xml version="1.0"?><root xmlns="urn:schemas-upnp-org:device-1-0"><device><deviceType>x</deviceType><serviceList><service><serviceType>%s</serviceType><controlURL>%s</controlURL></service></serviceList></device></root>`,
			svcType, ctlURL.Load())
	}))
	defer desc.Close()
	load := func() []IGDClient {
		u, _ := url.Parse(desc.URL + "/d.xml")
		cs, err := internetgateway1.NewWANIPConnection1ClientsByURLCtx(context.Background(), u)
		if err != nil {
			t.Fatal(err)
		}
		return wrap(cs)
	}
	ctlURL.Store("http://127.0.0.1:9/ctl") // same IP, other port; never requested
	cs := load()
	if len(cs) != 1 {
		t.Fatalf("%d clients, want 1", len(cs))
	}
	if cs[0].Router != netip.MustParseAddr("127.0.0.1") {
		t.Fatalf("router %v", cs[0].Router)
	}
	ctlURL.Store("http://127.0.0.2:9/ctl")
	if cs := load(); len(cs) != 0 {
		t.Fatalf("a control URL on another IP was kept: %d", len(cs))
	}
	ctlURL.Store("http://localhost:1/ctl") // a name
	if cs := load(); len(cs) != 0 {
		t.Fatal("a control URL with a host name was kept")
	}
}

// The SSRF the audit found: the device description redirects to a host the
// device chose, and the control URL points at it. Nothing may reach it.
func TestUPnPDeviceCannotAimUsAtAnotherHost(t *testing.T) {
	allowLoopback(t)
	var hits atomic.Int64
	victim := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer victim.Close()
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redir.xml" {
			http.Redirect(w, r, victim.URL+"/admin?do=reboot", http.StatusFound)
			return
		}
		fmt.Fprintf(w, `<?xml version="1.0"?><root xmlns="urn:schemas-upnp-org:device-1-0"><device><deviceType>x</deviceType><serviceList><service><serviceType>%s</serviceType><controlURL>http://127.0.0.2:%s/api</controlURL></service></serviceList></device></root>`,
			svcType, strings.Split(victim.URL, ":")[2])
	}))
	defer evil.Close()
	u, _ := url.Parse(evil.URL + "/redir.xml")
	if _, err := goupnp.DeviceByURLCtx(context.Background(), u); err == nil {
		t.Fatal("redirected description accepted")
	}
	u, _ = url.Parse(evil.URL + "/d.xml")
	cs, err := internetgateway1.NewWANIPConnection1ClientsByURLCtx(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	if got := wrap(cs); len(got) != 0 {
		t.Fatal("client with a foreign control URL kept")
	}
	if hits.Load() != 0 {
		t.Fatalf("%d requests reached the host the device chose", hits.Load())
	}
}

func TestPlausibleExternal(t *testing.T) {
	for _, s := range []string{"203.0.113.7", "10.1.2.3", "100.64.1.1", "192.168.0.2", "2001:db8::1", "::ffff:198.51.100.1"} {
		if !plausibleExternal(netip.MustParseAddr(s)) {
			t.Errorf("%s refused", s)
		}
	}
	for _, s := range []string{"0.0.0.0", "::", "127.0.0.1", "::1", "224.0.0.1", "ff02::1", "255.255.255.255", "169.254.9.9", "fe80::1"} {
		if plausibleExternal(netip.MustParseAddr(s)) {
			t.Errorf("%s accepted", s)
		}
	}
	if plausibleExternal(netip.Addr{}) {
		t.Error("invalid accepted")
	}
}

func TestImplausibleExternalAddressIsRefused(t *testing.T) {
	for _, bad := range []string{"169.254.1.1", "224.0.0.1", "255.255.255.255", "127.0.0.1", "0.0.0.0"} {
		t.Run("UPnP "+bad, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				igd := newFakeIGD(t)
				igd.extIP = bad
				if _, err := MapUDP(t.Context(), 7788, testCfg(t, nil, igd)); err == nil {
					t.Fatal("mapped")
				}
				if a, _ := igd.count(); len(a) != 0 {
					t.Fatal("a mapping was requested from a router with no usable address")
				}
			})
		})
		for _, mode := range []string{"pcp", "natpmp"} {
			t.Run(mode+" "+bad, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					gw := newFakeGW(t, mode)
					gw.extIP = netip.MustParseAddr(bad)
					cfg := testCfg(t, gw, nil)
					if _, err := MapUDP(t.Context(), 7788, cfg); err == nil {
						t.Fatal("mapped")
					}
				})
			})
		}
	}
	t.Run("CGNAT and private are kept for the CGNAT message", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			for _, ok := range []string{"100.64.3.3", "10.0.0.2"} {
				gw := newFakeGW(t, "pcp")
				gw.extIP = netip.MustParseAddr(ok)
				m, err := MapUDP(t.Context(), 7788, testCfg(t, gw, nil))
				if err != nil {
					t.Fatal(ok, err)
				}
				m.Close()
			}
		})
	})
}

// ---- candidates and the overall deadline ----

type stubIGD struct {
	IGD
	touched *atomic.Int64
	block   bool
}

func (s stubIGD) GetExternalIPAddressCtx(ctx context.Context) (string, error) {
	s.touched.Add(1)
	if s.block {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return "", errors.New("down")
}

func stubClient(router string, touched *atomic.Int64, block bool) IGDClient {
	return IGDClient{IGD: stubIGD{touched: touched, block: block}, Local: netip.MustParseAddr("192.168.1.20"),
		Router: netip.MustParseAddr(router), Key: router}
}

func TestCandidatesAreOrderedAndCapped(t *testing.T) {
	var n atomic.Int64
	var cs []IGDClient
	for i := 1; i <= 7; i++ {
		cs = append(cs, stubClient(fmt.Sprintf("192.168.1.%d", 10+i), &n, false))
	}
	got := candidates(cs, netip.MustParseAddr("192.168.1.16"))
	if len(got) != 4 || got[0].Key != "192.168.1.16" || got[1].Key != "192.168.1.11" {
		t.Fatalf("%v", keys(got))
	}
	if got := candidates(cs, netip.Addr{}); len(got) != 4 || got[0].Key != "192.168.1.11" {
		t.Fatalf("no gateway: %v", keys(got))
	}
	cs[0].Local = netip.Addr{}
	if got := candidates(cs, netip.Addr{}); got[0].Key != "192.168.1.12" {
		t.Fatalf("client without a local address kept: %v", keys(got))
	}
}

func keys(cs []IGDClient) (k []string) {
	for _, c := range cs {
		k = append(k, c.Key)
	}
	return
}

func TestMapUDPTriesAtMostFourGateways(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int64
		cfg := testCfg(t, nil, nil)
		cfg.UPnPSearch = func(context.Context) []IGDClient {
			var cs []IGDClient
			for i := 0; i < 9; i++ {
				cs = append(cs, stubClient(fmt.Sprintf("192.168.1.%d", 10+i), &n, false))
			}
			return cs
		}
		if _, err := MapUDP(t.Context(), 7788, cfg); err == nil {
			t.Fatal("mapped")
		}
		if n.Load() != 4 {
			t.Fatalf("%d gateways tried, want 4", n.Load())
		}
	})
}

func TestMapUDPHasAnOverallDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int64
		cfg := testCfg(t, nil, nil)
		cfg.Timing.OpTimeout = 30 * time.Second // each try alone would take longer than the whole
		cfg.UPnPSearch = func(context.Context) []IGDClient {
			return []IGDClient{stubClient("192.168.1.1", &n, true), stubClient("192.168.1.2", &n, true)}
		}
		start := time.Now()
		_, err := MapUDP(t.Context(), 7788, cfg)
		if err == nil || time.Since(start) != 20*time.Second { // the default MapTimeout
			t.Fatalf("took %v, err %v", time.Since(start), err)
		}
		if n.Load() != 1 {
			t.Fatalf("%d gateways tried after the deadline", n.Load())
		}
		// The caller's own cancellation is still reported as it is.
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := MapUDP(ctx, 7788, cfg); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled: %v", err)
		}
	})
}

func TestMapTimeoutDefault(t *testing.T) {
	if got := (Timing{}).norm().MapTimeout; got != 20*time.Second {
		t.Fatal(got)
	}
	if got := (Timing{}).norm().MinRenew; got != 30*time.Second {
		t.Fatal(got)
	}
}

// ---- lease ----

func TestLeaseNeverExceedsWhatWeAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "pcp")
		gw.lifetime = 4_000_000_000 // a router that grants "forever"
		cfg := testCfg(t, gw, nil)
		var asked []time.Duration
		cfg.Timing.RenewAfter = func(l time.Duration) time.Duration { asked = append(asked, l); return l / 2 }
		m, err := MapUDP(t.Context(), 7788, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		sleep(30*time.Minute + time.Second)
		if n := gw.packetCount(); n != 2 {
			t.Fatalf("%d requests after half of the hour we asked for, want 2", n)
		}
		if want := []time.Duration{time.Hour, time.Hour}; !slices.Equal(asked, want) {
			t.Fatalf("planned with leases of %v, want %v", asked, want)
		}
	})
}

func TestRenewalIsNeverFasterThanMinRenew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "pcp")
		cfg := testCfg(t, gw, nil)
		cfg.Timing.RenewAfter = func(time.Duration) time.Duration { return time.Millisecond } // a router granting next to nothing
		m, err := MapUDP(t.Context(), 7788, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		sleep(30*time.Second - time.Millisecond) // the default MinRenew
		if n := gw.packetCount(); n != 1 {
			t.Fatalf("%d packets: renewed before MinRenew", n)
		}
		sleep(2 * time.Millisecond)
		if n := gw.packetCount(); n != 2 {
			t.Fatalf("%d packets, want the renewal after MinRenew", n)
		}
	})
}

// ---- silence keeps the record ----

func TestSilentGatewayKeepsTheRecordButDoesNotPileUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "silent")
		cfg := testCfg(t, gw, nil)
		for i := 0; i < 4; i++ {
			start := time.Now()
			CleanStale(t.Context(), cfg)
			if _, err := MapUDP(t.Context(), 7788, cfg); !errors.Is(err, ErrNoGateway) {
				t.Fatal(err)
			}
			// PCP and then NAT-PMP, three tries each (250, 500, 1000 ms), and from
			// the second start on the two stale tries first, nothing more.
			want := 3500 * time.Millisecond
			if i > 0 {
				want += 750 * time.Millisecond
			}
			if d := time.Since(start); d != want {
				t.Fatalf("start %d took %v, want %v", i, d, want)
			}
			es := newStore(cfg.StorePath).All()
			if len(es) != 1 { // the PCP try; NAT-PMP writes none before its address answer
				t.Fatalf("start %d: %d records, want just the one PCP record: %+v", i, len(es), es)
			}
		}
	})
}

func TestStaleSilentRecordIsDroppedOnlyWhenOlderThanTheLease(t *testing.T) {
	for _, mode := range []string{"PCP", "NAT-PMP"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				gw := newFakeGW(t, "silent")
				cfg := testCfg(t, gw, nil)
				cfg.Timing.Lease = 30 * time.Minute
				rec := Entry{Method: mode, Control: gw.ap.Addr().String(), Proto: "UDP", ExternalPort: 7788,
					InternalPort: 7788, InternalAddr: "127.0.0.1", Nonce: strings.Repeat("ab", 12), At: time.Now().Unix() - 60}
				s := newStore(cfg.StorePath)
				_ = s.Put(rec)
				CleanStale(t.Context(), cfg)
				if len(s.All()) != 1 {
					t.Fatal("a young record was dropped on silence")
				}
				rec.At = time.Now().Add(-31 * time.Minute).Unix()
				_ = s.Put(rec)
				CleanStale(t.Context(), cfg)
				if len(s.All()) != 0 {
					t.Fatal("an old record was kept")
				}
			})
		})
	}
}

func TestCancelledMapKeepsTheRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "silent")
		cfg := testCfg(t, gw, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		start := time.Now()
		if _, err := MapUDP(ctx, 7788, cfg); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		// The exchange looks for a cancellation at least every 200 ms.
		if d := time.Since(start); d > 200*time.Millisecond {
			t.Fatalf("returned after %v", d)
		}
		if len(newStore(cfg.StorePath).All()) == 0 {
			t.Fatal("record dropped after a cancelled request")
		}
	})
}

// ---- a permanent entry on an address that moved ----

func TestStalePermanentEntryOfOursIsRemovedEvenOnAMovedAddress(t *testing.T) {
	setup := func(t *testing.T, permanent bool, desc string) (*fakeIGD, MapConfig) {
		igd := newFakeIGD(t)
		cfg := testCfg(t, nil, igd)
		cfg.LocalAddrs = func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("192.0.2.9")} }
		cl := igd.client("127.0.0.1")
		_ = newStore(cfg.StorePath).Put(Entry{Method: "UPnP", Control: cl.Key, Proto: "UDP", ExternalPort: 7788,
			InternalPort: 7788, InternalAddr: "127.0.0.1", Permanent: permanent})
		igd.set(7788, fakeMapping{internalPort: 7788, client: "127.0.0.1", desc: desc})
		return igd, cfg
	}
	t.Run("permanent, our description: deleted", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			igd, cfg := setup(t, true, "SquadVoice")
			CleanStale(t.Context(), cfg)
			if _, ok := igd.mapping(7788); ok {
				t.Fatal("a permanent mapping of ours is still open")
			}
			if s := readStore(t, cfg.StorePath); s != "" {
				t.Fatalf("record kept: %s", s)
			}
		})
	})
	t.Run("permanent, another description: untouched", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			igd, cfg := setup(t, true, "Their game")
			CleanStale(t.Context(), cfg)
			if _, ok := igd.mapping(7788); !ok {
				t.Fatal("deleted an entry that is not ours")
			}
		})
	})
	t.Run("not permanent: untouched, it ends with its lease", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			igd, cfg := setup(t, false, "SquadVoice")
			CleanStale(t.Context(), cfg)
			if _, ok := igd.mapping(7788); !ok {
				t.Fatal("deleted a leased entry on an address that is not ours")
			}
		})
	})
}
