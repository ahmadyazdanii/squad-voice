package nat

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"
)

// The provider gives the router a new address while we host: the mapping must
// report it, or new invites would carry the old one.
func TestRenewalFollowsExternalAddressChange(t *testing.T) {
	want := netip.MustParseAddr("198.51.100.23")
	t.Run("UPnP", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			igd := newFakeIGD(t)
			m, err := MapUDP(t.Context(), 7788, testCfg(t, nil, igd))
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			igd.mu.Lock()
			igd.extIP = want.String()
			igd.mu.Unlock()
			sleep(30*time.Minute + time.Second) // the renewal
			if got := m.External().Addr(); got != want {
				t.Fatalf("external address %v, want %v", got, want)
			}
			// A router whose line is down for a moment does not erase it.
			igd.mu.Lock()
			igd.extIP = "0.0.0.0"
			igd.mu.Unlock()
			sleep(30 * time.Minute) // the next one
			if adds, _ := igd.count(); len(adds) != 3 {
				t.Fatalf("%d adds, want the map and two renewals", len(adds))
			}
			if got := m.External().Addr(); got != want {
				t.Fatalf("external address %v after the line went down", got)
			}
		})
	})
	for _, mode := range []string{"natpmp", "pcp"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				gw := newFakeGW(t, mode)
				m, err := MapUDP(t.Context(), 7788, testCfg(t, gw, nil))
				if err != nil {
					t.Fatal(err)
				}
				defer m.Close()
				gw.mu.Lock()
				gw.extIP = want
				gw.mu.Unlock()
				sleep(30*time.Minute + time.Second)
				if got := m.External().Addr(); got != want {
					t.Fatalf("external address %v, want %v", got, want)
				}
			})
		})
	}
}

func TestRecordFollowsTheExternalPort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw := newFakeGW(t, "pcp")
		cfg := testCfg(t, gw, nil)
		m, err := MapUDP(t.Context(), 7788, cfg)
		if err != nil {
			t.Fatal(err)
		}
		gw.mu.Lock()
		gw.assign = 9200
		gw.mu.Unlock()
		sleep(30*time.Minute + time.Second) // the renewal
		if p := m.External().Port(); p != 9200 {
			t.Fatalf("port %d after the renewal, want 9200", p)
		}
		es := newStore(cfg.StorePath).All()
		if len(es) != 1 || es[0].ExternalPort != 9200 {
			t.Fatalf("records %+v, want one with port 9200", es)
		}
		m.Close()
		if es := newStore(cfg.StorePath).All(); len(es) != 0 {
			t.Fatalf("records left after the delete was confirmed: %+v", es)
		}
	})
}

func TestStaleUnverifiablePermanentKeepsItsRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, permanent := range []bool{false, true} {
			igd := newFakeIGD(t)
			igd.noQuery = true
			cfg := testCfg(t, nil, igd)
			_ = newStore(cfg.StorePath).Put(Entry{Method: "UPnP", Control: igd.client("127.0.0.1").Key, Proto: "UDP",
				ExternalPort: 7788, InternalPort: 7788, InternalAddr: "127.0.0.1", Permanent: permanent})
			CleanStale(t.Context(), cfg)
			if kept := len(newStore(cfg.StorePath).All()) == 1; kept != permanent {
				t.Fatalf("permanent %v: record kept %v", permanent, kept)
			}
		}
	})
}

// silentAdd opens the port but its answer never arrives.
type silentAdd struct {
	IGD
	f *fakeIGD
}

func (s silentAdd) AddPortMappingCtx(_ context.Context, _ string, ext uint16, _ string, internal uint16, client string, _ bool, _ string, lease uint32) error {
	s.f.set(ext, fakeMapping{internalPort: internal, client: client, lease: lease})
	return errors.New("timeout")
}

func TestUnansweredUPnPRequestIsCleanedLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		igd := newFakeIGD(t)
		cfg := testCfg(t, nil, igd)
		c := igd.client("127.0.0.1")
		good := cfg.UPnPSearch
		c.IGD = silentAdd{c.IGD, igd}
		cfg.UPnPSearch = func(context.Context) []IGDClient { return []IGDClient{c} }
		if _, err := MapUDP(t.Context(), 7788, cfg); err == nil {
			t.Fatal("mapped without an answer")
		}
		if _, open := igd.mapping(7788); !open {
			t.Fatal("the fake did not open the port")
		}
		cfg.UPnPSearch = good
		CleanStale(t.Context(), cfg)
		if _, open := igd.mapping(7788); open {
			t.Fatal("the port stayed open and nothing remembers it")
		}
	})
}
