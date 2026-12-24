package ui

import (
	"image"
	"slices"
	"testing"
	"testing/synctest"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"

	"squadvoice/internal/config"
	"squadvoice/internal/engine"
)

// The grid of the home screen, measured on the drawn frame. Frames here have
// one pixel per dp.

// placed is where everything of the last frame is: by the name given with
// measured, and the click areas by their words.
type placed struct {
	marks, buttons map[string][]image.Rectangle
	clicks         []image.Rectangle
}

func placedOn(f *frames) placed {
	p := placed{marks: map[string][]image.Rectangle{}, buttons: map[string][]image.Rectangle{}}
	seen := map[input.SemanticID]bool{}
	var walk func(n input.SemanticNode)
	walk = func(n input.SemanticNode) {
		if seen[n.ID] {
			return
		}
		seen[n.ID] = true
		if d := n.Desc.Description; d != "" {
			p.marks[d] = append(p.marks[d], n.Desc.Bounds)
		}
		if n.Desc.Gestures&input.ClickGesture != 0 && n.Desc.Bounds.Dy() < f.h { // not the whole window
			p.clicks = append(p.clicks, n.Desc.Bounds)
			for _, c := range n.Children { // the word of a button is inside it
				if l := c.Desc.Label; l != "" {
					p.buttons[l] = append(p.buttons[l], n.Desc.Bounds)
				}
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, n := range f.r.AppendSemantics(nil) {
		walk(n)
	}
	for _, list := range p.marks {
		slices.SortFunc(list, func(a, b image.Rectangle) int { return a.Min.Y - b.Min.Y })
	}
	return p
}

// all returns the n places of a name.
func (p placed) all(t *testing.T, name string, n int) []image.Rectangle {
	t.Helper()
	if got := p.marks[name]; len(got) != n {
		t.Fatalf("%q: %d places, want %d: %v", name, len(got), n, got)
	}
	return p.marks[name]
}

func (p placed) one(t *testing.T, name string) image.Rectangle {
	t.Helper()
	return p.all(t, name, 1)[0]
}

// middle is twice the centre, so that halves do not get lost.
func middle(r image.Rectangle) image.Point { return r.Min.Add(r.Max) }

func near(a, b int) bool { return a-b <= 2 && b-a <= 2 } // within one dp, doubled

func homeSide(w int) int { return max(int(pagePad), (w-int(homeMaxWidth))/2) }

// gridApp has every kind of row: each button word, long and Persian names, a
// relay with a state of its own, this PC and friends' rooms.
func gridApp() *App {
	return roomsApp(func(f *fakeBackend) {
		f.relayViews["r1"] = eightRooms()
		f.relayViews["r2"] = []engine.RoomView{{Relay: "r2", Room: workID, Name: longRelayName, First: true, State: engine.RoomUnreachable}}
	}, func(s *config.Settings) { s.HostOn, s.HostRoom = "r1", hexID(gamesID) })
}

func TestHomeRowsShareTheColumns(t *testing.T) {
	for _, w := range []int{340, 420, 900} {
		synctest.Test(t, func(t *testing.T) {
			a := gridApp()
			f := &frames{w: w, h: 2400}
			shownHome(a, f)
			p := placedOn(f)
			left, right := homeSide(w), w-homeSide(w)
			inLeft, inRight := left+int(cardPadX), right-int(cardPadX)
			text := inLeft + int(colLead+gapLead)

			const rooms, relays, friends = 10, 2, 2
			actions := p.all(t, "action", rooms+1+friends)
			for _, r := range actions {
				if r.Max.X != inRight-int(colTrail+gapTrail) || r.Dx() != int(colAction) || r.Dy() != int(actionH) {
					t.Fatalf("%d: a row button is at %v", w, r)
				}
			}
			// The measured places are the ones that take the clicks.
			clickable := 0
			for _, word := range []string{"Enter", "Start", "Finish", "Delete", "Join"} {
				for _, b := range p.buttons[word] {
					if word == "Join" && b.Dy() == int(fieldH) {
						continue // the invite's
					}
					if !slices.Contains(actions, b) {
						t.Fatalf("%d: %q takes clicks at %v, not in its column", w, word, b)
					}
					clickable++
				}
			}
			if clickable != len(actions)-1 { // one room cannot be entered
				t.Fatalf("%d: %d of %d row buttons take clicks", w, clickable, len(actions))
			}
			trails := p.all(t, "trail", relays+rooms+friends)
			for _, r := range trails {
				if r.Max.X != inRight || r.Dx() != int(colTrail) || r.Dy() != int(colTrail) {
					t.Fatalf("%d: a trailing button is at %v", w, r)
				}
			}

			names := slices.Concat(p.all(t, "rowName", rooms+1+friends), p.all(t, "relayName", relays), p.all(t, "addText", 1))
			for _, r := range names {
				if r.Min.X != text {
					t.Fatalf("%d: a name starts at %d, want %d", w, r.Min.X, text)
				}
			}
			for _, r := range p.marks["rowName"] {
				if limit := inRight - int(colTrail+gapTrail+colAction+gapAction); r.Max.X > limit {
					t.Fatalf("%d: a name reaches %d, over the button at %d", w, r.Max.X, limit)
				}
			}
			centre := 2*inLeft + int(colLead)
			tiles := p.all(t, "tile", rooms+1+friends)
			for _, r := range slices.Concat(tiles, p.all(t, "dot", relays), p.all(t, "addIcon", 1)) {
				if !near(middle(r).X, centre) {
					t.Fatalf("%d: %v is not centred in the leading column (%d)", w, r, centre/2)
				}
			}
			// Each row is centred on one line.
			for i, r := range tiles {
				if !near(middle(r).Y, middle(actions[i]).Y) {
					t.Fatalf("%d: tile %v and button %v", w, r, actions[i])
				}
			}

			// The edges of the page.
			cards := p.all(t, "card", relays+2)
			for _, r := range cards {
				if r.Min.X != left || r.Max.X != right {
					t.Fatalf("%d: a card is at %v", w, r)
				}
			}
			for _, name := range []string{"join", "newroom"} {
				if r := p.one(t, name); r.Max.X != right {
					t.Fatalf("%d: %s ends at %d, want %d", w, name, r.Max.X, right)
				}
			}
			heads := p.all(t, "heading", 2)
			for _, r := range []image.Rectangle{p.one(t, "invite"), heads[0], heads[1]} {
				if r.Min.X != left {
					t.Fatalf("%d: %v does not start at %d", w, r, left)
				}
			}
			for i := 1; i < 3; i++ {
				if gap := cards[i].Min.Y - cards[i-1].Max.Y; gap != int(cardGap) {
					t.Fatalf("%d: %d between cards", w, gap)
				}
			}

			field, join := p.one(t, "invite"), p.one(t, "join")
			if field.Dy() != int(fieldH) || join.Dy() != int(fieldH) || field.Min.Y != join.Min.Y ||
				join.Min.X-field.Max.X != int(gapAction) {
				t.Fatalf("%d: field %v, Join %v", w, field, join)
			}
			// What lights up under the mouse is the button and nothing more.
			gear, add := p.one(t, "gear"), p.one(t, "addrelay")
			if want := p.one(t, "addText").Max.X + int(linkPad); add.Min.X != inLeft || add.Max.X != want || add.Dy() != int(actionH) {
				t.Fatalf("%d: Add a relay is at %v, want it to end at %d", w, add, want)
			}
			for _, r := range []image.Rectangle{gear, add, p.one(t, "newroom")} {
				if !slices.Contains(p.clicks, r) {
					t.Fatalf("%d: no click area at %v", w, r)
				}
			}
			title := middle(p.one(t, "title")).Y
			if !near(middle(gear).Y, title) {
				t.Fatalf("%d: the gear is at %v, the title's centre at %d", w, gear, title/2)
			}
		})
	}
}

// A wide window shows the home screen in a middle column: the request cards too,
// and the wheel works over the empty sides.
func TestHomeColumnInAWideWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := roomsApp(func(f *fakeBackend) { f.reqs = []engine.JoinRequest{ask(gamesID, "Games", 1, "Bob")} }, nil)
		f := &frames{w: 900, h: 400}
		shownHome(a, f)
		p := placedOn(f)
		for _, word := range []string{"Allow", "Allow once", "Deny"} {
			b := p.buttons[word]
			if len(b) != 1 || b[0].Min.X < homeSide(900) || b[0].Max.X > 900-homeSide(900) {
				t.Fatalf("%q at %v", word, b)
			}
		}
		for _, x := range []float32{20, 880} {
			before := a.home.list.Position
			f.r.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: f32.Pt(x, 200), Scroll: f32.Pt(0, 60)})
			f.frame(a)
			if a.home.list.Position == before {
				t.Fatalf("the wheel at x=%v does not scroll", x)
			}
		}
	})
}

