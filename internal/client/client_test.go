package client

import (
	"net/netip"
	"os"
	"path/filepath"
	"squadvoice/internal/proto"
	"testing"
	"time"
)

func TestRoomStore(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "rooms.json")
	rs, err := OpenRoomStore(p)
	if err != nil {
		t.Fatal(err)
	}
	r := Room{HostKey: [32]byte{1}, Label: "Squad", Candidates: []netip.AddrPort{netip.MustParseAddrPort("1.2.3.4:5"), netip.MustParseAddrPort("[2001:db8::1]:7788")}, LastJoined: time.Unix(100, 0)}
	if err := rs.Upsert(r); err != nil {
		t.Fatal(err)
	}
	// a fresh invite updates the addresses and keeps the label
	r.Label = ""
	r.Candidates = []netip.AddrPort{netip.MustParseAddrPort("9.9.9.9:7788")}
	r.LastJoined = time.Unix(200, 0)
	rs.Upsert(r)
	rs2, err := OpenRoomStore(p)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := rs2.Get([32]byte{1})
	if !ok || got.Label != "Squad" || len(got.Candidates) != 1 || got.Candidates[0].String() != "9.9.9.9:7788" {
		t.Fatal(got)
	}
	rs2.Upsert(Room{HostKey: [32]byte{2}, Candidates: r.Candidates, LastJoined: time.Unix(300, 0)})
	l := rs2.List()
	if len(l) != 2 || l[0].HostKey != [32]byte{2} || l[0].Label == "" {
		t.Fatal(l)
	}
	rs2.Remove([32]byte{2})
	if len(rs2.List()) != 1 {
		t.Fatal("remove")
	}
	os.WriteFile(p, []byte("garbage"), 0o600)
	if _, err := OpenRoomStore(p); err == nil {
		t.Fatal("corrupt file accepted")
	}
}

func TestStartTwiceAndBadInvite(t *testing.T) {
	s := New(Config{})
	if s.ConnectInvite("nonsense") == nil {
		t.Fatal("bad invite accepted")
	}
	if s.ConnectRoom(Room{}) == nil {
		t.Fatal("empty room accepted")
	}
	s.Close()
	s.Close()
	if s.State() != StateEnded {
		t.Fatal(s.State())
	}
	if err := s.SendVoice(1, 0, []byte{1}); err == nil {
		t.Fatal("send before connect")
	}
}

func TestPongSmoothingIgnoresDuplicatesAndOldPongs(t *testing.T) {
	s := New(Config{})
	l := &link{s: s}
	l.pong(1000, 1020) // 20 ms
	if got := s.RTT(); got != 20*time.Millisecond {
		t.Fatal(got)
	}
	l.pong(2000, 2020)
	l.pong(2000, 2500) // duplicate of the same ping: ignored, not a 500 ms sample
	l.pong(1500, 1560) // older than the newest ping answered: ignored
	if got := s.RTT(); got != 20*time.Millisecond {
		t.Fatalf("duplicate or old pong changed RTT to %v", got)
	}
	// one 75 ms spike moves the shown value by a quarter of the jump only
	l.pong(3000, 3075)
	if got := s.RTT(); got < 30*time.Millisecond || got > 34*time.Millisecond {
		t.Fatalf("spike gives %v, want about 34 ms", got)
	}
	// and it settles again
	for i := uint64(4); i < 20; i++ {
		l.pong(i*1000, i*1000+20)
	}
	if got := s.RTT(); got < 20*time.Millisecond || got > 21*time.Millisecond {
		t.Fatalf("settled at %v", got)
	}
	// a pong from the future (clock confusion) is ignored
	l.pong(1<<40, 5)
	if got := s.RTT(); got > 21*time.Millisecond {
		t.Fatal(got)
	}
}

func TestLinkStatsStored(t *testing.T) {
	s := New(Config{})
	l := &link{s: s}
	if st := s.Status(); st.UpLossPct != -1 || st.DownLossPct != -1 {
		t.Fatalf("unknown expected, got %+v", st)
	}
	l.linkStats(proto.LinkStats{LossPercent: 4, JitterMs: 31})
	st := s.Status()
	if st.UpLossPct != 4 || st.UpJitterMs != 31 {
		t.Fatalf("%+v", st)
	}
	l.linkStats(proto.LinkStats{LossPercent: proto.LinkLossUnknown})
	if st := s.Status(); st.UpLossPct != -1 {
		t.Fatalf("%+v", st)
	}
}

// A roster (or any other sign that the session is connected) that arrives
// after HostRestarting must not erase the announcement: the host then goes
// silent, the guest reconnects, and it has to keep waiting for the update.
func TestHostRestartingSurvivesLaterRoster(t *testing.T) {
	s := New(Config{})
	m := &member{}
	m.inRoster.Store(true)
	s.mp.Store(m)
	l := &link{s: s}
	s.mu.Lock()
	s.fwdAdmitted = true
	s.mu.Unlock()
	s.setState(StateConnected, ReasonNone)

	s.noteHostRestarting(proto.AppendHostRestarting(nil, 60))
	l.admitted() // a roster that was already on its way
	s.maybeConnected()
	s.setState(StateReconnecting, ReasonNone) // the host went silent
	if !s.Status().HostRestarting {
		t.Fatal("the host update announcement was lost")
	}

	// A real reconnect clears it.
	s.setState(StateConnecting, ReasonNone)
	l.admitted()
	if st := s.Status(); st.State != StateConnected || st.HostRestarting {
		t.Fatalf("%+v", st)
	}
	s.setState(StateReconnecting, ReasonNone)
	if s.Status().HostRestarting {
		t.Fatal("stale announcement after a reconnect")
	}
}
