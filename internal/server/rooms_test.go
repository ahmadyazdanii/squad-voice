package server

import (
	"testing"
	"time"
)

// What several rooms of one relay share (docs/14): the send cap, the bound on
// handshake work, and the session IDs. All with explicit times.

// drive asks for every room's traffic in steps of 2 ms for d, and returns the
// bytes each got. ask is the bytes a second each room wants to send as bulk;
// voice is what the first room sends as voice besides.
func drive(c *egressCap, rooms []*egressRoom, ask []int, voice int, d time.Duration) (got []int, voiceGot int) {
	const step = 2 * time.Millisecond
	const size = 1000
	t0 := time.Unix(1_000_000, 0)
	got = make([]int, len(rooms))
	owed := make([]int, len(rooms)+1)
	for i := 0; time.Duration(i)*step < d; i++ {
		now := t0.Add(time.Duration(i) * step)
		for owed[len(rooms)] += voice / 500; owed[len(rooms)] >= size; owed[len(rooms)] -= size {
			if c.allowRoomAt(rooms[0], now, size, egressVoice) {
				voiceGot += size
			}
		}
		for j := range rooms {
			// the rooms take turns at going first
			r := (i + j) % len(rooms)
			for owed[r] += ask[r] / 500; owed[r] >= size; owed[r] -= size {
				if c.allowRoomAt(rooms[r], now, size, egressBulk) {
					got[r] += size
				}
			}
		}
	}
	return got, voiceGot
}

func newShared(bps int64, n int) (*egressCap, []*egressRoom) {
	c := newEgressCap(bps)
	var rooms []*egressRoom
	for range n {
		rooms = append(rooms, c.join())
	}
	return c, rooms
}

// near reports whether got is within 3 % of want.
func near(got, want int) bool { return got >= want*97/100 && got <= want*103/100 }

func TestEgressSharesBulkEquallyAfterVoice(t *testing.T) {
	const cap, d = 200_000, 20 * time.Second
	const all = cap * 20
	t.Run("rooms that want more than their share get the same", func(t *testing.T) {
		c, rooms := newShared(cap, 4)
		got, _ := drive(c, rooms, []int{2_000_000, 500_000, 100_000, 0}, 0, d)
		for i := range 3 {
			if !near(got[i], all/3) {
				t.Errorf("room %d got %d of %d, want a third", i, got[i], all)
			}
		}
		if got[3] != 0 {
			t.Errorf("a room that asked for nothing got %d", got[3])
		}
	})
	t.Run("what one does not use goes to the others", func(t *testing.T) {
		c, rooms := newShared(cap, 3)
		got, _ := drive(c, rooms, []int{1_000_000, 1_000_000, 20_000}, 0, d)
		if !near(got[2], 20_000*20) {
			t.Errorf("the small room got %d of the %d it asked for", got[2], 20_000*20)
		}
		for i := range 2 {
			if !near(got[i], (all-20_000*20)/2) {
				t.Errorf("room %d got %d, want half of the rest", i, got[i])
			}
		}
	})
	t.Run("voice comes first and the rest is split", func(t *testing.T) {
		c, rooms := newShared(cap, 2)
		got, voice := drive(c, rooms, []int{1_000_000, 1_000_000}, 80_000, d)
		if voice != 80_000*20 {
			t.Errorf("voice got %d of %d", voice, 80_000*20)
		}
		for i := range 2 {
			if !near(got[i], (all-80_000*20)/2) {
				t.Errorf("room %d got %d, want half of what voice left", i, got[i])
			}
		}
	})
	t.Run("a room alone is as without rooms", func(t *testing.T) {
		c, rooms := newShared(cap, 5)
		alone := newEgressCap(cap)
		t0 := time.Unix(1_000_000, 0)
		for i := range 20_000 {
			now := t0.Add(time.Duration(i) * 700 * time.Microsecond)
			class := []int{egressBulk, egressBulk, egressVoice, egressBulk, egressControl}[i%5]
			n := 100 + i*37%1100
			if a, b := c.allowRoomAt(rooms[2], now, n, class), alone.allowAt(now, n, class); a != b {
				t.Fatalf("datagram %d: %v with other rooms idle, %v alone", i, a, b)
			}
		}
	})
	t.Run("a room that stops leaves the sharing", func(t *testing.T) {
		c, rooms := newShared(cap, 2)
		drive(c, rooms, []int{1_000_000, 1_000_000}, 0, time.Second)
		rooms[1].leave()
		if len(c.rooms) != 1 || c.rooms[0] != rooms[0] {
			t.Fatal("still in the list")
		}
		(*egressRoom)(nil).leave() // a room without a cap
	})
}

// A room's own reserve is never taken by the others, and all of them together do
// not get past the shared rate plus the reserves.
func TestWorkBound(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	for _, proven := range []bool{true, false} {
		w := NewWorkBound()
		a, b, c := w.Room(), w.Room(), w.Room()
		take := func(room func(bool, time.Time) bool) (n int) {
			for room(proven, now) {
				n++
			}
			return n
		}
		reserve, shared := int(reserveProvenBurst), int(relayProvenBurst)
		if !proven {
			reserve, shared = int(reserveUnprovenBurst), int(relayUnprovenBurst)
		}
		if got := take(a); got != reserve+shared {
			t.Fatalf("proven %v: the first room took %d, want %d", proven, got, reserve+shared)
		}
		if gb, gc := take(b), take(c); gb != reserve || gc != reserve {
			t.Fatalf("proven %v: after a flood elsewhere a room has %d and %d, want its reserve %d", proven, gb, gc, reserve)
		}
	}
	// One room's own limits let less through than the shared bound has, so one
	// room cannot use it up.
	if relayProvenRate < 2*globalRate || relayUnprovenRate < 2*unprovenRate {
		t.Fatal("the shared bound is not above one room's")
	}
}

type takenIDs struct {
	refuse   int
	claimed  []uint32
	released []uint32
}

func (f *takenIDs) Claim(id uint32) bool {
	f.claimed = append(f.claimed, id)
	return len(f.claimed) > f.refuse
}
func (f *takenIDs) Release(id uint32) { f.released = append(f.released, id) }

// A room takes a session ID only when the relay says no other room has it.
func TestSessionIDAnotherRoomHasIsNotTaken(t *testing.T) {
	ids := &takenIDs{refuse: 3}
	s := &Server{sessions: map[uint32]*sess{}, rel: &relayState{cfg: RelayConfig{SessionIDs: ids}}}
	sid := s.newSessionIDLocked()
	if len(ids.claimed) != 4 || sid != ids.claimed[3] {
		t.Fatalf("claimed %d IDs", len(ids.claimed))
	}
	s.releaseSessionID(sid)
	if len(ids.released) != 1 || ids.released[0] != sid {
		t.Fatal("not released")
	}
}
