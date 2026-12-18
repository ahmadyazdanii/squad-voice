// Package server implements the SquadVoice relay: handshake, admission,
// waiting room, roster, and voice forwarding.
package server

import (
	"crypto/ed25519"
	"log/slog"
	"net/netip"
	"time"

	"squadvoice/internal/members"
	"squadvoice/internal/nat"
	"squadvoice/internal/proto"
	"squadvoice/internal/udpsock"
)

// Limits from the protocol specification.
const (
	MaxUsers           = 16
	MaxUnconfirmed     = 8
	MaxWaiting         = 4
	MaxVoicePerSecond  = 100
	voiceBurst         = 50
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
	// RosterInterval is how often the roster is sent when nothing changed
	// (default 5s). A change of shape (join, leave, name, mute, deafen,
	// server-mute, host flag) is sent at once; a change of only ping or loss
	// values waits RosterChangeInterval (default 3s, at most RosterInterval).
	// RosterRepeat is when a roster sent at once is repeated one more time in
	// case it was lost (default 1s, at most RosterInterval).
	RosterInterval       time.Duration
	RosterChangeInterval time.Duration
	RosterRepeat         time.Duration
	StatusInterval       time.Duration // default 1s
	// LinkStatsInterval is how often each admitted user is told how its
	// uplink looks (default 3s).
	LinkStatsInterval time.Duration
	Tick              time.Duration // maintenance period, default 100ms
	// ReconnectWindow is how long a person admitted "allow once" can come back
	// after the connection dropped (or after a leave for an update restart)
	// without a new invite (default 2m, the clients' reconnect window). A leave
	// ends the admission at once.
	ReconnectWindow time.Duration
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
	def(&t.RosterInterval, 5*time.Second)
	def(&t.RosterChangeInterval, min(3*time.Second, t.RosterInterval))
	def(&t.RosterRepeat, min(time.Second, t.RosterInterval))
	def(&t.StatusInterval, time.Second)
	def(&t.LinkStatsInterval, 3*time.Second)
	def(&t.Tick, 100*time.Millisecond)
	def(&t.ReconnectWindow, 2*time.Minute)
}

// NATConfig controls address discovery. It is ignored when Config.Candidates
// is set.
type NATConfig struct {
	// PortMapping is the user's permission to ask the router to open the port
	// (PCP, NAT-PMP, UPnP). Unless it is PermOn nothing is sent to the router.
	// Map holds the paths and fakes for it; RetryAfterLost is the wait between
	// searches after a mapping was lost (default 2 minutes).
	PortMapping    PortMapPerm
	Map            nat.MapConfig
	RetryAfterLost time.Duration
	DisableSTUN    bool
	STUNServers    []string // host:port; defaults are used when empty
	// ManualAddr is an optional manually configured public address (ip:port).
	ManualAddr string
}

// Config configures a Server.
type Config struct {
	// Identity is the host's long-term key pair; clients pin its public half.
	Identity proto.Keypair
	// HostSign is the Ed25519 key of the room authority (the host's device
	// signing key) and Room the room ID; invites pin both. HostDevice is the
	// X25519 key of the host's device (default: Identity, which is the same key
	// in local mode).
	HostSign   ed25519.PublicKey
	HostDevice [32]byte
	Room       [8]byte
	// HostClientKey is the public key of the hosting user's in-process client.
	HostClientKey [32]byte
	// Members is the remembered-members store (nil: in memory only).
	Members *members.Store

	// Listen4 defaults to 0.0.0.0:7788. Listen6 defaults to [::]:<port of
	// Listen4>; set DisableIPv6 to skip it. A failure to open the IPv6 socket
	// is not fatal.
	// Network opens the sockets (nil: the real network). Tests pass an in-memory one.
	Network     udpsock.Network
	Listen4     string
	Listen6     string
	DisableIPv6 bool

	// Candidates, when non-nil, replaces address discovery (used by tests
	// and by callers with their own discovery).
	Candidates []netip.AddrPort
	NAT        NATConfig

	// SharePolicy says who may share their screen (default: everyone) and
	// ShareUploadLimitKbps caps the aggregate relayed video (0: no cap). Both
	// can be changed while running with SetSharePolicy and SetShareUploadLimit.
	SharePolicy          SharePolicy
	ShareUploadLimitKbps int

	// MusicPolicy says who may play music (default: everyone); it can be changed
	// while running with SetMusicPolicy.
	MusicPolicy MusicPolicy

	// Relay, if set, makes the server a private relay's room (relay.go). Identity
	// is then the relay key; HostClientKey, Members, Resume and the policies are
	// not used (the owner sets rules by pushing signed documents).
	Relay *RelayConfig

	// Resume, if set, restores the state a previous run of this host exported
	// with ExportResume before an update restart.
	Resume *ResumeState

	Timings Timings
	// Clock is used for invite expiry and display times (default time.Now).
	Clock func() time.Time
	// OnChange is called (from its own goroutine, never under a lock) after
	// any state change visible to the UI. Calls are coalesced.
	OnChange func()
	Logger   *slog.Logger
	// Meter, if set, counts the bytes the server sends and receives on the
	// network (loopback excluded).
	Meter *udpsock.Meter

	// Tap, if set, sees every payload the forwarder reads (client to server) or
	// writes (server to client) after the transport layer, that is everything
	// the forwarder can see. It is a test hook: tests use it to check what a
	// forwarder cannot read. It must not block.
	Tap func(toServer bool, uid uint8, payload []byte)
}
