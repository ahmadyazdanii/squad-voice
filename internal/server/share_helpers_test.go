package server

import (
	"sync"
	"testing"
	"time"

	"squadvoice/internal/proto"
)

// sclient is a raw client that keeps itself alive (ping, and any message
// registered with keep) and records every payload it receives. Its two
// goroutines (a reader and a pinger) run inside the bubble of the test.
type sclient struct {
	*rawClient
	mu    sync.Mutex
	in    []got
	keep  [][]byte
	state byte                 // the State of the pings (PingMusic, PingDeafened, ...)
	tok   [proto.TokenLen]byte // the newest roaming token a Pong carried; pings echo it
	stop  chan struct{}
	wg    sync.WaitGroup
	once  sync.Once
}

type got struct {
	at time.Time
	p  []byte
}

// keepEvery is how often an sclient pings and refreshes its kept messages.
const keepEvery = 300 * time.Millisecond

// shareMember joins a raw member client and waits until it is in the roster.
func (h *host) shareMember(t *testing.T) *sclient {
	t.Helper()
	rc := h.rawMember(t, kp(t), uint64(time.Now().UnixMilli()))
	if !rc.tryHandshake() {
		t.Fatal("handshake")
	}
	rc.send(proto.AppendPing(nil, proto.Ping{}))
	c := &sclient{rawClient: rc, stop: make(chan struct{})}
	c.wg.Add(2)
	go func() { defer c.wg.Done(); c.readLoop() }()
	go func() { defer c.wg.Done(); c.pingLoop() }()
	t.Cleanup(c.close)
	until(t, "member admitted", func() bool {
		for _, u := range h.srv.Users() {
			if u.ID == rc.uid {
				return true
			}
		}
		return false
	})
	return c
}

// halt makes the client fall silent: no more pings, no more kept messages. Its
// socket stays open and keeps recording what arrives there.
func (c *sclient) halt() { c.once.Do(func() { close(c.stop) }) }

// close halts the client and closes its socket.
func (c *sclient) close() {
	c.halt()
	c.conn.Close()
	c.wg.Wait()
}

func (c *sclient) pingLoop() {
	tk := time.NewTicker(keepEvery)
	defer tk.Stop()
	for {
		select {
		case <-c.stop:
			return
		case now := <-tk.C:
			c.mu.Lock()
			st, tok := c.state, c.tok
			c.mu.Unlock()
			c.send(proto.AppendPing(nil, proto.Ping{TimestampMs: uint64(now.UnixMilli()), State: st, Echo: tok}))
			// Sent under the lock: once dropKeep returns, no refresh of a
			// dropped message is still on its way.
			c.mu.Lock()
			for _, m := range c.keep {
				c.send(m)
			}
			c.mu.Unlock()
		}
	}
}

func (c *sclient) readLoop() {
	c.conn.SetReadDeadline(time.Time{}) // the handshake left one behind
	buf := make([]byte, 2000)
	for {
		n, _, err := c.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		if pl, _, err := c.ps.Open(nil, buf[:n]); err == nil && len(pl) > 0 {
			c.mu.Lock()
			c.in = append(c.in, got{time.Now(), pl})
			if _, tok, err := proto.ParsePong(pl); err == nil {
				c.tok = tok
			}
			c.mu.Unlock()
		}
	}
}

// keepSending repeats msg every few hundred milliseconds (a share's state, a watch).
func (c *sclient) keepSending(msg []byte) {
	c.mu.Lock()
	c.keep = append(c.keep, msg)
	c.mu.Unlock()
	c.send(msg)
}

// dropKeep stops the periodic refresh of every kept message. When it returns
// the loop has sent none of them since, so a following send is the last word.
func (c *sclient) dropKeep() {
	c.mu.Lock()
	c.keep = nil
	c.mu.Unlock()
}

func (c *sclient) clear() {
	c.mu.Lock()
	c.in = nil
	c.mu.Unlock()
}

// find returns every received payload of type ty accepted by ok.
func (c *sclient) find(ty byte, ok func([]byte) bool) [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out [][]byte
	for _, g := range c.in {
		if g.p[0] == ty && (ok == nil || ok(g.p)) {
			out = append(out, g.p)
		}
	}
	return out
}

func (c *sclient) count(ty byte) int { return len(c.find(ty, nil)) }

// lastCaps returns the newest Caps received.
func (c *sclient) lastCaps() (proto.Caps, bool) {
	l := c.find(proto.MsgCaps, nil)
	if len(l) == 0 {
		return proto.Caps{}, false
	}
	cp, err := proto.ParseCaps(l[len(l)-1])
	return cp, err == nil
}