// On the first start the field and Join below it are alike.
func TestFirstStartFieldAndJoin(t *testing.T) {
	for _, w := range []int{340, 900} {
		synctest.Test(t, func(t *testing.T) {
			a := newShotApp(&fakeBackend{})
			a.home.join.SetText("SQ1-X") // Join takes clicks
			f := &frames{w: w, h: 900}
			shownHome(a, f)
			p := placedOn(f)
			field, join := p.one(t, "invite"), p.buttons["Join"]
			if len(join) != 1 || field.Dy() != join[0].Dy() || field.Min.X != join[0].Min.X || field.Max.X != join[0].Max.X {
				t.Fatalf("%d: field %v, Join %v", w, field, join)
			}
			for _, r := range p.all(t, "card", 2) {
				if r.Min.X != homeSide(w) || r.Max.X != w-homeSide(w) {
					t.Fatalf("%d: a card is at %v", w, r)
				}
			}
		})
	}
}

// Entering a room must not move the title or the settings button.
func TestTheHeaderStaysWhenARoomIsEntered(t *testing.T) {
	for _, w := range []int{340, 420, 900} {
		synctest.Test(t, func(t *testing.T) {
			f := &frames{w: w, h: 800}
			shownHome(gridApp(), f)
			home := placedOn(f)
			guest := roomSnap()
			hosting := roomSnap()
			hosting.Host = hostView()
			hosting.Hosting = true
			for _, snap := range []engine.Snapshot{guest, hosting} {
				in := &frames{w: w, h: 800}
				a := newShotApp(&fakeBackend{snap: snap})
				in.frame(a)
				in.frame(a)
				if h, r := home.one(t, "gear"), placedOn(in).one(t, "gear"); h != r {
					t.Fatalf("%d: the gear is at %v on the home screen and at %v in a room", w, h, r)
				}
			}
			if x := home.one(t, "title").Min.X; x != int(pagePad) {
				t.Fatalf("%d: the title starts at %d", w, x)
			}
		})
	}
}
