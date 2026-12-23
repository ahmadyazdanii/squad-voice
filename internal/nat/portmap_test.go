package nat

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// ---- UPnP ----

func TestUPnPMapsAndRemoves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		igd := newFakeIGD(t)
		cfg := testCfg(t, nil, igd)
		// The record must exist before the router is asked.
		igd.onAdd = func() {
			if !strings.Contains(readStore(t, cfg.StorePath), `"externalPort": 7788`) {
				t.Error("the mapping was requested before it was written to portmap.json")
			}
		}
		m, err := MapUDP(t.Context(), 7788, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if m.Method() != MethodUPnP || m.External() != netip.MustParseAddrPort("203.0.113.7:7788") {
			t.Fatal(m.Method(), m.External())
		}
		got, ok := igd.mapping(7788)
		if !ok || got.desc != "SquadVoice" || got.client != "127.0.0.1" || got.internalPort != 7788 {
			t.Fatalf("%+v %v", got, ok)
		}
		m.Close()
		if _, ok := igd.mapping(7788); ok {
			t.Fatal("mapping not removed")
		}
		if s := readStore(t, cfg.StorePath); s != "" {
			t.Fatalf("record not forgotten: %s", s)
		}
		adds, _ := igd.count()
		for _, l := range adds {
			if l == 0 {
				t.Fatal("a permanent lease was requested without error 725")
			}
		}
	})
}

func TestUPnPPermanentLeaseOnlyAfter725(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		igd := newFakeIGD(t)
		igd.onlyPerm = true
		m, err := MapUDP(t.Context(), 7788, testCfg(t, nil, igd))
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		adds, _ := igd.count()
		if len(adds) != 2 || adds[0] == 0 || adds[1] != 0 {
			t.Fatalf("leases asked: %v", adds)
		}
		if got, _ := igd.mapping(7788); got.lease != 0 {
			t.Fatalf("%+v", got)
		}
	})
}

func TestUPnPOtherErrorsAreReturned(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, code := range []int{501, 402, 724, 729} {
			igd := newFakeIGD(t)
			igd.failAll = code
			_, err := MapUDP(t.Context(), 7788, testCfg(t, nil, igd))
			if err == nil {
				t.Fatal(code, "mapped")
			}
			adds, _ := igd.count()
			if len(adds) != 1 || adds[0] == 0 {
				t.Fatalf("code %d: leases asked %v (no second try, no permanent lease)", code, adds)
			}
		}
	})
}

func TestUPnPNeverTakesAnotherDevicesPort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		igd := newFakeIGD(t)
		other := fakeMapping{internalPort: 7788, client: "192.0.2.50", desc: "Their game", lease: 0}
		igd.set(7788, other)
		// Same internal client but another port: also not ours.
		igd.set(7789, fakeMapping{internalPort: 9999, client: "127.0.0.1", desc: "x"})
		cfg := testCfg(t, nil, igd)
		m, err := MapUDP(t.Context(), 7788, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if m.External().Port() != 7790 {
			t.Fatalf("got %v, want the next free port 7790", m.External())
		}
		if got, _ := igd.mapping(7788); got != other {
			t.Fatalf("their mapping changed: %+v", got)
		}
		m.Close()
		if got, ok := igd.mapping(7788); !ok || got != other {
			t.Fatal("their mapping was deleted")
		}
		if _, ok := igd.mapping(7790); ok {
			t.Fatal("ours was not removed")
		}
	})
}

func TestUPnPOwnPortIsReused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		igd := newFakeIGD(t)
		igd.set(7788, fakeMapping{internalPort: 7788, client: "127.0.0.1", desc: "SquadVoice", lease: 10})
		m, err := MapUDP(t.Context(), 7788, testCfg(t, nil, igd))
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		if m.External().Port() != 7788 {
			t.Fatal(m.External())
		}
	})
}

func TestUPnPRouterWithoutQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		igd := newFakeIGD(t)
		igd.noQuery = true
		igd.set(7788, fakeMapping{internalPort: 7788, client: "192.0.2.50", desc: "Theirs"})
		m, err := MapUDP(t.Context(), 7788, testCfg(t, nil, igd))
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		// The router said 718 for the taken port: treated as taken, next port.
		if m.External().Port() != 7789 {
			t.Fatal(m.External())
		}
		if got, _ := igd.mapping(7788); got.client != "192.0.2.50" {
			t.Fatal("their mapping changed")
		}
	})
}

func TestUPnPDifferentExternalPortIsReported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		igd := newFakeIGD(t)
		igd.set(7788, fakeMapping{internalPort: 1, client: "192.0.2.50"})
		m, err := MapUDP(t.Context(), 7788, testCfg(t, nil, igd))
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		if ext := m.External(); ext.Port() == 7788 || ext.Addr().String() != "203.0.113.7" {
			t.Fatal(ext)
		}
	})
}

