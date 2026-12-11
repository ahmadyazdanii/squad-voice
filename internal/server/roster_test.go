package server

import (
	"testing"
	"time"
)

// rosterRig drives sendRosterIfDue with a fake clock and counts sends.
type rosterRig struct {
	s    *Server
	rs   rosterState
	t0   time.Time
	room []*sess
}

func newRosterRig() *rosterRig {
	r := &rosterRig{s: &Server{}, t0: time.Unix(5000, 0)}
	r.s.tm = Timings{}
	r.s.tm.fill()
	r.setRoom()
	return r
}

func (r *rosterRig) setRoom() { r.s.room.Store(&r.room) }

func (r *rosterRig) join(uid uint8, name string) *sess {
	sc := &sess{uid: uid, name: name}
	r.room = append(r.room, sc)
	r.setRoom()
	return sc
}

// at runs the maintenance step at sec seconds and reports whether a roster went out.
func (r *rosterRig) at(sec float64, forced bool) bool {
	before := r.s.rosterSends.Load()
	r.s.sendRosterIfDue(&r.rs, r.t0.Add(time.Duration(sec*float64(time.Second))), forced)
	return r.s.rosterSends.Load() != before
}

// sends lists, for a run of ticks every 100 ms, the seconds at which a roster went out.
func (r *rosterRig) sends(from, to float64) (out []float64) {
	for ms := int(from * 1000); ms <= int(to*1000); ms += 100 {
		if r.at(float64(ms)/1000, false) {
			out = append(out, float64(ms)/1000)
		}
	}
	return
}

func eq(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestRosterCadence(t *testing.T) {
	r := newRosterRig()
	a := r.join(1, "Alex")
	// A joiner is sent at once, repeated once after 1 s, then every 5 s.
	if got, want := r.sends(0, 12), []float64{0, 1, 6, 11}; !eq(got, want) {
		t.Fatalf("idle sends %v, want %v", got, want)
	}

	// Another join goes out within one tick (not after the idle interval).
	r.join(2, "Sara")
	if got := r.sends(12, 12.5); !eq(got, []float64{12}) {
		t.Fatalf("join sends %v", got)
	}

	// Only ping and loss values changed: wait for the 3 s interval.
	if got := r.sends(12.6, 14); !eq(got, []float64{13}) {
		t.Fatalf("repeat sends %v", got)
	}
	a.rttMs.Store(40)
	a.lossPct.Store(3)
	// The last send was at 13.0, so the new values go out at 16.0.
	if got := r.sends(14.1, 20); !eq(got, []float64{16}) {
		t.Fatalf("value-change sends %v, want [16]", got)
	}
	// The values were sent, so the idle interval starts again.
	if got := r.sends(16.1, 22); !eq(got, []float64{21}) {
		t.Fatalf("after values %v", got)
	}

	// Each shape change is sent at once: mute, deafen, server-mute, rename, host flag, leave.
	changes := []func(){
		func() { a.muted.Store(true) },
		func() { a.deaf.Store(true) },
		func() { a.srvMuted.Store(true) },
		func() { a.name = "Alex2" },
		func() { r.room = r.room[:1]; r.setRoom() },
	}
	now := 30.0
	for i, f := range changes {
		f()
		if !r.at(now, false) {
			t.Fatalf("change %d was not sent at once", i)
		}
		// and a second change within 100 ms is coalesced, then still sent
		r.at(now+0.05, false)
		now += 10
	}
	// A forced request (join accepted, etc.) is honoured even without a visible change.
	if !r.at(now, true) {
		t.Fatal("forced send ignored")
	}
}

func TestRosterForcedSendsAreCoalesced(t *testing.T) {
	r := newRosterRig()
	r.join(1, "Alex")
	r.at(0, false)
	n := r.s.rosterSends.Load()
	// A burst of requests inside one gap makes one send, and the last request is not lost.
	for ms := 10; ms < 100; ms += 10 {
		if r.at(float64(ms)/1000, true) {
			t.Fatalf("sent inside the gap at %d ms", ms)
		}
	}
	if !r.at(0.1, false) || r.s.rosterSends.Load() != n+1 {
		t.Fatal("the pending request was not sent after the gap")
	}
}

func TestRosterRevisionOnlyAdvancesOnChange(t *testing.T) {
	r := newRosterRig()
	a := r.join(1, "Alex")
	r.at(0, false)
	rev := r.s.rosterRev
	r.sends(0.1, 12) // repeat and idle sends of identical content
	if r.s.rosterRev != rev {
		t.Fatalf("revision advanced %d -> %d without a change", rev, r.s.rosterRev)
	}
	a.rttMs.Store(9)
	r.sends(12.1, 16)
	if r.s.rosterRev != rev+1 {
		t.Fatalf("revision %d after a ping change, want %d", r.s.rosterRev, rev+1)
	}
}
