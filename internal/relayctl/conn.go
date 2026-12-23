package relayctl

import (
	"context"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/proto"
	"squadvoice/internal/relaywire"
	"squadvoice/internal/udpsock"
)

// cookies are what relays gave this process for mac2 of an Init (docs/02 2.5.3).
var cookies proto.CookieJar

func localPort(c udpsock.PacketConn) uint16 { return c.LocalAddrPort().Port() }

func isCandidate(cands []netip.AddrPort, a netip.AddrPort) bool {
	for _, c := range cands {
		if c == a {
			return true
		}
	}
	return false
}

// sendInit sends the Init to a relay candidate, with the cookie that candidate
// gave this socket, if it is still valid.
func sendInit(sock udpsock.PacketConn, in *proto.Initiator, to netip.AddrPort) {
	d := in.Datagram()
	if ck, ok := cookies.Get(to, localPort(sock), time.Now()); ok {
		d = in.DatagramWithCookie(ck)
	}
	_, _ = sock.WriteToUDPAddrPort(d, to)
}

// Errors of Dial and Claim.
var (
	ErrUnreachable    = errors.New("relayctl: the relay did not answer (wrong address or claim code, expired code, or the relay is down)")
	ErrUpdateRequired = errors.New("relayctl: the relay speaks another protocol version")
	ErrEnded          = errors.New("relayctl: the relay ended the session")
)

// DialConfig configures Dial.
type DialConfig struct {
	Relay *relaywire.Address
	// Key is the owner's device key: the transport key of the session.
	Key proto.Keypair
	// Network opens the socket (nil: the real network).
	Network udpsock.Network
	// HandshakeTimeout is how long to wait for the relay's answer (default 3 s).
	HandshakeTimeout time.Duration
	// PingEvery keeps the session alive (default 1 s).
	PingEvery time.Duration
	// Stamper hands out the Init timestamps (a relay refuses an Init that is not
	// newer than the last from the same key). The app gives the one its sessions
	// use, so that the numbers go up across them and across restarts; nil uses a
	// Stamper of this process.
	Stamper *proto.Stamper
}

// Conn is one transport session to a relay with a Controller on it. It does
// not reconnect: when it ends, Done is closed and Err says why.
type Conn struct {
	cfg  DialConfig
	sock udpsock.PacketConn
	ps   *proto.Session
	uid  uint8
	ctl  *Controller

	remote atomic.Pointer[netip.AddrPort]
	token  atomic.Uint64 // the newest roaming token a Pong carried; Pings echo it
	done   chan struct{}
	once   sync.Once
	err    error
	wg     sync.WaitGroup

	mu     sync.Mutex
	hostID uint8 // user ID of the relay's owner from Status (0: none)
	status byte
	haveSt bool
	voice  func(from uint8, payload []byte)
	other  func(payload []byte)
}

// handshaken is what a handshake with a relay gives.
type handshaken struct {
	sock udpsock.PacketConn
	ps   *proto.Session
	uid  uint8
	from netip.AddrPort
	// in is the Init that was sent; it is there also when no answer came.
	in *proto.Initiator
}

// handshake opens a socket and sends an Init until the relay answers it. cfg is
// filled with its defaults. The socket is closed when it fails.
func handshake(ctx context.Context, cfg *DialConfig, psk [32]byte, p proto.InitPayload) (h handshaken, err error) {
	if cfg.Relay == nil || len(cfg.Relay.Candidates) == 0 {
		return h, errors.New("relayctl: no relay address")
	}
	if cfg.HandshakeTimeout <= 0 {
		cfg.HandshakeTimeout = 3 * time.Second
	}
	if cfg.PingEvery <= 0 {
		cfg.PingEvery = time.Second
	}
	if cfg.Stamper != nil {
		p.TimestampMs = cfg.Stamper.Next()
	} else {
		p.TimestampMs = proto.DefaultStamper.Next()
	}
	in, err := proto.NewInitiator(cfg.Key, cfg.Relay.Key, psk, p)
	if err != nil {
		return h, err
	}
	h.in = in
	sock, err := udpsock.Or(cfg.Network).Listen("udp", netip.AddrPortFrom(netip.IPv6Unspecified(), 0))
	if err != nil {
		return h, err
	}
	deadline := time.Now().Add(cfg.HandshakeTimeout)
	buf := make([]byte, udpsock.ReadBufSize)
	var ps *proto.Session
	var uid uint8
	var from netip.AddrPort
	for ps == nil {
		if time.Now().After(deadline) {
			sock.Close()
			return h, ErrUnreachable
		}
		select {
		case <-ctx.Done():
			sock.Close()
			return h, ctx.Err()
		default:
		}
		for _, c := range cfg.Relay.Candidates {
			sendInit(sock, in, c)
		}
		_ = sock.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		for {
			n, a, err := sock.ReadFromUDPAddrPort(buf)
			if err != nil {
				break
			}
			if n > 0 && buf[0] == proto.TypeCookieReply {
				// The relay is busy and wants proof that we can receive where we send
				// from: only its answer to our own Init, from a candidate we sent to.
				// One resend per new cookie, so replies cannot make us loop.
				a = netip.AddrPortFrom(a.Addr().Unmap(), a.Port())
				if ck, ok := in.AcceptCookieReply(buf[:n]); ok && isCandidate(cfg.Relay.Candidates, a) &&
					cookies.Put(a, localPort(sock), ck, time.Now()) {
					sendInit(sock, in, a)
				}
				continue
			}
			if in.IsUpdateRequired(buf[:n]) {
				sock.Close()
				return h, ErrUpdateRequired
			}
			if n > 0 && buf[0] == proto.TypeResponse {
				if s, u, err := in.Finish(buf[:n]); err == nil {
					ps, uid, from = s, u, netip.AddrPortFrom(a.Addr().Unmap(), a.Port())
					break
				}
			}
		}
	}
	_ = sock.SetReadDeadline(time.Time{})
	h.sock, h.ps, h.uid, h.from = sock, ps, uid, from
	return h, nil
}

