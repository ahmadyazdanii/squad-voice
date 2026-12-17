package invite

import (
	"crypto/rand"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func sample() *Invite {
	i := &Invite{Candidates: []netip.AddrPort{
		netip.MustParseAddrPort("203.0.113.5:7788"),
		netip.MustParseAddrPort("[2001:db8::1]:7788"),
		netip.MustParseAddrPort("192.168.1.20:7788"),
	}}
	rand.Read(i.HostKey[:])
	rand.Read(i.HostSign[:])
	rand.Read(i.HostDevice[:])
	rand.Read(i.Room[:])
	rand.Read(i.Secret[:])
	return i
}

func TestRoundTripAndSize(t *testing.T) {
	i := sample()
	code, err := i.Encode()
	if err != nil {
		t.Fatal(err)
	}
	raw := fixedLen + 7 + 19 + 7 + 2
	if want := len(Prefix) + (raw*8+4)/5; len(code) != want {
		t.Fatalf("len %d want %d", len(code), want)
	}
	got, err := Decode(code)
	if err != nil {
		t.Fatal(err)
	}
	if got.HostKey != i.HostKey || got.HostSign != i.HostSign || got.HostDevice != i.HostDevice || got.Room != i.Room ||
		got.Secret != i.Secret || len(got.Candidates) != 3 {
		t.Fatal("mismatch")
	}
	for k := range got.Candidates {
		if got.Candidates[k] != i.Candidates[k] {
			t.Fatal(k)
		}
	}
	// tolerant formatting
	body := code[len(Prefix):]
	messy := " sq2-" + strings.ToLower(body[:10]) + " -- " + body[10:20] + "\n" + body[20:] + " "
	if _, err := Decode(messy); err != nil {
		t.Fatal(err)
	}
	if got.ID() != ID(i.Secret) {
		t.Fatal("id")
	}
}

func TestStrictDecode(t *testing.T) {
	// A fixed invite, not a random one: the checksum has 16 bits, so one random
	// invite in a few hundred has a single-character substitution whose checksum
	// still matches (each changed body matches with probability 2^-16). That is
	// what a typo check of 16 bits gives; the keys, not the checksum, are what
	// authenticate the host. With fixed bytes the result is the same every run.
	i := sample()
	for k := range i.HostKey {
		i.HostKey[k], i.HostSign[k], i.HostDevice[k], i.Secret[k] = byte(k+1), byte(3*k+7), byte(5*k+11), byte(7*k+13)
	}
	for k := range i.Room {
		i.Room[k] = byte(11*k + 17)
	}
	code, _ := i.Encode()
	body := code[len(Prefix):]
	bad := []string{"", "SQ1-", "SQ3-" + body, body, Prefix + body[:len(body)-1], Prefix + body + "00", Prefix + "U" + body[1:]}
	for k := 0; k < len(body); k++ { // any single-character substitution breaks checksum or canonical form
		c := body[k]
		r := byte('0')
		if c == '0' {
			r = '1'
		}
		bad = append(bad, Prefix+body[:k]+string(r)+body[k+1:])
	}
	bad = append(bad, Prefix+strings.Repeat("0", 5000))
	for n, s := range bad {
		if _, err := Decode(s); err == nil {
			t.Fatalf("accepted #%d of %d, body %d", n, len(bad), len(body))
		}
	}
	// well-formed checksum but bad structure: build raw bytes by hand
	mk := func(raw []byte) string {
		c := checksum(raw)
		return Prefix + proto32(append(raw, c[:]...))
	}
	base := make([]byte, fixedLen-1) // mode, three keys, room, secret; the count follows
	for i := 1; i < len(base); i++ {
		base[i] = byte(i)
	}
	cases := map[string][]byte{
		"count 0":        append(append([]byte{}, base...), 0),
		"count 9":        append(append([]byte{}, base...), 9, 4, 1, 2, 3, 4, 0, 1),
		"truncated cand": append(append([]byte{}, base...), 1, 4, 1, 2, 3),
		"trailing":       append(append([]byte{}, base...), 1, 4, 1, 2, 3, 4, 0x1E, 0x6C, 0xFF),
		"bad family":     append(append([]byte{}, base...), 1, 5, 1, 2, 3, 4, 0x1E, 0x6C),
		"port zero":      append(append([]byte{}, base...), 1, 4, 1, 2, 3, 4, 0, 0),
		"unspecified":    append(append([]byte{}, base...), 1, 4, 0, 0, 0, 0, 0x1E, 0x6C),
	}
	for name, raw := range cases {
		if _, err := Decode(mk(raw)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	good := append(append([]byte{}, base...), 1, 4, 1, 2, 3, 4, 0x1E, 0x6C)
	if _, err := Decode(mk(good)); err != nil {
		t.Fatal("control case rejected:", err)
	}
}

func TestEncodeLimits(t *testing.T) {
	i := sample()
	i.Candidates = nil
	if _, err := i.Encode(); err == nil {
		t.Fatal("0 candidates")
	}
	for k := 0; k < 9; k++ {
		i.Candidates = append(i.Candidates, netip.MustParseAddrPort("10.0.0.1:1"))
	}
	if _, err := i.Encode(); err == nil {
		t.Fatal("9 candidates")
	}
	i.Candidates = i.Candidates[:8]
	if _, err := i.Encode(); err != nil {
		t.Fatal(err)
	}
	i.Candidates = []netip.AddrPort{netip.MustParseAddrPort("[::ffff:10.0.0.1]:5")}
	c, err := i.Encode()
	if err != nil {
		t.Fatal(err)
	}
	g, _ := Decode(c)
	if !g.Candidates[0].Addr().Is4() {
		t.Fatal("4in6 not normalized")
	}
}

func TestManagerLifecycle(t *testing.T) {
	now := time.Unix(1000, 0)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	adv := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	m := NewManager(clock)
	cands := []netip.AddrPort{netip.MustParseAddrPort("10.0.0.1:7788")}
	host := Invite{HostKey: [32]byte{9}, HostSign: [32]byte{8}, HostDevice: [32]byte{7}}
	code, info, err := m.Create(host, cands, Options{})
	if err != nil {
		t.Fatal(err)
	}
	inv, _ := Decode(code)
	if inv.ID() != info.ID || info.UsesLeft != 1 || info.Expires.Sub(info.Created) != time.Hour {
		t.Fatal("info")
	}
	if c, ok := m.Code(info.ID); !ok || c != code {
		t.Fatal("code")
	}
	a, b := [32]byte{1}, [32]byte{2}
	if s, err := m.Reserve(info.ID, a); err != nil || s != inv.Secret {
		t.Fatal(err)
	}
	if _, err := m.Reserve(info.ID, a); err != nil {
		t.Fatal("same key re-reserve", err)
	}
	if _, err := m.Reserve(info.ID, b); err != ErrReserved {
		t.Fatal("expected reserved", err)
	}
	if !m.List()[0].Reserved {
		t.Fatal("list reserved flag")
	}
	m.Release(info.ID, b) // not the holder: no effect
	if _, err := m.Reserve(info.ID, b); err == nil {
		t.Fatal("release by non-holder worked")
	}
	if err := m.Consume(info.ID, b); err == nil {
		t.Fatal("consume by non-holder")
	}
	if err := m.Consume(info.ID, a); err != nil {
		t.Fatal(err)
	}
	if err := m.Consume(info.ID, a); err == nil {
		t.Fatal("double consume")
	}
	if _, err := m.Reserve(info.ID, b); err != ErrNotFound {
		t.Fatal("used up invite reservable")
	}
	if len(m.List()) != 0 {
		t.Fatal("exhausted invite listed")
	}

	// multi use
	_, i2, _ := m.Create(host, cands, Options{Uses: 2})
	m.Reserve(i2.ID, a)
	m.Consume(i2.ID, a)
	if _, err := m.Reserve(i2.ID, b); err != nil {
		t.Fatal("second use", err)
	}
	m.Release(i2.ID, b)
	m.Release(i2.ID, b)
	// expiry
	adv(time.Hour)
	if _, err := m.Reserve(i2.ID, a); err != ErrNotFound {
		t.Fatal("expired reservable")
	}
	if _, ok := m.Peek(i2.ID); ok {
		t.Fatal("expired peek")
	}
	// revoke
	_, i3, _ := m.Create(host, cands, Options{Expiry: 15 * time.Minute})
	if !m.Revoke(i3.ID) || m.Revoke(i3.ID) {
		t.Fatal("revoke")
	}
	if _, err := m.Reserve(i3.ID, a); err == nil {
		t.Fatal("revoked reservable")
	}
	// options
	for _, o := range []Options{{Uses: 16}, {Uses: -1}, {Expiry: 25 * time.Hour}, {Expiry: -1}} {
		if _, _, err := m.Create(host, cands, o); err == nil {
			t.Fatalf("options %+v accepted", o)
		}
	}
	// cap
	for k := 0; k < MaxActive; k++ {
		if _, _, err := m.Create(host, cands, Options{}); err != nil {
			t.Fatal(k, err)
		}
	}
	if _, _, err := m.Create(host, cands, Options{}); err != ErrTooMany {
		t.Fatal("cap not enforced")
	}
}

func TestConcurrentReserveConsume(t *testing.T) {
	m := NewManager(nil)
	_, info, _ := m.Create(Invite{HostKey: [32]byte{1}, HostSign: [32]byte{2}, HostDevice: [32]byte{3}}, []netip.AddrPort{netip.MustParseAddrPort("10.0.0.1:1")}, Options{})
	var wins, consumed atomic.Int32
	var wg sync.WaitGroup
	for g := 0; g < 32; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			k := [32]byte{byte(g)}
			if _, err := m.Reserve(info.ID, k); err == nil {
				wins.Add(1)
				if m.Consume(info.ID, k) == nil {
					consumed.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if consumed.Load() != 1 {
		t.Fatalf("consumed %d times", consumed.Load())
	}
}

func FuzzDecode(f *testing.F) {
	c, _ := sample().Encode()
	f.Add(c)
	f.Add("SQ2-")
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		inv, err := Decode(s)
		if err != nil {
			return
		}
		again, err := inv.Encode()
		if err != nil {
			t.Fatalf("decoded invite does not re-encode: %v", err)
		}
		inv2, err := Decode(again)
		if err != nil || inv2.HostKey != inv.HostKey || inv2.Secret != inv.Secret ||
			len(inv2.Candidates) != len(inv.Candidates) {
			t.Fatal("round trip mismatch")
		}
	})
}

func proto32(b []byte) string { return protoEncode(b) }

func TestExportRestore(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	m := NewManager(func() time.Time { return now })
	host := Invite{HostKey: [32]byte{1}, HostSign: [32]byte{2}, HostDevice: [32]byte{3}}
	cands := []netip.AddrPort{netip.MustParseAddrPort("203.0.113.5:7788")}
	code, info, err := m.Create(host, cands, Options{Uses: 3, Expiry: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	holder := [32]byte{9}
	if _, err := m.Reserve(info.ID, holder); err != nil {
		t.Fatal(err)
	}
	states := m.Export()

	m2 := NewManager(func() time.Time { return now.Add(10 * time.Minute) })
	if n := m2.Restore(host.HostKey, states); n != 1 {
		t.Fatalf("restored %d", n)
	}
	if c, ok := m2.Code(info.ID); !ok || c != code {
		t.Fatal("code lost")
	}
	if _, err := m2.Reserve(info.ID, [32]byte{8}); err != ErrReserved {
		t.Fatal("reservation lost")
	}
	if _, err := m2.Reserve(info.ID, holder); err != nil {
		t.Fatal(err)
	}
	if l := m2.List(); l[0].UsesLeft != 3 {
		t.Fatalf("%+v", l)
	}
	// Expired, wrong host, and garbage are dropped.
	if NewManager(func() time.Time { return now.Add(2 * time.Hour) }).Restore(host.HostKey, states) != 0 {
		t.Fatal("expired restored")
	}
	if NewManager(func() time.Time { return now }).Restore([32]byte{2}, states) != 0 {
		t.Fatal("other host restored")
	}
	bad := states[0]
	bad.UsesLeft = 99
	if NewManager(func() time.Time { return now }).Restore(host.HostKey, []State{bad, {Code: "x"}}) != 0 {
		t.Fatal("bad state restored")
	}
}

func TestOldInviteIsRecognised(t *testing.T) {
	for _, s := range []string{"SQ1-ABCDEF", " sq1-abc ", "SQ1-"} {
		if _, err := Decode(s); err != ErrOldVersion {
			t.Errorf("%q: %v", s, err)
		}
	}
	if _, err := Decode("SQ3-ABC"); err != ErrInvalid {
		t.Error("unknown prefix")
	}
}
