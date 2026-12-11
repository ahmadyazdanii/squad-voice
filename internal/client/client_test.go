package client

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLossTracker(t *testing.T) {
	now := time.Now().UnixNano()
	var l lossTracker
	// in order: no loss
	for i := 0; i < 100; i++ {
		l.observe(1, uint16(i), now)
	}
	if p := l.percent(now); p != 0 {
		t.Fatal(p)
	}
	// 10 of the next 100 never arrive
	var l2 lossTracker
	for i := 0; i < 100; i++ {
		if i%10 == 5 {
			continue
		}
		l2.observe(1, uint16(i), now)
	}
	if p := l2.percent(now); p < 8 || p > 12 {
		t.Fatalf("loss %d%%, want about 10%%", p)
	}
	// reordering and duplicates are not loss
	var l3 lossTracker
	order := []uint16{0, 1, 3, 2, 5, 4, 7, 6, 8, 8, 9, 11, 10}
	for _, s := range order {
		l3.observe(1, s, now)
	}
	if p := l3.percent(now); p != 0 {
		t.Fatalf("reorder counted as %d%% loss", p)
	}
	// sequence wrap-around
	var l4 lossTracker
	for i := 0; i < 20; i++ {
		l4.observe(1, uint16(65530+i), now)
	}
	if p := l4.percent(now); p != 0 {
		t.Fatalf("wrap counted as %d%% loss", p)
	}
	// a restarted sender (huge jump) resyncs instead of reporting 100% loss
	l4.observe(1, 30000, now)
	if p := l4.percent(now); p > 5 {
		t.Fatalf("resync reported %d%%", p)
	}
	// stale senders drop out of the estimate
	if p := l2.percent(now + int64(10*time.Second)); p != 0 {
		t.Fatal("stale sender still counted")
	}
	// two senders are summed independently
	var l5 lossTracker
	for i := 0; i < 100; i++ {
		l5.observe(1, uint16(i), now)
		if i%2 == 0 {
			l5.observe(2, uint16(i/2*2), now) // sender 2 skips every other seq
		}
	}
	if p := l5.percent(now); p < 20 || p > 30 {
		t.Fatalf("combined loss %d%%", p)
	}
	// seq only counts sent frames: a silence gap in time is not loss
	var l6 lossTracker
	for i := 0; i < 50; i++ {
		l6.observe(3, uint16(i), now)
	}
	for i := 50; i < 100; i++ {
		l6.observe(3, uint16(i), now+int64(2*time.Second))
	}
	if p := l6.percent(now + int64(2*time.Second)); p != 0 {
		t.Fatalf("talkspurt pause counted as %d%% loss", p)
	}
}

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
