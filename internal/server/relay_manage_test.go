package server

// The server's side of the manage session: who is answered, what is kept, and the
// bounds. What the requests do is tested in internal/relay.

import (
	"sync"
	"testing"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/relaywire"
)

// stubRooms answers every request with an OK, and holds the requests while gate
// is set.
type stubRooms struct {
	mu    sync.Mutex
	calls int
	gate  chan struct{}
}

func (m *stubRooms) Manage(_ [32]byte, req []byte) []byte {
	m.mu.Lock()
	m.calls++
	gate := m.gate
	m.mu.Unlock()
	if gate != nil {
		<-gate
	}
	return relaywire.AppendRoomAck(nil, relaywire.RoomAck{Request: uint32(req[len(req)-2]) + 1})
}

func (m *stubRooms) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (r *slowRelay) rawInit(key proto.Keypair, mode uint8, ts uint64) *rawClient {
	r.t.Helper()
	return newRaw(r.t, r.srv.Addr(), r.ident, key, [32]byte{}, proto.InitPayload{Mode: mode, TimestampMs: ts})
}

type kept struct{ sessions, byInit, stamps, manageStamps int }

func keptState(s *Server) kept {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return kept{len(s.sessions), len(s.byInit), len(s.stamps), len(s.rel.manageStamps)}
}

// listRequest asks for the second page: the stub's answer takes its request ID
// from the byte before the offset.
func listRequest() []byte {
	return relaywire.AppendListRooms(nil, relaywire.ListRooms{Request: 7, Offset: relaywire.MaxRoomPage})
}

func TestRelayManageKeepsNoStateForAnyoneElse(t *testing.T) {
	bubble(t, func(t *testing.T) {
		st := &stubRooms{}
		r := newSlowRelay(t, func(c *RelayConfig) { c.Manage = st })
		owner, member, stranger := r.device(), r.device(), r.device()
		oc := r.claim(owner)
		r.member(owner, oc, member)
		before := keptState(r.srv)
		for _, d := range []*relayDevice{member, stranger} {
			c := r.rawInit(d.key, proto.ModeManage, uint64(time.Now().UnixMilli()))
			if c.tryHandshake() {
				t.Fatal("answered")
			}
		}
		if after := keptState(r.srv); after != before {
			t.Fatalf("state kept: %+v, was %+v", after, before)
		}
		uids := len(r.srv.Users())
		c := r.rawInit(owner.key, proto.ModeManage, uint64(time.Now().UnixMilli()))
		if !c.tryHandshake() || c.uid != 0 {
			t.Fatalf("the owner: user ID %d", c.uid)
		}
		c.send(nil)
		settle()
		after := keptState(r.srv)
		if after != (kept{before.sessions + 1, before.byInit + 1, before.stamps, 1}) || len(r.srv.Users()) != uids {
			t.Fatalf("a manage session: %+v, was %+v", after, before)
		}
		// Silent: gone after the timeout, with its session ID.
		advance(r.srv.tm.SilenceTimeout + r.srv.tm.Tick)
		settle()
		r.srv.mu.RLock()
		left := r.srv.rel.manage
		r.srv.mu.RUnlock()
		if left != nil || st.count() != 0 {
			t.Fatal("the silent manage session stayed")
		}
	})
}

// A room without a manager, which every room but the first is, answers the
// owner's manage session (it approves people there) and manages nothing on it.
func TestRelayManageNeedsAManager(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newSlowRelay(t)
		owner := r.device()
		r.claim(owner)
		before := keptState(r.srv)
		if r.rawInit(r.device().key, proto.ModeManage, uint64(time.Now().UnixMilli())+1).tryHandshake() {
			t.Fatal("a stranger was answered")
		}
		if after := keptState(r.srv); after != before {
			t.Fatalf("state kept: %+v, was %+v", after, before)
		}
		c := r.rawInit(owner.key, proto.ModeManage, uint64(time.Now().UnixMilli())+1)
		if !c.tryHandshake() {
			t.Fatal("the owner was not answered")
		}
		c.send(listRequest())
		settle()
		if got := c.drain(0); len(got) != 0 {
			t.Fatalf("a request to manage rooms was answered: %v", got)
		}
	})
}

// A forwarder that is not a relay does not know the mode, also from its own host.
func TestHostModeIgnoresManage(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		c := newRaw(t, h.addr(), h.ident, h.hostKey, [32]byte{}, proto.InitPayload{Mode: proto.ModeManage, TimestampMs: uint64(time.Now().UnixMilli()) + 1000})
		if c.tryHandshake() {
			t.Fatal("answered")
		}
	})
}

func TestRelayManageLimits(t *testing.T) {
	bubble(t, func(t *testing.T) {
		st := &stubRooms{}
		r := newSlowRelay(t, func(c *RelayConfig) { c.Manage = st })
		owner := r.device()
		r.claim(owner)
		session := func() *rawClient {
			c := r.rawInit(owner.key, proto.ModeManage, proto.DefaultStamper.Next())
			if !c.tryHandshake() {
				t.Fatal("not answered")
			}
			c.send(nil)
			settle()
			return c
		}
		c := session()
		ask := func(n int) {
			for range n {
				c.send(listRequest())
				settle()
			}
		}
		acks := func() int { return c.drain(0)[relaywire.MsgRoomAck] }
		ask(100)
		if n := acks(); n != 20 {
			t.Fatalf("%d of 100 requests at once were done, want 20", n)
		}
		advance(time.Second)
		ask(100)
		if n := acks(); n != 20 {
			t.Fatalf("%d more after a second, want 20", n)
		}

		// A stuck disk: one request in work and 16 waiting; the rest are dropped.
		advance(time.Second)
		st.mu.Lock()
		st.gate, st.calls = make(chan struct{}), 0
		st.mu.Unlock()
		ask(20)
		close(st.gate)
		settle()
		if n, m := acks(), st.count(); n != 17 || m != 17 {
			t.Fatalf("%d answers, %d calls, want 17", n, m)
		}

		// What waits for a session that is replaced meanwhile is not done, and the
		// request in work is not answered.
		advance(time.Second)
		st.mu.Lock()
		st.gate, st.calls = make(chan struct{}), 0
		st.mu.Unlock()
		ask(3)
		old := c
		c = session()
		close(st.gate)
		settle()
		if n := old.drain(0)[relaywire.MsgRoomAck]; n != 0 || st.count() != 1 {
			t.Fatalf("after the replacement: %d answers, %d calls", n, st.count())
		}
	})
}
