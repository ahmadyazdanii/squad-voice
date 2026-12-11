package hotkey

import "testing"

func keys(down ...uint8) func(uint8) bool {
	return func(vk uint8) bool {
		for _, d := range down {
			if d == vk {
				return true
			}
		}
		return false
	}
}

func TestTrackerPressRelease(t *testing.T) {
	var tr Tracker
	tr.SetBindings([NumActions]Binding{ActionPTT: DefaultPTT, ActionMute: DefaultMute})
	if ev := tr.Poll(keys()); len(ev) != 0 {
		t.Fatalf("idle events %v", ev)
	}
	ev := tr.Poll(keys(VKXButton1))
	if len(ev) != 1 || ev[0] != (Event{ActionPTT, true}) {
		t.Fatalf("press: %v", ev)
	}
	if ev := tr.Poll(keys(VKXButton1)); len(ev) != 0 {
		t.Fatalf("repeat: %v", ev)
	}
	ev = tr.Poll(keys())
	if len(ev) != 1 || ev[0] != (Event{ActionPTT, false}) {
		t.Fatalf("release: %v", ev)
	}
}

func TestTrackerModifiers(t *testing.T) {
	var tr Tracker
	tr.SetBindings([NumActions]Binding{ActionMute: DefaultMute})
	if ev := tr.Poll(keys('M')); len(ev) != 0 {
		t.Fatalf("M alone must not trigger: %v", ev)
	}
	if ev := tr.Poll(keys('M', VKControl)); len(ev) != 0 {
		t.Fatalf("Ctrl+M must not trigger: %v", ev)
	}
	ev := tr.Poll(keys('M', VKControl, VKShift))
	if len(ev) != 1 || !ev[0].Down {
		t.Fatalf("chord: %v", ev)
	}
	ev = tr.Poll(keys('M', VKControl)) // modifier released first
	if len(ev) != 1 || ev[0].Down {
		t.Fatalf("release by modifier: %v", ev)
	}
}

func TestTrackerOnlyQueriesBoundKeys(t *testing.T) {
	var tr Tracker
	tr.SetBindings([NumActions]Binding{ActionPTT: DefaultPTT})
	seen := map[uint8]bool{}
	tr.Poll(func(vk uint8) bool { seen[vk] = true; return false })
	if len(seen) != 1 || !seen[VKXButton1] {
		t.Fatalf("queried %v", seen)
	}
}

func TestTrackerPollDoesNotAllocate(t *testing.T) {
	var tr Tracker
	tr.SetBindings([NumActions]Binding{ActionPTT: DefaultPTT, ActionMute: DefaultMute})
	k := keys(VKXButton1)
	if n := testing.AllocsPerRun(100, func() { tr.Poll(k) }); n != 0 {
		t.Fatalf("allocs %v", n)
	}
}

func TestNames(t *testing.T) {
	cases := map[string]Binding{
		"Mouse4":        DefaultPTT,
		"Ctrl+Shift+M":  DefaultMute,
		"Alt+F5":        {Key: 0x74, Mods: ModAlt},
		"Num3":          {Key: 0x63},
		"Space":         {Key: 0x20},
		"Not set":       {},
		"Ctrl+Key 0xE8": {Key: 0xE8, Mods: ModCtrl},
	}
	for want, b := range cases {
		if got := b.String(); got != want {
			t.Errorf("%v: got %q want %q", b, got, want)
		}
	}
}

func TestCapture(t *testing.T) {
	var c Capturer
	// Mouse4 is already down when capture starts: ignored until released.
	if _, done, _ := c.Feed(keys(VKXButton1)); done {
		t.Fatal("init frame must not finish")
	}
	if _, done, _ := c.Feed(keys(VKXButton1)); done {
		t.Fatal("held key must be ignored")
	}
	if _, done, _ := c.Feed(keys(VKLButton)); done {
		t.Fatal("left button must not be bindable")
	}
	b, done, cancelled := c.Feed(keys(VKControl, 'G'))
	if !done || cancelled || b != (Binding{Key: 'G', Mods: ModCtrl}) {
		t.Fatalf("got %v %v %v", b, done, cancelled)
	}
	var c2 Capturer
	c2.Feed(keys())
	if _, done, cancelled := c2.Feed(keys(VKEscape)); !done || !cancelled {
		t.Fatal("escape must cancel")
	}
}

func TestCaptureLoneModifier(t *testing.T) {
	var c Capturer
	c.Feed(keys())
	if _, done, _ := c.Feed(keys(0xA2)); done {
		t.Fatal("must wait for release")
	}
	b, done, cancelled := c.Feed(keys())
	if !done || cancelled || b != (Binding{Key: 0xA2}) {
		t.Fatalf("got %v %v %v", b, done, cancelled)
	}
	if b.String() != "Left Ctrl" {
		t.Fatal(b.String())
	}
}

func TestCaptureModifierComboIsNotLone(t *testing.T) {
	var c Capturer
	c.Feed(keys())
	c.Feed(keys(0xA2, VKControl))
	b, done, _ := c.Feed(keys(0xA2, VKControl, 'M'))
	if !done || b != (Binding{Key: 'M', Mods: ModCtrl}) {
		t.Fatalf("got %v %v", b, done)
	}
}

func TestFreshBindingWaitsForRelease(t *testing.T) {
	var tr Tracker
	tr.SetBindings([NumActions]Binding{ActionMute: {Key: 'V'}})
	if ev := tr.Poll(keys('V')); len(ev) != 0 {
		t.Fatalf("held key from the capture must not fire: %v", ev)
	}
	tr.Poll(keys())
	if ev := tr.Poll(keys('V')); len(ev) != 1 || !ev[0].Down {
		t.Fatalf("after release it must work: %v", ev)
	}
	// Re-applying the same bindings must not suppress a held key.
	tr.SetBindings([NumActions]Binding{ActionMute: {Key: 'V'}})
	if ev := tr.Poll(keys('V')); len(ev) != 0 || !tr.Held(ActionMute) {
		t.Fatal("unchanged bindings must keep state")
	}
}

func TestShareActionFiresAndIsUnboundByDefault(t *testing.T) {
	var tr Tracker
	// Unbound (the zero Binding) never fires, whatever is held.
	tr.SetBindings([NumActions]Binding{ActionMute: DefaultMute})
	if ev := tr.Poll(keys(0x53, VKControl, VKShift, VKMenu)); len(ev) != 0 {
		t.Fatalf("unbound share fired: %v", ev)
	}
	tr.SetBindings([NumActions]Binding{ActionShare: {Key: 'S', Mods: ModCtrl | ModAlt}})
	if ev := tr.Poll(keys()); len(ev) != 0 { // release first (suppress), then press
		t.Fatalf("idle: %v", ev)
	}
	if ev := tr.Poll(keys('S', VKControl)); len(ev) != 0 {
		t.Fatalf("missing modifier fired: %v", ev)
	}
	ev := tr.Poll(keys('S', VKControl, VKMenu))
	if len(ev) != 1 || ev[0] != (Event{ActionShare, true}) {
		t.Fatalf("press: %v", ev)
	}
	ev = tr.Poll(keys())
	if len(ev) != 1 || ev[0] != (Event{ActionShare, false}) {
		t.Fatalf("release: %v", ev)
	}
	if ActionShare.String() == "?" || NumActions != 4 {
		t.Fatalf("action table: %q, %d actions", ActionShare.String(), NumActions)
	}
}
