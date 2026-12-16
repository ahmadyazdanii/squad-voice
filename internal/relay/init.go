package relay

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/relaywire"
)

// DefaultPort is the UDP port a relay listens on by default.
const DefaultPort = 7788

// InitOptions are the arguments of `init`.
type InitOptions struct {
	Dir string
	// Public lists the relay's public addresses: host or host:port, an IP or a
	// name that resolves now, separated by commas.
	Public string
	// Port is the listen port and the port of a Public entry that has none.
	Port int
	Now  func() time.Time
	// Lookup resolves a host name (default: the system resolver).
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
}

// InitResult is what `init` shows once.
type InitResult struct {
	Address   string
	ClaimCode string
	Expires   time.Time
}

// Init creates the relay key and the first claim code. It refuses to touch a
// directory that holds a relay key already.
func Init(o InitOptions) (*InitResult, error) {
	if o.Port == 0 {
		o.Port = DefaultPort
	}
	if o.Port < 1 || o.Port > 65535 {
		return nil, errors.New("relay: bad port")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	cands, err := parsePublic(o.Public, o.Port, o.Lookup)
	if err != nil {
		return nil, err
	}
	st, err := OpenDir(o.Dir)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(st.path(KeyFile)); err == nil {
		return nil, errors.New("relay: already initialised (use `reset-owner` to change the owner)")
	}
	key, err := proto.GenerateKeypair()
	if err != nil {
		return nil, err
	}
	a := &relaywire.Address{Key: key.Public, Candidates: cands}
	addr, err := a.Encode()
	if err != nil {
		return nil, err
	}
	code, claim, err := NewClaim(o.Now(), false)
	if err != nil {
		return nil, err
	}
	public := make([]string, len(cands))
	for i, c := range cands {
		public[i] = c.String()
	}
	// The key goes last of the three: its presence means "initialised", so a
	// crash in between leaves a directory that `init` can be run on again.
	if err := st.SaveConfig(Config{Port: o.Port, Public: public, Address: addr}); err != nil {
		return nil, err
	}
	if err := st.SaveClaim(claim); err != nil {
		return nil, err
	}
	if err := st.SaveKey(key); err != nil {
		return nil, err
	}
	return &InitResult{Address: addr, ClaimCode: code, Expires: claim.Expires}, nil
}

func parsePublic(spec string, defPort int, lookup func(context.Context, string) ([]netip.Addr, error)) ([]netip.AddrPort, error) {
	if strings.TrimSpace(spec) == "" {
		return nil, errors.New("relay: --public is required (the address members reach this relay at)")
	}
	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	var out []netip.AddrPort
	seen := map[netip.AddrPort]bool{}
	add := func(a netip.Addr, port int) error {
		ap := netip.AddrPortFrom(a.Unmap(), uint16(port))
		if a.IsUnspecified() || a.IsMulticast() || a.Zone() != "" {
			return fmt.Errorf("relay: %s is not a usable public address", a)
		}
		if !seen[ap] {
			seen[ap] = true
			out = append(out, ap)
		}
		return nil
	}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if ap, err := netip.ParseAddrPort(part); err == nil {
			if ap.Port() == 0 {
				return nil, errors.New("relay: bad port in --public")
			}
			if err := add(ap.Addr(), int(ap.Port())); err != nil {
				return nil, err
			}
			continue
		}
		if a, err := netip.ParseAddr(part); err == nil {
			if err := add(a, defPort); err != nil {
				return nil, err
			}
			continue
		}
		host, port := part, defPort
		if h, p, err := net.SplitHostPort(part); err == nil {
			n, perr := strconv.Atoi(p)
			if perr != nil || n < 1 || n > 65535 {
				return nil, errors.New("relay: bad port in --public")
			}
			host, port = h, n
		}
		if strings.ContainsAny(host, " /\\@[]") || host == "" {
			return nil, fmt.Errorf("relay: %q is not a host name or address", part)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		addrs, err := lookup(ctx, host)
		cancel()
		if err != nil || len(addrs) == 0 {
			return nil, fmt.Errorf("relay: cannot resolve %q: use an IP address, or fix the name", host)
		}
		for _, a := range addrs {
			if err := add(a, port); err != nil {
				return nil, err
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("relay: no public address")
	}
	if len(out) > relaywire.MaxCandidates {
		out = out[:relaywire.MaxCandidates]
	}
	return out, nil
}

// ResetOwner forgets the owner and makes a new claim code. It works on the
// files, so it also works when the relay is not running; a running relay sees
// the new claim file within a second or two and closes the room. It does not
// need the saved state to be readable, so it is also the way out of a damaged
// state.
func ResetOwner(dir string, now time.Time) (*InitResult, error) {
	st, err := OpenDir(dir)
	if err != nil {
		return nil, err
	}
	key, err := st.LoadKey()
	if err != nil {
		return nil, err
	}
	cfg, err := st.LoadConfig(key.Public)
	if err != nil {
		return nil, err
	}
	code, claim, err := NewClaim(now, true)
	if err != nil {
		return nil, err
	}
	// The new claim (marked as a reset) first, so a crash half way is finished
	// by the next start; the owner file is removed last.
	if err := st.SaveClaim(claim); err != nil {
		return nil, err
	}
	if err := st.ClearOwnerState(); err != nil {
		return nil, err
	}
	return &InitResult{Address: cfg.Address, ClaimCode: code, Expires: claim.Expires}, nil
}

// ResetWait is how long reset-owner waits for a running relay to say that it
// has forgotten its owner.
var ResetWait = 5 * time.Second

// ResetOutcome is what reset-owner learned about a running relay.
type ResetOutcome int

const (
	// ResetNoRelay: no running relay was found (no fresh status file), so nothing
	// holds the old owner in memory; the next start reads the directory.
	ResetNoRelay ResetOutcome = iota
	// ResetConfirmed: a running relay wrote a status that says it has no owner.
	ResetConfirmed
	// ResetUnconfirmed: a running relay is there and still says that it has an
	// owner (or has not written a new status): the old owner may be in control
	// until the service is restarted.
	ResetUnconfirmed
)

// WaitForReset waits up to max for a running relay (one whose status file is
// fresh) to write, after since, a status that says it has no owner.
func WaitForReset(dir string, since time.Time, max time.Duration) (ResetOutcome, *StatusJSON) {
	st, err := OpenDirReadOnly(dir)
	if err != nil {
		return ResetNoRelay, nil
	}
	if _, ok := st.readStatus(time.Now()); !ok {
		return ResetNoRelay, nil
	}
	deadline := time.Now().Add(max)
	last, _ := st.readStatus(time.Now())
	for {
		s, ok := st.readStatus(time.Now())
		if ok {
			last = s
			if s.UpdatedMs >= since.UnixMilli() && !s.OwnerSet {
				return ResetConfirmed, s
			}
		} else if _, err := os.Stat(st.path(StatusFile)); errors.Is(err, fs.ErrNotExist) {
			// A relay that stops removes its status file: it is not running any more.
			return ResetNoRelay, nil
		}
		if time.Now().After(deadline) {
			return ResetUnconfirmed, last
		}
		time.Sleep(50 * time.Millisecond)
	}
}