// ---- stale mappings ----

func TestStaleMappingRemovedAfterCrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		igd := newFakeIGD(t)
		cfg := testCfg(t, nil, igd)
		m, err := MapUDP(t.Context(), 7788, cfg)
		if err != nil {
			t.Fatal(err)
		}
		// "Crash": the process is gone without Close; the renewal goroutine of
		// this test process is stopped without touching the router.
		m.cancel()
		<-m.done
		if _, ok := igd.mapping(7788); !ok || readStore(t, cfg.StorePath) == "" {
			t.Fatal("setup")
		}
		CleanStale(t.Context(), testCfg2(cfg))
		if _, ok := igd.mapping(7788); ok {
			t.Fatal("leftover mapping still there")
		}
		if s := readStore(t, cfg.StorePath); s != "" {
			t.Fatalf("record kept: %s", s)
		}
	})
}

// testCfg2 is the same config as a new process would build (a new store value).
func testCfg2(c MapConfig) MapConfig { c.st = nil; return c }

func TestStaleMappingNotOursIsKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		igd := newFakeIGD(t)
		cfg := testCfg(t, nil, igd)
		cl := igd.client("127.0.0.1")
		rec := Entry{Method: "UPnP", Control: cl.Key, Proto: "UDP", ExternalPort: 7788, InternalPort: 7788, InternalAddr: "127.0.0.1"}
		if err := newStore(cfg.StorePath).Put(rec); err != nil {
			t.Fatal(err)
		}
		// Meanwhile another device took the port.
		theirs := fakeMapping{internalPort: 7788, client: "192.0.2.50", desc: "Theirs"}
		igd.set(7788, theirs)
		CleanStale(t.Context(), cfg)
		if got, ok := igd.mapping(7788); !ok || got != theirs {
			t.Fatal("another device's mapping was touched")
		}
		if _, d := igd.count(); d != 0 {
			t.Fatal("a delete was sent")
		}
		if s := readStore(t, cfg.StorePath); s != "" {
			t.Fatalf("record should be dropped: %s", s)
		}
	})
}

func TestStaleMappingOnAddressThatIsNotHereAnymore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		igd := newFakeIGD(t)
		cfg := testCfg(t, nil, igd)
		cfg.LocalAddrs = func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("192.0.2.9")} }
		cl := igd.client("127.0.0.1")
		_ = newStore(cfg.StorePath).Put(Entry{Method: "UPnP", Control: cl.Key, Proto: "UDP", ExternalPort: 7788, InternalPort: 7788, InternalAddr: "127.0.0.1"})
		igd.set(7788, fakeMapping{internalPort: 7788, client: "127.0.0.1"})
		CleanStale(t.Context(), cfg)
		if _, ok := igd.mapping(7788); !ok {
			t.Fatal("deleted a mapping that points to an address this PC no longer has")
		}
	})
}

func TestStaleUnverifiableIsNotDeleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		igd := newFakeIGD(t)
		igd.noQuery = true
		cfg := testCfg(t, nil, igd)
		cl := igd.client("127.0.0.1")
		_ = newStore(cfg.StorePath).Put(Entry{Method: "UPnP", Control: cl.Key, Proto: "UDP", ExternalPort: 7788, InternalPort: 7788, InternalAddr: "127.0.0.1"})
		igd.set(7788, fakeMapping{internalPort: 7788, client: "127.0.0.1"})
		CleanStale(t.Context(), cfg)
		if _, ok := igd.mapping(7788); !ok {
			t.Fatal("deleted a mapping that could not be checked")
		}
	})
}

func TestCleanStaleWithNothingRecordedSendsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "pcp")
		igd := newFakeIGD(t)
		searched := false
		cfg := testCfg(t, gw, igd)
		cfg.UPnPSearch = func(context.Context) []IGDClient { searched = true; return nil }
		CleanStale(t.Context(), cfg)
		time.Sleep(time.Minute)
		synctest.Wait()
		if gw.packetCount() != 0 || searched {
			t.Fatal("something was sent")
		}
	})
}

func TestStalePCPRemovedWithItsNonce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "pcp")
		cfg := testCfg(t, gw, nil)
		m, err := MapUDP(t.Context(), 7788, cfg)
		if err != nil {
			t.Fatal(err)
		}
		m.cancel()
		<-m.done
		if len(gw.pcpMaps()) != 1 {
			t.Fatal("setup")
		}
		CleanStale(t.Context(), testCfg2(cfg))
		if len(gw.pcpMaps()) != 0 {
			t.Fatal("PCP leftover not removed")
		}
		if s := readStore(t, cfg.StorePath); s != "" {
			t.Fatal(s)
		}
	})
}

func TestStalePMPRemoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "natpmp")
		cfg := testCfg(t, gw, nil)
		m, err := MapUDP(t.Context(), 7788, cfg)
		if err != nil {
			t.Fatal(err)
		}
		m.cancel()
		<-m.done
		if len(gw.pmpMaps()) != 1 {
			t.Fatal("setup")
		}
		CleanStale(t.Context(), testCfg2(cfg))
		if len(gw.pmpMaps()) != 0 {
			t.Fatal("NAT-PMP leftover not removed")
		}
	})
}

func TestStaleOnAnotherNetworkIsKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "pcp")
		cfg := testCfg(t, gw, nil)
		_ = newStore(cfg.StorePath).Put(Entry{Method: "PCP", Control: "192.0.2.77", Proto: "UDP", ExternalPort: 7788, InternalPort: 7788, InternalAddr: "127.0.0.1", Nonce: "000000000000000000000000"})
		CleanStale(t.Context(), cfg)
		if gw.packetCount() != 0 {
			t.Fatal("sent to a gateway the record is not about")
		}
		if readStore(t, cfg.StorePath) == "" {
			t.Fatal("record dropped though its router was not seen")
		}
	})
}

// ---- PCP and NAT-PMP ----

func TestPCPMapsRenewsAndDeletes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "pcp")
		gw.noise = true
		gw.assign = 9100
		igd := newFakeIGD(t)
		cfg := testCfg(t, gw, igd)
		m, err := MapUDP(t.Context(), 7788, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if m.Method() != MethodPCP || m.External() != netip.MustParseAddrPort("203.0.113.7:9100") {
			t.Fatal(m.Method(), m.External())
		}
		// Exactly one mapping: UPnP was only searched, never mapped.
		if adds, _ := igd.count(); len(adds) != 0 {
			t.Fatal("UPnP mapped as well as PCP")
		}
		// The renewal, at half of the hour, keeps the same nonce.
		if n := gw.packetCount(); n != 1 {
			t.Fatalf("%d requests to map", n)
		}
		time.Sleep(time.Hour + time.Second)
		synctest.Wait()
		if n := gw.packetCount(); n != 3 {
			t.Fatalf("%d requests after two half leases, want 3", n)
		}
		if n := len(gw.pcpMaps()); n != 1 {
			t.Fatalf("%d mappings", n)
		}
		m.Close()
		if len(gw.pcpMaps()) != 0 {
			t.Fatal("not deleted on Close")
		}
		if gw.removed != 1 {
			t.Fatalf("removed %d", gw.removed)
		}
		// The last request on the wire has lifetime 0.
		last := gw.lastReq[len(gw.lastReq)-1]
		if len(last) != 60 || last[4]|last[5]|last[6]|last[7] != 0 {
			t.Fatalf("last request %x", last)
		}
	})
}

func TestPCPRespectsGrantedLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "pcp")
		gw.lifetime = 600 // the grant (10 min) is shorter than the hour we ask for
		cfg := testCfg(t, gw, nil)
		var renewAt time.Duration
		cfg.Timing.RenewAfter = func(l time.Duration) time.Duration { renewAt = l; return l / 2 }
		m, err := MapUDP(t.Context(), 7788, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		time.Sleep(5*time.Minute - time.Second)
		synctest.Wait()
		if n := gw.packetCount(); n != 1 {
			t.Fatalf("%d requests before half of the granted lifetime", n)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if n := gw.packetCount(); n != 2 {
			t.Fatalf("%d requests after half of the granted lifetime, want the renewal", n)
		}
		if renewAt != 10*time.Minute {
			t.Fatalf("scheduled from a lease of %v, want the 10 min the gateway gave", renewAt)
		}
	})
}

func TestPCPIgnoresSpoofedAndWrongNonce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "pcp")
		gw.noise = true
		m, err := MapUDP(t.Context(), 7788, testCfg(t, gw, nil))
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		if m.External().Port() != 7788 { // the spoofed answer said 6666
			t.Fatal(m.External())
		}
	})
}

func TestFallbackToNATPMPOnUnsuppVersion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// "natpmp": answers PCP in NAT-PMP format; "unsupp": answers PCP with the
		// UNSUPP_VERSION result. Both speak NAT-PMP.
		for _, mode := range []string{"natpmp", "unsupp"} {
			gw := newFakeGW(t, mode)
			m, err := MapUDP(t.Context(), 7788, testCfg(t, gw, nil))
			if err != nil {
				t.Fatal(mode, err)
			}
			if m.Method() != MethodNATPMP || m.External() != netip.MustParseAddrPort("203.0.113.7:7788") {
				t.Fatal(mode, m.Method(), m.External())
			}
			if len(gw.pmpMaps()) != 1 {
				t.Fatal("no NAT-PMP mapping")
			}
			m.Close()
			if len(gw.pmpMaps()) != 0 {
				t.Fatal("NAT-PMP mapping not removed on Close")
			}
		}
	})
}