func dial(ctx context.Context, cfg DialConfig, psk [32]byte, p proto.InitPayload) (*Conn, error) {
	h, err := handshake(ctx, &cfg, psk, p)
	if err != nil {
		return nil, err
	}
	sock, ps, uid, from := h.sock, h.ps, h.uid, h.from
	c := &Conn{cfg: cfg, sock: sock, ps: ps, uid: uid, done: make(chan struct{})}
	c.remote.Store(&from)
	c.ctl = New(c.SendPayload)
	c.wg.Add(2)
	go func() { defer c.wg.Done(); c.readLoop() }()
	go func() { defer c.wg.Done(); c.pingLoop() }()
	return c, nil
}

// Dial opens a session as a member (the owner reconnecting, or a remembered
// device). The relay does not answer until it has seen traffic on it, so Dial
// sends a first Ping before it returns.
func Dial(ctx context.Context, cfg DialConfig) (*Conn, error) {
	c, err := dial(ctx, cfg, [32]byte{}, proto.InitPayload{Mode: proto.ModeMember})
	if err != nil {
		return nil, err
	}
	c.sendPing()
	return c, nil
}

// DialInvite opens a session with an invite secret (a person who wants to join:
// used by tests and by tools that are not the app).
func DialInvite(ctx context.Context, cfg DialConfig, secret [32]byte, id [8]byte) (*Conn, error) {
	c, err := dial(ctx, cfg, secret, proto.InitPayload{Mode: proto.ModeInvite, InviteID: id})
	if err != nil {
		return nil, err
	}
	c.sendPing()
	return c, nil
}

// Claim claims a new relay: it opens a claim session with the claim code, sends
// the owner's signing key and room ID, and returns the session, which is the
// owner's session from then on. sign is the device's Ed25519 key.
func Claim(ctx context.Context, cfg DialConfig, code string, sign ed25519.PrivateKey, room e2e.RoomID) (*Conn, error) {
	if len(sign) != ed25519.PrivateKeySize {
		return nil, errors.New("relayctl: bad signing key")
	}
	binding, err := e2e.Bind(sign, cfg.Key.Public)
	if err != nil {
		return nil, err
	}
	return ClaimRaw(ctx, cfg, code, [32]byte(sign.Public().(ed25519.PublicKey)), binding, room)
}

// ClaimRaw is Claim with the signing key and its binding given as bytes. It
// exists so that tests of a relay can send a claim that is not honest.
func ClaimRaw(ctx context.Context, cfg DialConfig, code string, pub [32]byte, binding []byte, room e2e.RoomID) (*Conn, error) {
	psk, proof, err := relaywire.ClaimSecrets(code)
	if err != nil {
		return nil, err
	}
	if room == (e2e.RoomID{}) || len(binding) != relaywire.BindingLen {
		return nil, errors.New("relayctl: bad room or binding")
	}
	c, err := dial(ctx, cfg, psk, proto.InitPayload{Mode: proto.ModeClaim, Claim: proof})
	if err != nil {
		return nil, err
	}
	cl := relaywire.Claim{Room: room}
	cl.Ed25519 = pub
	copy(cl.Binding[:], binding)
	var ackc = make(chan byte, 1)
	c.mu.Lock()
	c.other = nil
	c.mu.Unlock()
	c.ctl.mu.Lock()
	c.ctl.seq++
	cl.Seq = c.ctl.seq
	c.ctl.waiters[cl.Seq] = ackc
	c.ctl.mu.Unlock()
	msg := relaywire.AppendClaim(nil, cl)
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	timeout := time.NewTimer(cfg.HandshakeTimeout + 3*time.Second)
	defer timeout.Stop()
	for {
		if err := c.SendPayload(msg); err != nil {
			c.Close()
			return nil, err
		}
		select {
		case code := <-ackc:
			if code != relaywire.AckOK {
				c.Close()
				return nil, ackError(code)
			}
			return c, nil
		case <-tick.C:
		case <-timeout.C:
			c.Close()
			return nil, ErrUnreachable
		case <-c.done:
			return nil, ErrEnded
		case <-ctx.Done():
			c.Close()
			return nil, ctx.Err()
		}
	}
}

