// Package relaytest is an in-process harness for tests of a private relay (and
// of the owner side that talks to it): it starts a real relay on loopback in a
// temporary directory, with short timers, and makes owners and devices that
// speak the real protocol. It imports "testing" and is meant for tests only.
package relaytest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/memnet"
	"squadvoice/internal/proto"
	"squadvoice/internal/relay"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaywire"
	"squadvoice/internal/server"
	"squadvoice/internal/udpsock"
)

// Options configure a harness relay.
type Options struct {
	// Dir is the data directory (default: a temporary one). Passing the directory
	// of an earlier relay starts it again with the same state.
	Dir        string
	MaxMembers int
	MaxMbps    float64
	MaxRooms   int
	// WrapStore wraps the store of each room (relay.RunOptions.WrapStore).
	WrapStore func(first bool, s server.RelayStore) server.RelayStore
	// Tap sees what the forwarder sees (server.Config.Tap).
	Tap func(toServer bool, uid uint8, payload []byte)
	// ReconnectWindow is the guest window (default 1.5 s).
	ReconnectWindow time.Duration
	// SilenceTimeout is how long the relay waits for a quiet session before it
	// drops it (default 10 s, the product value).
	SilenceTimeout time.Duration
	// Listen is the address to bind (default 127.0.0.1:0; with Net, 10.0.0.1:7788).
	Listen string
	// Net, if set, runs the relay and every device on this in-memory network instead
	// of real sockets: the relay is the host 10.0.0.1, each device gets a host of
	// its own. Use it inside a synctest bubble.
	Net *memnet.Network
	// Watch and StatusEvery set how often the relay reads its claim file and writes
	// its status file (default 50 ms and 100 ms on real sockets; with Net, an hour).
	// Both are disk I/O (an fsync) in real time, so a test on virtual time keeps
	// them long unless it is about them.
	Watch, StatusEvery time.Duration
	// Product runs a relay on real sockets with the product's timers and the
	// product's dial timers (the smoke tests; with Net this is always so).
	Product bool
	// Logger receives the relay's log (default: discarded).
	Logger *slog.Logger
}

// Timings are the short timers harness relays use. UnconfirmedTTL and
// SilenceTimeout are the product defaults, not short ones: a client has to send
// its first packet within the first after the handshake, and its pings must
// arrive within the second, and on a loaded test machine (a CI runner) a client
// can be paused for much longer than a second. A relay that drops its owner for
// such a pause ignores every invite until the owner is back, which a test
// sees as a dial that nobody answers. A test that needs a short silence timeout
// asks for it with Options.SilenceTimeout.
func Timings(window time.Duration) server.Timings {
	if window <= 0 {
		window = 1500 * time.Millisecond
	}
	return server.Timings{
		UnconfirmedTTL: 5 * time.Second, SilenceTimeout: 10 * time.Second,
		WaitingTimeout: 5 * time.Second, RosterInterval: 100 * time.Millisecond,
		StatusInterval: 100 * time.Millisecond, Tick: 20 * time.Millisecond,
		LinkStatsInterval: 100 * time.Millisecond, ReconnectWindow: window,
	}
}

// Relay is a running harness relay.
type Relay struct {
	T         testing.TB
	Dir       string
	Opts      Options
	Run       *relay.Running
	Addr      relaywire.Address // the address to dial: the relay key and the bound loopback address
	ClaimCode string            // the claim code made by init (empty when restarted)

	hostMu sync.Mutex
	hosts  map[*Device]*memnet.Host
	of     *Relay // set in the view of a room (In): the relay it is a room of
}

// In is the relay as the devices of one of its rooms see it: the same program and
// devices, dialled with that room's public key, and Srv is that room's
// forwarder. It is not a second relay: do not stop or restart it.
func (r *Relay) In(key [32]byte) *Relay {
	a := r.Addr
	a.Key = key
	return &Relay{T: r.T, Dir: r.Dir, Opts: r.Opts, Addr: a, of: r}
}

// New initialises a relay in a temporary directory and starts it.
func New(t testing.TB, o Options) *Relay {
	t.Helper()
	r := &Relay{T: t, Opts: o, Dir: o.Dir}
	if r.Dir == "" {
		r.Dir = t.TempDir()
		res, err := relay.Init(relay.InitOptions{Dir: r.Dir, Public: "127.0.0.1:7788"})
		if err != nil {
			t.Fatal(err)
		}
		r.ClaimCode = res.ClaimCode
	}
	r.start()
	t.Cleanup(func() { r.Stop() })
	return r
}