// waitCaps waits until the newest Caps has the given reason (and MayShare iff reason is ShareOK).
func (c *sclient) waitCaps(t *testing.T, reason uint8) {
	t.Helper()
	want := uint32(proto.CapScreenShare)
	if reason == proto.ShareOK {
		want |= proto.CapMayShare
	}
	advanceUntil(t, 2*time.Second, 10*time.Millisecond, "caps reason", func() bool {
		cp, ok := c.lastCaps()
		return ok && cp.Reason == reason && cp.Bits&0xFF == want
	})
}

// lastRoster returns the newest roster received.
func (c *sclient) lastRoster() []proto.RosterEntry {
	l := c.find(proto.MsgRoster, nil)
	if len(l) == 0 {
		return nil
	}
	_, us, err := proto.ParseRoster(l[len(l)-1], nil)
	if err != nil {
		return nil
	}
	return us
}

func (c *sclient) rosterFlags(uid uint8) (byte, bool) {
	for _, e := range c.lastRoster() {
		if e.ID == uid {
			return e.Flags, true
		}
	}
	return 0, false
}

func (c *sclient) waitFlags(t *testing.T, uid uint8, mask, want byte) {
	t.Helper()
	advanceUntil(t, 2*time.Second, 10*time.Millisecond, "roster flags", func() bool {
		f, ok := c.rosterFlags(uid)
		return ok && f&mask == want
	})
}

func shareMsg(epoch uint8) []byte {
	return proto.AppendShareState(nil, proto.ShareState{Flags: proto.ShareActive, Stream: epoch, Width: 1280, Height: 720, FPS: 30, Quality: 2})
}

func stopMsg(epoch uint8) []byte {
	return proto.AppendShareState(nil, proto.ShareState{Stream: epoch})
}

// startShare announces a share and keeps refreshing it.
func (c *sclient) startShare(t *testing.T, h *host, epoch uint8) {
	t.Helper()
	c.keepSending(shareMsg(epoch))
	h.waitSharing(t, c.uid, true)
}

func (h *host) waitSharing(t *testing.T, uid uint8, want bool) {
	t.Helper()
	until(t, "sharing state", func() bool {
		for _, u := range h.srv.Users() {
			if u.ID == uid {
				return u.Sharing == want
			}
		}
		return false
	})
}

// watch subscribes c to sharer's stream and keeps the subscription alive.
func (c *sclient) watch(t *testing.T, h *host, sharer *sclient) {
	t.Helper()
	c.keepSending(proto.AppendWatch(nil, proto.Watch{Sharer: sharer.uid, On: true}))
	until(t, "watching", func() bool {
		for _, u := range h.srv.Users() {
			if u.ID == c.uid {
				return u.Watching
			}
		}
		return false
	})
}

func (c *sclient) sendVideo(epoch uint8, seq uint16, size int, flags uint8) {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(seq)
	}
	c.send(appendVideoC2S(proto.VideoHeader{Stream: epoch, Seq: seq, Frame: seq, Frag: 0, Frags: 1, Flags: flags, TS: uint32(seq)}, data))
}

// videoSeqs returns the sequence numbers of the VideoS2C payloads received (optionally only retransmits).
func (c *sclient) videoSeqs(retransmit bool) []uint16 {
	var out []uint16
	for _, p := range c.find(proto.MsgVideoS2C, nil) {
		_, h, _, err := parseVideoS2C(p)
		if err == nil && (h.Flags&proto.VideoRetransmit != 0) == retransmit {
			out = append(out, h.Seq)
		}
	}
	return out
}

// feedbacks returns the SharerFeedback messages received.
func (c *sclient) feedbacks() []proto.SharerFeedback {
	var out []proto.SharerFeedback
	for _, p := range c.find(proto.MsgSharerFeedback, nil) {
		if f, err := proto.ParseSharerFeedback(p, nil); err == nil {
			out = append(out, f)
		}
	}
	return out
}

func (c *sclient) viewerFeedback(sharer *sclient, epoch uint8, flags uint8, nacks ...uint16) {
	c.send(proto.AppendViewerFeedback(nil, proto.ViewerFeedback{Sharer: sharer.uid, Stream: epoch, Flags: flags, Loss: 3, RecvKbps: 100, Nacks: nacks}))
}

// sessOf returns the server session of a user.
func (h *host) sessOf(t testing.TB, uid uint8) *sess {
	t.Helper()
	for _, sc := range *h.srv.room.Load() {
		if sc.uid == uid {
			return sc
		}
	}
	t.Fatalf("no session for user %d", uid)
	return nil
}

func (h *host) user(t testing.TB, uid uint8) User {
	t.Helper()
	for _, u := range h.srv.Users() {
		if u.ID == uid {
			return u
		}
	}
	t.Fatalf("no user %d", uid)
	return User{}
}

func (h *host) streams() int { return int(h.srv.sh.streams.Load()) }