// Controller returns the control channel of the session.
func (c *Conn) Controller() *Controller { return c.ctl }

// UserID returns the user ID the relay gave this session.
func (c *Conn) UserID() uint8 { return c.uid }

// Done is closed when the session ended; Err then says why (nil: closed here).
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err returns why the session ended.
func (c *Conn) Err() error {
	select {
	case <-c.done:
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.err
	default:
		return nil
	}
}

// Admitted reports whether the relay told this session it is in the room, and
// the user ID of the owner as the relay announced it (0: no owner is here).
func (c *Conn) Admitted() (admitted bool, ownerUID uint8) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.haveSt && c.status == proto.StatusAdmitted, c.hostID
}

// Status returns the last Status code the relay sent (and whether one came).
func (c *Conn) Status() (code byte, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status, c.haveSt
}

// SetRaw sets a function called for payloads the Controller does not handle
// (voice, roster, pairwise messages). It must not block.
func (c *Conn) SetRaw(f func(payload []byte)) {
	c.mu.Lock()
	c.other = f
	c.mu.Unlock()
}

// SendPayload seals and sends one payload.
func (c *Conn) SendPayload(pl []byte) error {
	dg, err := c.ps.AppendData(nil, pl)
	if err != nil {
		return err
	}
	to := c.remote.Load()
	_, err = c.sock.WriteToUDPAddrPort(dg, *to)
	return err
}

func (c *Conn) sendPing() {
	p := proto.Ping{TimestampMs: uint64(time.Now().UnixMilli())}
	binary.BigEndian.PutUint64(p.Echo[:], c.token.Load())
	_ = c.SendPayload(proto.AppendPing(nil, p))
}

func (c *Conn) pingLoop() {
	t := time.NewTicker(c.cfg.PingEvery)
	defer t.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-t.C:
			c.sendPing()
		}
	}
}

func (c *Conn) readLoop() {
	buf := make([]byte, udpsock.ReadBufSize) // an oversized datagram is an ordinary drop
	var re udpsock.ReadErrors
	for {
		n, _, err := c.sock.ReadFromUDPAddrPort(buf)
		if err != nil {
			if re.Handle(err) {
				c.end(nil)
				return
			}
			continue
		}
		re.OK()
		pl, _, err := c.ps.Open(nil, buf[:n])
		if err != nil || len(pl) == 0 {
			continue
		}
		if c.ctl.Handle(pl) {
			continue
		}
		switch pl[0] {
		case proto.MsgStatus:
			if st, host, err := proto.ParseStatus(pl); err == nil {
				c.mu.Lock()
				c.status, c.hostID, c.haveSt = st, host, true
				c.mu.Unlock()
			}
		case proto.MsgBye:
			c.end(ErrEnded)
			return
		case proto.MsgPong:
			// A new roaming token: show the relay that we receive here, at once.
			if _, tok, err := proto.ParsePong(pl); err == nil {
				if old := c.token.Swap(binary.BigEndian.Uint64(tok[:])); old != binary.BigEndian.Uint64(tok[:]) {
					c.sendPing()
				}
			}
		default:
			c.mu.Lock()
			f := c.other
			c.mu.Unlock()
			if f != nil {
				f(pl)
			}
		}
	}
}

func (c *Conn) end(err error) {
	c.once.Do(func() {
		c.mu.Lock()
		c.err = err
		c.mu.Unlock()
		close(c.done)
		c.sock.Close()
	})
}

// Close says goodbye (a leave) and closes the session.
func (c *Conn) Close() {
	select {
	case <-c.done:
		return
	default:
	}
	pl := proto.AppendBye(nil, proto.ByeLeave)
	for i := 0; i < 3; i++ {
		_ = c.SendPayload(pl)
	}
	c.end(nil)
	c.wg.Wait()
}

// Abandon closes the socket without a Bye, as a crash or a lost network
// would.
func (c *Conn) Abandon() {
	c.end(nil)
	c.wg.Wait()
}

// TestLocalAddr is the loopback address of the session's socket: what a test
// needs to play a stranger who found the port.
func (c *Conn) TestLocalAddr() netip.AddrPort {
	a := c.sock.LocalAddrPort()
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), a.Port())
}