func TestPCPRefusedIsReturnedNotRetriedAsUPnP(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "pcp")
		gw.refuse = 2 // NOT_AUTHORIZED
		_, err := MapUDP(t.Context(), 7788, testCfg(t, gw, nil))
		var pe pcpError
		if !errors.As(err, &pe) || pe.code != 2 {
			t.Fatal(err)
		}
		if len(gw.pcpMaps()) != 0 {
			t.Fatal("mapping exists")
		}
	})
}

func TestSilentGatewayFallsBackToUPnPWithOneMapping(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "silent")
		igd := newFakeIGD(t)
		m, err := MapUDP(t.Context(), 7788, testCfg(t, gw, igd))
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		if m.Method() != MethodUPnP {
			t.Fatal(m.Method())
		}
		if len(gw.pcpMaps())+len(gw.pmpMaps()) != 0 {
			t.Fatal("two mappings")
		}
	})
}

func TestNothingAnswersIsNoGateway(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "silent")
		_, err := MapUDP(t.Context(), 7788, testCfg(t, gw, nil))
		if !errors.Is(err, ErrNoGateway) {
			t.Fatal(err)
		}
	})
}

// ---- renewal ----

// sleep lets d pass and waits until everything is blocked again.
func sleep(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func TestRenewalFailsWarnsThenRepairs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		igd := newFakeIGD(t)
		m, err := MapUDP(t.Context(), 7788, testCfg(t, nil, igd))
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		setDown := func(v bool) {
			igd.mu.Lock()
			igd.down = v
			igd.mu.Unlock()
		}
		setDown(true)
		sleep(30*time.Minute - time.Second)
		if m.Warning() {
			t.Fatal("warning before the renewal was due")
		}
		sleep(2 * time.Second) // the renewal at half of the lease fails
		if !m.Warning() {
			t.Fatal("no warning")
		}
		if m.Lost() {
			t.Fatal("lost before the lease ran out")
		}
		setDown(false)
		sleep(time.Minute - 2*time.Second)
		if !m.Warning() {
			t.Fatal("repaired before the retry")
		}
		sleep(2 * time.Second) // the retry, a minute after the failure
		if m.Warning() {
			t.Fatal("not repaired")
		}
		if m.Lost() {
			t.Fatal("lost")
		}
	})
}

func TestRenewalLostWhenLeaseRunsOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "pcp")
		m, err := MapUDP(t.Context(), 7788, testCfg(t, gw, nil))
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		gw.setMode("silent")
		// The last attempt starts when the hour is over and gives up after the
		// three tries: 250, 500 and 1000 ms.
		sleep(time.Hour + 1700*time.Millisecond)
		if m.Lost() {
			t.Fatal("lost while the last attempt was still waiting")
		}
		sleep(100 * time.Millisecond)
		if !m.Lost() {
			t.Fatal("not lost after the lease ran out")
		}
		if !m.Warning() {
			t.Fatal("lost without a warning")
		}
		select {
		case <-m.Changed():
		default:
			t.Fatal("no change signalled")
		}
	})
}

func TestRenewalFollowsExternalPortChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "pcp")
		m, err := MapUDP(t.Context(), 7788, testCfg(t, gw, nil))
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		gw.mu.Lock()
		gw.assign = 9200
		gw.mu.Unlock()
		sleep(30*time.Minute - time.Second)
		if p := m.External().Port(); p != 7788 {
			t.Fatalf("port %d before the renewal", p)
		}
		sleep(2 * time.Second)
		if p := m.External().Port(); p != 9200 {
			t.Fatalf("port %d after the renewal, want 9200", p)
		}
	})
}

// ---- store ----

func TestStoreFile(t *testing.T) {
	path := t.TempDir() + "/sub/portmap.json"
	s := newStore(path)
	e := Entry{Method: "UPnP", Control: "k", Proto: "UDP", ExternalPort: 1, InternalPort: 2, InternalAddr: "127.0.0.1"}
	if err := s.Put(e); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(e); err != nil || len(s.All()) != 1 {
		t.Fatal("duplicate", err)
	}
	if st, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if st.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatalf("mode %v", st.Mode())
	}
	old := e
	old.ExternalPort, old.At = 9, time.Now().Add(-maxEntryAge-time.Hour).Unix()
	_ = s.Put(old)
	if got := s.All(); len(got) != 1 || got[0].ExternalPort != 1 {
		t.Fatalf("old entry kept: %+v", got)
	}
	s.Remove(e)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("empty store file should be removed")
	}
	var nilStore *store
	if nilStore.Put(e) != nil || nilStore.All() != nil {
		t.Fatal("nil store")
	}
	os.WriteFile(path, []byte("{not json"), 0o600)
	if len(s.All()) != 0 {
		t.Fatal("garbage")
	}
}
