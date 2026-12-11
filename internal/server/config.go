// Package server implements the SquadVoice relay: handshake, admission,
// waiting room, roster, and voice forwarding.
package server

import (
	"log/slog"
	"net/netip"
	"time"

	"squadvoice/internal/members"
	"squadvoice/internal/proto"
)

// Limits from the protocol specification.
const (
	MaxUsers           = 16
	MaxUnconfirmed     = 8
	MaxWaiting         = 4
	MaxVoicePerSecond  = 100
	voiceBurst         = 25
	ctlRate            = 10.0
	ctlBurst           = 20.0
	minRosterGap       = 100 * time.Millisecond
	maxTimestampTable  = 1024
	handshakeQueueSize = 32
	DefaultPort        = 7788
)

// Timings are the protocol timers; tests shorten them.
type Timings struct {
	UnconfirmedTTL time.Duration // default 5s
	SilenceTimeout time.Duration // default 10s
	WaitingTimeout time.Duration // default 2m
	RosterInterval time.Duration // default 1s
	StatusInterval time.Duration // default 1s
	Tick           time.Duration // maintenance period, default 100ms
}

func (t *Timings) fill() {
	def := func(p *time.Duration, v time.Duration) {
		if *p <= 0 {
			*p = v
		}
	}
	def(&t.UnconfirmedTTL, 5*time.Second)
	def(&t.SilenceTimeout, 10*time.Second)
	def(&t.WaitingTimeout, 2*time.Minute)
	def(&t.RosterInterval, time.Second)
	def(&t.StatusInterval, time.Second)
	def(&t.Tick, 100*time.Millisecond)
}

// NATConfig controls address discovery. It is ignored when Config.Candidates
// is set.
type NATConfig struct {
	DisableUPnP bool
	DisableSTUN bool
	STUNServers []string // host:port; defaults are used when empty
	// ManualAddr is an optional manually configured public address (ip:port).
	ManualAddr string
}

// Config configures a Server.
type Config struct {
	// Identity is the host's long-term key pair; clients pin its public half.
	Identity proto.Keypair
	// HostClientKey is the public key of the hosting user's in-process client.
	HostClientKey [32]byte
	// Members is the remembered-members store (nil: in memory only).
	Members *members.Store

	// Listen4 defaults to 0.0.0.0:7788. Listen6 defaults to [::]:<port of
	// Listen4>; set DisableIPv6 to skip it. A failure to open the IPv6 socket
	// is not fatal.
	Listen4     string
	Listen6     string
	DisableIPv6 bool

	// Candidates, when non-nil, replaces address discovery (used by tests
	// and by callers with their own discovery).
	Candidates []netip.AddrPort
	NAT        NATConfig

	Timings Timings
	// Clock is used for invite expiry and display times (default time.Now).
	Clock func() time.Time
	// OnChange is called (from its own goroutine, never under a lock) after
	// any state change visible to the UI. Calls are coalesced.
	OnChange func()
	Logger   *slog.Logger
}
