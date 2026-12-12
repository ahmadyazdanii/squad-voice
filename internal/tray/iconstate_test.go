package tray

import (
	"testing"
	"time"
)

func TestIconFor(t *testing.T) {
	room := State{InRoom: true}
	with := func(f func(*State)) State { s := room; f(&s); return s }
	cases := []struct {
		name string
		s    State
		want Icon
	}{
		{"home", State{}, Icon{Kind: IconHome}},
		{"home ignores stray flags", State{Muted: true, Sharing: true}, Icon{Kind: IconHome}},
		{"connecting", State{Connecting: true}, Icon{Kind: IconConnecting}},
		{"waiting", State{Waiting: true}, Icon{Kind: IconConnecting}},
		{"reconnecting beats muted", with(func(s *State) { s.Reconnecting = true; s.Muted = true }), Icon{Kind: IconConnecting}},
		{"server muted beats all", with(func(s *State) {
			s.ServerMuted = true
			s.Deafened = true
			s.Muted = true
			s.Talking = true
			s.Sharing = true
		}), Icon{Kind: IconServerMuted}},
		{"deafened beats muted", with(func(s *State) { s.Deafened = true; s.Muted = true; s.Sharing = true }), Icon{Kind: IconDeafened}},
		{"muted", with(func(s *State) { s.Muted = true; s.Talking = true }), Icon{Kind: IconMuted}},
		{"talking", with(func(s *State) { s.Talking = true }), Icon{Kind: IconTalking}},
		{"talking and sharing", with(func(s *State) { s.Talking = true; s.Sharing = true }), Icon{Kind: IconTalking, Sharing: true}},
		{"idle", room, Icon{Kind: IconIdle}},
		{"idle and sharing", with(func(s *State) { s.Sharing = true }), Icon{Kind: IconIdle, Sharing: true}},
		// Push-to-talk with the key up is not muted: the engine reports no
		// Muted and no Talking, which is idle.
		{"ptt key up", room, Icon{Kind: IconIdle}},
	}
	for _, c := range cases {
		if got := IconFor(c.s); got != c.want {
			t.Errorf("%s: got %+v want %+v", c.name, got, c.want)
		}
	}
}

type fakeClock struct{ now time.Time }

func (c *fakeClock) advance(d time.Duration) { c.now = c.now.Add(d) }

func TestDebounce(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1000, 0)}
	d := &Debounce{OnAfter: TalkShowAfter, OffAfter: TalkHideAfter}
	step := func(raw bool, advance time.Duration, wantShown bool, wantWait time.Duration) {
		t.Helper()
		clk.advance(advance)
		shown, wait := d.Update(clk.now, raw)
		if shown != wantShown || wait != wantWait {
			t.Fatalf("at +%v raw=%v: shown=%v wait=%v, want %v %v", advance, raw, shown, wait, wantShown, wantWait)
		}
	}
	ms := time.Millisecond
	step(false, 0, false, 0)
	// A blip shorter than 150 ms never shows.
	step(true, 0, false, 150*ms)
	step(true, 100*ms, false, 50*ms)
	step(false, 20*ms, false, 0)
	// Sustained talking shows after 150 ms.
	step(true, 10*ms, false, 150*ms)
	step(true, 149*ms, false, 1*ms)
	step(true, 1*ms, true, 0)
	// Short pauses (under 400 ms) do not hide it, and restart the clock.
	step(false, 50*ms, true, 400*ms)
	step(false, 300*ms, true, 100*ms)
	step(true, 50*ms, true, 0)
	step(false, 10*ms, true, 400*ms)
	step(false, 399*ms, true, 1*ms)
	step(false, 1*ms, false, 0)
	// Flapping input produces no output change.
	for i := 0; i < 20; i++ {
		wait := time.Duration(0)
		if i%2 == 0 {
			wait = 150 * ms
		}
		step(i%2 == 0, 40*ms, false, wait)
	}
	d.Reset()
	step(false, 0, false, 0)
}

func TestDebounceLimitsUpdates(t *testing.T) {
	// Input flipping every 30 ms for 5 s: the shown value changes rarely.
	clk := &fakeClock{now: time.Unix(0, 0)}
	d := &Debounce{OnAfter: TalkShowAfter, OffAfter: TalkHideAfter}
	changes, last := 0, false
	for i := 0; i < 5000/30; i++ {
		clk.advance(30 * time.Millisecond)
		shown, _ := d.Update(clk.now, i%2 == 0)
		if shown != last {
			changes++
			last = shown
		}
	}
	if changes != 0 {
		t.Fatalf("%d changes", changes)
	}
}