func (r *Relay) start() {
	r.T.Helper()
	listen := r.Opts.Listen
	if listen == "" {
		listen = "127.0.0.1:0"
		if r.Opts.Net != nil {
			listen = "10.0.0.1:7788"
		}
	}
	var nw udpsock.Network
	if r.Opts.Net != nil {
		nw = r.Opts.Net
	}
	// On real sockets the harness shortens some timers (Timings). Over the
	// in-memory network the relay runs on the product's timings: virtual time
	// costs nothing.
	var tm server.Timings
	watch, status := orDur(r.Opts.Watch, 50*time.Millisecond), orDur(r.Opts.StatusEvery, 100*time.Millisecond)
	if r.Opts.Net == nil && !r.Opts.Product {
		tm = Timings(r.Opts.ReconnectWindow)
	} else {
		tm.ReconnectWindow = r.Opts.ReconnectWindow
		if r.Opts.Net != nil {
			watch, status = orDur(r.Opts.Watch, time.Hour), orDur(r.Opts.StatusEvery, time.Hour)
		} else {
			watch, status = orDur(r.Opts.Watch, time.Second), orDur(r.Opts.StatusEvery, 2*time.Second)
		}
	}
	if r.Opts.SilenceTimeout > 0 {
		tm.SilenceTimeout = r.Opts.SilenceTimeout
	}
	logger := r.Opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	run, err := relay.Start(relay.RunOptions{Dir: r.Dir, Listen: listen, MaxMembers: r.Opts.MaxMembers, MaxMbps: r.Opts.MaxMbps,
		MaxRooms: r.Opts.MaxRooms, WrapStore: r.Opts.WrapStore,
		Version: "test", Logger: logger, Timings: tm, Watch: watch, StatusEvery: status, Tap: r.Opts.Tap, Network: nw})
	if err != nil {
		r.T.Fatal(err)
	}
	r.Run = run
	st, err := relay.OpenDir(r.Dir)
	if err != nil {
		r.T.Fatal(err)
	}
	k, err := st.LoadKey()
	if err != nil {
		r.T.Fatal(err)
	}
	r.Addr = relaywire.Address{Key: k.Public, Candidates: []netip.AddrPort{run.Addr}}
}

