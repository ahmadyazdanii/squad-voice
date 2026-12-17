package relay_test

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaywire"
)

// lossyProxy sits between a client and a relay. It passes the first datagram
// the relay sends (the handshake Response) and then drops everything the relay
// sends for the given time.
func lossyProxy(t *testing.T, relay netip.AddrPort, blackout time.Duration) netip.AddrPort {
	t.Helper()
	front, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	up, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { front.Close(); up.Close() })
	var (
		mu     sync.Mutex
		client netip.AddrPort
		first  time.Time
	)
	go func() {
		b := make([]byte, 2048)
		for {
			n, from, err := front.ReadFromUDPAddrPort(b)
			if err != nil {
				return
			}
			mu.Lock()
			client = from
			mu.Unlock()
			_, _ = up.WriteToUDPAddrPort(b[:n], relay)
		}
	}()
	go func() {
		b := make([]byte, 2048)
		for {
			n, _, err := up.ReadFromUDPAddrPort(b)
			if err != nil {
				return
			}
			mu.Lock()
			to, now := client, time.Now()
			drop := false
			if first.IsZero() {
				first = now // the Response
			} else {
				drop = now.Sub(first) < blackout
			}
			mu.Unlock()
			if !drop {
				_, _ = front.WriteToUDPAddrPort(b[:n], to)
			}
		}
	}()
	return front.LocalAddr().(*net.UDPAddr).AddrPort()
}

// The claim session says the claim again every 300 ms until it is answered. If
// the answer was lost, the next ask is answered again: the owner is not turned
// away, and nothing changes in the relay.
func TestClaimSurvivesALostAnswer(t *testing.T) {
	t.Parallel()
	r := relaytest.New(t, relaytest.Options{})
	o := relaytest.NewOwner(t)
	px := lossyProxy(t, r.Addr.Candidates[0], 1500*time.Millisecond)
	a := relaywire.Address{Key: r.Addr.Key, Candidates: []netip.AddrPort{px}}
	cfg := relaytest.Patient(relayctl.DialConfig{Relay: &a, Key: o.Device.Key, PingEvery: 100 * time.Millisecond})
	c, err := relayctl.Claim(context.Background(), cfg, r.ClaimCode, o.Sign, o.Room)
	if err != nil {
		t.Fatalf("claim with a lost answer: %v", err)
	}
	t.Cleanup(c.Abandon)
	got, ok := r.Srv().RelayOwner()
	if !ok || got.X25519 != o.Key.Public || got.Ed25519 != [32]byte(o.ID.Ed25519) || got.Room != [8]byte(o.Room) {
		t.Fatal("the relay does not have this owner")
	}
}
