package engine

import (
	"testing"
	"time"

	"squadvoice/internal/relay/relaytest"
)

// relayAddr is the SQR1 text of a harness relay.
func relayAddr(t *testing.T, r *relaytest.Relay) string {
	t.Helper()
	a := r.Addr
	s, err := a.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// claimAndHost claims the harness relay with host's app and hosts on it.
func claimAndHost(t *testing.T, r *relaytest.Relay, host *node) RelayView {
	t.Helper()
	v, err := host.e.ClaimRelay(relayAddr(t, r), r.ClaimCode, "Test relay")
	if err != nil {
		t.Fatal(err)
	}
	if err := host.e.HostOnRelay(v.ID); err != nil {
		t.Fatal(err)
	}
	host.waitPhase(PhaseConnected)
	return v
}

// joinRelay joins g with a fresh invite and has the host approve it.
func joinRelay(t *testing.T, host, g *node, remember bool) {
	t.Helper()
	code, err := host.e.CreateInvite(time.Hour, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.e.Join(code); err != nil {
		t.Fatal(err)
	}
	g.waitPhase(PhaseWaiting)
	waitFor(t, "pending", func() bool {
		h := host.e.Snapshot().Host
		return h != nil && len(h.Pending) == 1
	})
	p := host.e.Snapshot().Host.Pending[0]
	if p.SafetyCode == "" || p.SafetyCode != g.e.Snapshot().SafetyCode {
		t.Fatalf("safety codes differ: %q vs %q", p.SafetyCode, g.e.Snapshot().SafetyCode)
	}
	if err := host.e.Allow(p.ID, remember); err != nil {
		t.Fatal(err)
	}
	g.waitPhase(PhaseConnected)
	waitFor(t, "audio streams", func() bool { return g.fac.r() != nil && g.fac.c() != nil && host.fac.r() != nil })
}

func TestRelayClaimHostInviteTalk(t *testing.T) {
	r := relaytest.New(t, relaytest.Options{})
	host := newNode(t, "Alice", nil)
	bob := newNode(t, "Bob", nil)
	claimAndHost(t, r, host)
	if s := host.e.Snapshot(); !s.Hosting || s.HostMode != HostRelay || s.Host == nil || s.Host.Relay == nil {
		t.Fatalf("snapshot %+v", s)
	}
	joinRelay(t, host, bob, true)
	waitFor(t, "roster", func() bool { return len(host.e.Snapshot().Users) == 2 && len(bob.e.Snapshot().Users) == 2 })

	host.fac.c().setAmp(0.3)
	waitFor(t, "Bob hears Alice", func() bool { return bob.fac.r().avg(200*time.Millisecond) > 0.03 })
	host.fac.c().setAmp(0)
	bob.fac.c().setAmp(0.3)
	waitFor(t, "Alice hears Bob", func() bool { return host.fac.r().avg(200*time.Millisecond) > 0.03 })
}