func orDur(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// Start starts the relay again after Stop or Kill, on the same directory (and
// the same address when Options.Listen was set).
func (r *Relay) Start() {
	r.T.Helper()
	r.start()
}

// Stop stops the relay (every session gets a Bye).
func (r *Relay) Stop() {
	if r.Run != nil {
		r.Run.Stop()
		r.Run = nil
	}
}

// Kill stops the relay without a goodbye, as a crash would (state saved so far
// stays on disk).
func (r *Relay) Kill() {
	if r.Run != nil {
		r.Run.Abort()
		r.Run = nil
	}
}

// Restart stops the relay and starts it again on the same directory (and a new
// port: Addr is updated).
func (r *Relay) Restart() {
	r.T.Helper()
	r.Stop()
	r.start()
}

// Srv returns the forwarder of the relay's first room, or of the room of a view,
// for assertions.
func (r *Relay) Srv() *server.Server {
	if r.of != nil {
		return r.of.Run.RoomServer(r.Addr.Key)
	}
	return r.Run.Srv
}

// Device is a person's device: its transport key and signing key.
type Device struct {
	Key  proto.Keypair
	Sign ed25519.PrivateKey
	ID   e2e.PublicIdentity
}

// NewDevice makes a device with fresh keys.
func NewDevice(t testing.TB) *Device {
	t.Helper()
	k, err := proto.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &Device{Key: k, Sign: priv, ID: e2e.PublicIdentity{X25519: k.Public, Ed25519: pub}}
}

// Owner is the device that owns a relay, with its room.
type Owner struct {
	*Device
	Room e2e.RoomID
	// issued counts the passes the owner signed (their issue numbers).
	issued atomic.Uint32
}

// In is the same owner device with another room of its relay.
func (o *Owner) In(room e2e.RoomID) *Owner { return &Owner{Device: o.Device, Room: room} }

// NewOwner makes an owner device with a random room ID.
func NewOwner(t testing.TB) *Owner {
	t.Helper()
	o := &Owner{Device: NewDevice(t)}
	if _, err := rand.Read(o.Room[:]); err != nil {
		t.Fatal(err)
	}
	return o
}

// DialConfig is the dial configuration of a device. On real sockets it has short
// timers (handshake 0.9 s, ping 100 ms); over the in-memory network it has the
// product's (zero values) and the device's own in-memory host.
func (r *Relay) DialConfig(d *Device) relayctl.DialConfig {
	a := r.Addr
	cfg := relayctl.DialConfig{Relay: &a, Key: d.Key}
	if r.Opts.Net != nil {
		cfg.Network = r.deviceHost(d)
	} else if !r.Opts.Product {
		cfg.HandshakeTimeout, cfg.PingEvery = 900*time.Millisecond, 100*time.Millisecond
	}
	return cfg
}

func (r *Relay) cfg(d *Device) relayctl.DialConfig { return r.DialConfig(d) }

// DeviceHost is the in-memory host a device dials from (Options.Net).
func (r *Relay) DeviceHost(d *Device) *memnet.Host { return r.deviceHost(d).(*memnet.Host) }

// patient is Patient on real sockets; over the in-memory network the product's
// handshake timeout is long enough (virtual time is not loaded).
func (r *Relay) patient(cfg relayctl.DialConfig) relayctl.DialConfig {
	if r.Opts.Net != nil {
		return cfg
	}
	return Patient(cfg)
}

// deviceHost is the in-memory host of a device (Options.Net): 10.0.1.n, in the
// order the devices first dial.
func (r *Relay) deviceHost(d *Device) udpsock.Network {
	if r.of != nil {
		return r.of.deviceHost(d)
	}
	r.hostMu.Lock()
	defer r.hostMu.Unlock()
	if r.hosts == nil {
		r.hosts = map[*Device]*memnet.Host{}
	}
	h := r.hosts[d]
	if h == nil {
		h = r.Opts.Net.Host(netip.AddrFrom4([4]byte{10, 0, 1, byte(len(r.hosts) + 1)}))
		r.hosts[d] = h
	}
	return h
}

// Patient returns cfg with a handshake timeout for a call that is expected to
// succeed: a claim, the owner's dial, a dial with a valid invite. On a loaded
// test machine (and right after a relay restart) the answer can take seconds.
// The short timeout of cfg is for calls that are expected to fail, so that they
// fail quickly.
func Patient(cfg relayctl.DialConfig) relayctl.DialConfig {
	cfg.HandshakeTimeout = 5 * time.Second
	return cfg
}

// Claim claims the relay with the code of init and returns the owner's session.
func (r *Relay) Claim(o *Owner) *relayctl.Conn {
	r.T.Helper()
	return r.ClaimWith(o, r.ClaimCode)
}

// ClaimWith claims with an explicit code.
func (r *Relay) ClaimWith(o *Owner, code string) *relayctl.Conn {
	r.T.Helper()
	c, err := relayctl.Claim(context.Background(), r.patient(r.cfg(o.Device)), code, o.Sign, o.Room)
	if err != nil {
		r.T.Fatalf("claim: %v", err)
	}
	r.T.Cleanup(c.Abandon)
	return c
}

// TryClaim is ClaimWith that returns the error.
func (r *Relay) TryClaim(o *Owner, code string) (*relayctl.Conn, error) {
	c, err := relayctl.Claim(context.Background(), r.cfg(o.Device), code, o.Sign, o.Room)
	if err == nil {
		r.T.Cleanup(c.Abandon)
	}
	return c, err
}

// DialOwner connects the owner (member mode, owner key).
func (r *Relay) DialOwner(o *Owner) *relayctl.Conn {
	r.T.Helper()
	c, err := relayctl.Dial(context.Background(), r.patient(r.cfg(o.Device)))
	if err != nil {
		r.T.Fatalf("dial owner: %v", err)
	}
	r.T.Cleanup(c.Abandon)
	return c
}

// DialMember connects a device in member mode that is expected to be let in:
// it waits as long as Patient does.
func (r *Relay) DialMember(d *Device) (*relayctl.Conn, error) {
	c, err := relayctl.Dial(context.Background(), r.patient(r.cfg(d)))
	if err == nil {
		r.T.Cleanup(c.Abandon)
	}
	return c, err
}

// TryDial connects a device in member mode that may well be refused, and
// returns the error: it gives up after the short timeout.
func (r *Relay) TryDial(d *Device) (*relayctl.Conn, error) {
	c, err := relayctl.Dial(context.Background(), r.cfg(d))
	if err == nil {
		r.T.Cleanup(c.Abandon)
	}
	return c, err
}

// DialInvite connects a device with an invite that is expected to work.
func (r *Relay) DialInvite(d *Device, inv *relayctl.Invite) (*relayctl.Conn, error) {
	return r.dialInvite(r.patient(r.cfg(d)), inv)
}

// TryDialInvite is DialInvite for an invite that is expected to be refused: it
// gives up after the short timeout.
func (r *Relay) TryDialInvite(d *Device, inv *relayctl.Invite) (*relayctl.Conn, error) {
	return r.dialInvite(r.cfg(d), inv)
}

func (r *Relay) dialInvite(cfg relayctl.DialConfig, inv *relayctl.Invite) (*relayctl.Conn, error) {
	c, err := relayctl.DialInvite(context.Background(), cfg, inv.Secret, inv.ID)
	if err == nil {
		r.T.Cleanup(c.Abandon)
	}
	return c, err
}

// Registry signs a registry of the owner's room.
func (o *Owner) Registry(t testing.TB, version uint32, entries ...e2e.RegistryEntry) []byte {
	t.Helper()
	return o.RegistryEnded(t, version, nil, entries...)
}

// RegistryEnded is Registry that also lists ended guest passes.
func (o *Owner) RegistryEnded(t testing.TB, version uint32, ended []e2e.PassID, entries ...e2e.RegistryEntry) []byte {
	t.Helper()
	return o.RegistryWith(t, version, 0, ended, entries...)
}

// RegistryWith is RegistryEnded that also sets the lowest pass issue number that
// lives (MinPass).
func (o *Owner) RegistryWith(t testing.TB, version, minPass uint32, ended []e2e.PassID, entries ...e2e.RegistryEntry) []byte {
	t.Helper()
	// Entries must be ascending by X25519 key.
	sorted := append([]e2e.RegistryEntry(nil), entries...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && string(sorted[j].Identity.X25519[:]) < string(sorted[j-1].Identity.X25519[:]); j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	reg := &e2e.Registry{Room: o.Room, Version: version, Owner: o.ID, Entries: sorted, MinPass: minPass, Ended: ended}
	b, err := reg.Sign(o.Sign)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Entry makes a registry entry for a device.
func Entry(d *Device, name string, canJoinWithoutOwner bool) e2e.RegistryEntry {
	var f uint16
	if canJoinWithoutOwner {
		f = e2e.RegistryCanJoinWithoutOwner
	}
	return e2e.RegistryEntry{Identity: d.ID, Name: name, Flags: f}
}

// Rules signs rules of the owner's room.
func (o *Owner) Rules(t testing.TB, version uint32, share, music e2e.Policy, limitKbps uint32, locked bool) []byte {
	t.Helper()
	r := &e2e.Rules{Room: o.Room, Version: version, Owner: o.ID, Share: share, Music: music, VideoLimitKbps: limitKbps, Locked: locked}
	b, err := r.Sign(o.Sign)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Pass signs a guest pass for a device. Its issue number is the next one the
// owner has not used.
func (o *Owner) Pass(t testing.TB, guest *Device) ([]byte, e2e.PassID) {
	t.Helper()
	b, id, _ := o.PassNumbered(t, guest)
	return b, id
}

// PassNumbered is Pass that also returns the issue number.
func (o *Owner) PassNumbered(t testing.TB, guest *Device) ([]byte, e2e.PassID, uint32) {
	t.Helper()
	issue := o.issued.Add(1)
	b, id, err := relayctl.NewGuestPass(o.Sign, o.Room, guest.ID, "Guest", issue)
	if err != nil {
		t.Fatal(err)
	}
	return b, id, issue
}

// Eventually polls until f is true.
func Eventually(t testing.TB, d time.Duration, what string, f func() bool) {
	t.Helper()
	dl := time.Now().Add(d)
	for time.Now().Before(dl) {
		if f() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

// FreeAddr returns a loopback UDP address that was free a moment ago, for
// Options.Listen of a relay that is restarted on the same address.
func FreeAddr(t testing.TB) string {
	t.Helper()
	l, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.LocalAddr().String()
}
