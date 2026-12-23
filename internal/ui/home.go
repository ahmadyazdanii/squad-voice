package ui

import (
	"image"
	"io"
	"strings"
	"time"

	"gioui.org/io/clipboard"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/io/transfer"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/unit"
	"gioui.org/widget"

	"squadvoice/internal/client"
	"squadvoice/internal/config"
	"squadvoice/internal/e2e"
	"squadvoice/internal/engine"
	"squadvoice/internal/proto"
)

type roomRow struct{ join, remove widget.Clickable }

type roomRowUI struct{ act, more widget.Clickable }

type homeState struct {
	name, join widget.Editor
	nameBtn    widget.Clickable
	joinBtn    widget.Clickable
	paste      widget.Clickable
	settings   widget.Clickable
	dismiss    widget.Clickable
	newRoom    widget.Clickable
	addRelay   widget.Clickable
	startPC    widget.Clickable
	// The widgets of the cards are kept by what they are about, never by their
	// place in a list: a click belongs to what was drawn.
	rows   map[string]*roomRow // friends' rooms, by ID
	rooms  map[roomKey]*roomRowUI
	relays map[string]*widget.Clickable // the dots of a relay's card
	sheet  *homeSheet                   // roomsheet.go; nil: none
	list   layout.List
	// editingName: the name button is a field. nameFocused: it had the keyboard,
	// so that losing it closes the field.
	editingName, nameFocused bool
	// The presses on the whole screen and on the name field, to tell a press
	// outside the field, which closes it.
	pressAll, pressName struct{ _ int }
	// onScreen: the last frame showed the home screen.
	onScreen  bool
	asking    map[string]bool // relays asked for their rooms; guarded by App.mu
	busy      bool
	clearJoin bool
}

const pagePad = 18

// run executes a backend action off the UI goroutine and reports its error.
func (a *App) run(f func() error, onOK func()) {
	a.mu.Lock()
	if a.home.busy {
		a.mu.Unlock()
		return
	}
	a.home.busy = true
	a.errMsg = ""
	a.mu.Unlock()
	go func() {
		err := f()
		a.mu.Lock()
		a.home.busy = false
		if err != nil {
			a.errMsg = err.Error()
		} else if onOK != nil {
			onOK()
		}
		a.mu.Unlock()
		a.invalidate()
	}()
}

func (a *App) isBusy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.home.busy
}

// scroll lays out items in a scrollable column with side padding.
func (a *App) scroll(gtx C, l *layout.List, items []W) D {
	return l.Layout(gtx, len(items), func(gtx C, i int) D {
		return layout.Inset{Left: pagePad, Right: pagePad, Bottom: 0}.Layout(gtx, items[i])
	})
}

// homeShown is called every frame. Each time the home screen comes on screen it
// reads the lists again and asks the relays for their rooms.
func (a *App) homeShown(shown bool) {
	shown = shown && !a.minimized.Load()
	if shown && !a.home.onScreen {
		a.askRooms()
	}
	a.home.onScreen = shown
}

// leaveHome drops what must not be there when the home screen comes back.
func (a *App) leaveHome() {
	a.home.onScreen, a.home.sheet, a.home.editingName = false, nil, false
}

// askRooms asks every relay for its rooms, off the UI goroutine. A relay that
// cannot say keeps what is shown, and one that has not answered yet is not asked
// again.
func (a *App) askRooms() {
	go func() {
		a.refreshData()
		a.invalidate()
		for _, r := range a.be.Relays() {
			id := r.ID
			a.mu.Lock()
			if a.home.asking[id] {
				a.mu.Unlock()
				continue
			}
			if a.home.asking == nil {
				a.home.asking = map[string]bool{}
			}
			a.home.asking[id] = true
			a.mu.Unlock()
			go func() {
				_ = a.be.RefreshRooms(id)
				a.refreshData()
				a.mu.Lock()
				delete(a.home.asking, id)
				a.mu.Unlock()
				a.invalidate()
			}()
		}
	}()
}

// takeRoomResults acts on a room that was created or deleted.
func (a *App) takeRoomResults() {
	f := &a.rl.flow
	a.mu.Lock()
	created, deleted := f.created, f.deleted
	f.created, f.deleted = nil, ""
	a.mu.Unlock()
	if deleted != "" {
		a.showToast(deleted + " deleted")
	}
	if created != nil && f.page != flowPortAsk && (f.page == flowNew || a.home.sheet == nil) {
		f.page = flowNone
		a.openRoomSheet(created.relay, created.room)
	}
}

// firstStart reports whether there is nothing to show yet: no relay, no friend's
// room and no place remembered.
func (a *App) firstStart(s config.Settings) bool {
	return s.HostOn == "" && len(a.relayList()) == 0 && len(a.savedRooms()) == 0
}

func (a *App) layoutHome(gtx C, snap engine.Snapshot, s config.Settings) D {
	h := &a.home
	a.mu.Lock()
	if h.clearJoin {
		h.clearJoin = false
		h.join.SetText("")
	}
	a.mu.Unlock()
	if h.sheet != nil {
		a.homeSheetInput(gtx)
	}
	// Under a sheet nothing of the screen takes input.
	base := gtx
	if h.sheet != nil {
		base = gtx.Disabled()
	}
	dims := a.homeList(base, snap, s)
	if h.sheet != nil {
		a.layoutHomeSheet(gtx)
	}
	a.toastView(gtx)
	return dims
}

// homeList is the home screen under its sheets.
func (a *App) homeList(gtx C, snap engine.Snapshot, s config.Settings) D {
	h := &a.home
	first := a.firstStart(s)
	a.nameInput(gtx, first)
	a.pollPaste(gtx)
	for {
		ev, ok := h.join.Update(gtx)
		if !ok {
			break
		}
		if _, sub := ev.(widget.SubmitEvent); sub {
			a.doJoin()
		}
	}
	if h.settings.Clicked(gtx) {
		a.openSettings()
	}
	if h.joinBtn.Clicked(gtx) {
		a.doJoin()
	}
	if h.paste.Clicked(gtx) {
		gtx.Execute(clipboard.ReadCmd{Tag: &a.pasteTag})
	}
	if h.dismiss.Clicked(gtx) {
		a.be.DismissEnded()
		a.rl.leftNote = ""
	}
	if h.newRoom.Clicked(gtx) {
		a.openNewRoom("")
	}

	busy := a.isBusy()
	items := []W{func(gtx C) D { return a.homeHeader(gtx, first) }}
	if w := a.homeUpdateBanner(gtx, snap); w != nil {
		items = append(items, w)
	}
	for _, m := range a.notices(snap) {
		m := m
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D {
				return a.noticeRow(gtx, m, &h.dismiss)
			})
		})
	}
	if h.sheet == nil { // a sheet says it itself
		items = append(items, a.busyBanner(busy)...)
	}
	items = append(items, a.requestCards(gtx, snap)...)
	if first {
		items = append(items, a.firstStartCards(busy)...)
	} else {
		items = append(items, func(gtx C) D { return a.joinRow(gtx, busy) })
		items = append(items, a.myRooms(gtx, s, busy)...)
		items = append(items, a.friendsRooms(gtx, busy)...)
	}
	items = append(items, func(gtx C) D { return layout.Spacer{Height: 24}.Layout(gtx) })
	dims := a.scroll(gtx, &h.list, items)
	if h.editingName {
		watchPresses(gtx, gtx.Constraints.Max, &h.pressAll)
	}
	return dims
}

// ---- the header and the name ---------------------------------------------------

// nameInput saves the name as it is typed, and opens and closes its field.
func (a *App) nameInput(gtx C, first bool) {
	h := &a.home
	submit := false
	for {
		ev, ok := h.name.Update(gtx)
		if !ok {
			break
		}
		switch ev.(type) {
		case widget.ChangeEvent:
			name := proto.TruncateName(strings.TrimSpace(h.name.Text()), proto.MaxNameBytes)
			a.cfg.Update(func(s *config.Settings) { s.Name = name })
		case widget.SubmitEvent:
			submit = true
		}
	}
	if h.nameBtn.Clicked(gtx) && !first {
		h.editingName, h.nameFocused = true, false
		h.name.SetText(a.cfg.Get().Name)
		h.name.SetCaret(h.name.Len(), h.name.Len())
		gtx.Execute(key.FocusCmd{Tag: &h.name})
		return
	}
	if h.sheet != nil {
		h.editingName = false
		return
	}
	esc := a.escapePressed(gtx)
	// gtx is disabled under a dialog: then nothing is known about the keyboard.
	if !h.editingName || !gtx.Enabled() {
		return
	}
	// Buttons do not take the keyboard, so a press elsewhere is watched for.
	outside := pressed(gtx, &h.pressAll)
	if pressed(gtx, &h.pressName) {
		outside = false
	}
	focused := gtx.Focused(&h.name)
	if submit || esc || outside || h.nameFocused && !focused {
		h.editingName = false
		if focused {
			gtx.Execute(key.FocusCmd{})
		}
		return
	}
	h.nameFocused = h.nameFocused || focused
}

// pressed reports whether the area of tag got a press since the last frame.
func pressed(gtx C, tag event.Tag) bool {
	hit := false
	for {
		if _, ok := gtx.Event(pointer.Filter{Target: tag, Kinds: pointer.Press}); !ok {
			return hit
		}
		hit = true
	}
}

// watchPresses lets tag see the presses in an area of this size without taking
// them from what is there.
func watchPresses(gtx C, size image.Point, tag event.Tag) {
	defer pointer.PassOp{}.Push(gtx.Ops).Pop()
	defer clip.Rect{Max: size}.Push(gtx.Ops).Pop()
	event.Op(gtx.Ops, tag)
}

// homeHeader is the title, the name and the settings button.
func (a *App) homeHeader(gtx C, first bool) D {
	h := &a.home
	return layout.Inset{Top: 16, Bottom: 14}.Layout(gtx, func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return a.label(gtx, "SquadVoice", 22, colText, bold, oneLine) }),
			layout.Flexed(1, func(gtx C) D {
				if first {
					return D{Size: image.Pt(gtx.Constraints.Max.X, 0)}
				}
				return layout.Inset{Left: 12, Right: 4}.Layout(gtx, func(gtx C) D {
					if h.editingName {
						d := a.field(gtx, &h.name, proto.DefaultName)
						watchPresses(gtx, d.Size, &h.pressName)
						return d
					}
					return layout.E.Layout(gtx, a.nameButton)
				})
			}),
			layout.Rigid(func(gtx C) D {
				return a.withUpdateDot(gtx, 40, a.updateReady(), func(gtx C) D { return a.iconButton(gtx, &h.settings, icSettings, colSub, 40) })
			}),
		)
	})
}

// nameButton shows the user's name; a click turns it into the field.
func (a *App) nameButton(gtx C) D {
	h := &a.home
	name := a.cfg.Get().Name
	if name == "" {
		name = proto.DefaultName
	}
	bg := colPanel
	if h.nameBtn.Hovered() {
		bg = colPanel2
	}
	gtx.Constraints.Min = image.Point{}
	return h.nameBtn.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		return outlined(gtx, bg, colLine, 10, 0, func(gtx C) D {
			return layout.Inset{Left: 12, Right: 10, Top: 7, Bottom: 7}.Layout(gtx, func(gtx C) D {
				return textThen(gtx,
					func(gtx C) D { return a.label(gtx, ltr(name), 13.5, colText, oneLine) },
					func(gtx C) D {
						return layout.Inset{Left: 8}.Layout(gtx, func(gtx C) D { return a.icon(gtx, icEdit, 14, colSub) })
					}, gtx.Dp(22))
			})
		})
	})
}

// ---- joining -------------------------------------------------------------------

func (a *App) canJoin(busy bool) bool {
	return !busy && strings.TrimSpace(a.home.join.Text()) != ""
}

// joinRow is the invite field with Paste and Join.
func (a *App) joinRow(gtx C, busy bool) D {
	h := &a.home
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Flexed(1, func(gtx C) D { return a.field(gtx, &h.join, "Paste an invite to join") }),
		layout.Rigid(spx(4).Layout),
		layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &h.paste, icPaste, colSub, 40) }),
		layout.Rigid(spx(4).Layout),
		layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &h.joinBtn, -1, "Join", btnSecondary, 40, a.canJoin(busy)) }),
	)
}

// firstStartCards are the two ways to begin.
func (a *App) firstStartCards(busy bool) []W {
	h := &a.home
	card := func(title, text string, body ...layout.FlexChild) W {
		return func(gtx C) D {
			return layout.Inset{Top: 12}.Layout(gtx, func(gtx C) D {
				return homeCard(gtx, 16, func(gtx C) D {
					kids := []layout.FlexChild{
						layout.Rigid(func(gtx C) D { return a.label(gtx, title, 16, colText, bold) }),
						layout.Rigid(sp(4).Layout),
						layout.Rigid(func(gtx C) D { return a.sub(gtx, text) }),
						layout.Rigid(sp(12).Layout),
					}
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx, append(kids, body...)...)
				})
			})
		}
	}
	full := func(w W) layout.FlexChild {
		return layout.Rigid(func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			return w(gtx)
		})
	}
	return []W{
		func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.sub(gtx, "Private voice chat for your squad") }),
				layout.Rigid(sp(14).Layout),
				layout.Rigid(func(gtx C) D { return a.sub(gtx, "Your name") }),
				layout.Rigid(sp(6).Layout),
				layout.Rigid(func(gtx C) D { return a.field(gtx, &h.name, proto.DefaultName) }),
				layout.Rigid(sp(4).Layout),
			)
		},
		card("Join a friend", "Paste the invite your friend sent you.",
			layout.Rigid(func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, func(gtx C) D { return a.field(gtx, &h.join, "Paste the invite here") }),
					layout.Rigid(spx(4).Layout),
					layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &h.paste, icPaste, colSub, 40) }),
				)
			}),
			layout.Rigid(sp(10).Layout),
			full(func(gtx C) D { return a.buttonIcon(gtx, &h.joinBtn, -1, "Join", btnPrimary, 44, a.canJoin(busy)) }),
		),
		card("Make your own room", "On this PC, or on your own server.",
			full(func(gtx C) D { return a.buttonIcon(gtx, &h.newRoom, icAdd, "New room", btnSecondary, 44, !busy) }),
		),
	}
}

// ---- my rooms --------------------------------------------------------------------

// homeCard is a card of the home screen.
func homeCard(gtx C, pad unit.Dp, w W) D {
	return outlined(gtx, colPanel, colLine, 14, pad, func(gtx C) D {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		return w(gtx)
	})
}

func (a *App) roomRow(v engine.RoomView) *roomRowUI {
	k := roomKey{v.Relay, v.Room}
	r := a.home.rooms[k]
	if r == nil {
		r = &roomRowUI{}
		a.home.rooms[k] = r
	}
	return r
}

func (a *App) relayMore(id string) *widget.Clickable {
	c := a.home.relays[id]
	if c == nil {
		c = new(widget.Clickable)
		a.home.relays[id] = c
	}
	return c
}

// myRooms is the heading, a card for each relay with its rooms, the card of this
// PC and Add a relay.
func (a *App) myRooms(gtx C, s config.Settings, busy bool) []W {
	h := &a.home
	relays := a.relayList()
	where, _ := hostChoice(s, relays)
	// The remembered room. When it is gone, no other one takes its place.
	var last roomKey
	gone := false
	if where != "" && where != config.HostOnPC {
		if v, ok := a.lastRoom(s, where); ok {
			last = roomKey{v.Relay, v.Room}
		} else {
			gone = true
		}
	}
	if h.startPC.Clicked(gtx) {
		a.startHost(config.HostOnPC, "", e2e.RoomID{})
	}
	if h.addRelay.Clicked(gtx) && !busy {
		a.openAddRelay()
	}
	items := []W{func(gtx C) D {
		return layout.Inset{Top: 18, Bottom: 8}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Flexed(1, func(gtx C) D { return a.label(gtx, "My rooms", 17, colText, bold) }),
				layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &h.newRoom, icAdd, "New room", btnSecondary, 34, !busy) }),
			)
		})
	}}
	if gone {
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: 8}.Layout(gtx, func(gtx C) D { return a.sub(gtx, "The room you used last is not available.") })
		})
	}
	card := func(w W) {
		items = append(items, func(gtx C) D { return layout.Inset{Bottom: 10}.Layout(gtx, w) })
	}
	for _, r := range relays {
		r := r
		views := a.roomsOf(r.ID)
		more := a.relayMore(r.ID)
		if more.Clicked(gtx) {
			a.openRelaySheet(r.ID)
		}
		for _, v := range views {
			row := a.roomRow(v)
			if row.act.Clicked(gtx) && !busy {
				a.actRoom(v)
			}
			if row.more.Clicked(gtx) {
				a.openRoomSheet(v.Relay, v.Room)
			}
		}
		card(func(gtx C) D { return a.relayCardHome(gtx, r, views, more, last, busy) })
	}
	card(func(gtx C) D {
		kind := btnSecondary
		if where == config.HostOnPC {
			kind = btnPrimary
		}
		return homeCard(gtx, 12, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.iconBadge(gtx, icComputer, 36) }),
				layout.Rigid(spx(10).Layout),
				layout.Flexed(1, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return a.label(gtx, "This PC", 14.5, colText, bold) }),
						layout.Rigid(func(gtx C) D { return a.sub(gtx, "Open while you are in it") }),
					)
				}),
				layout.Rigid(spx(8).Layout),
				layout.Rigid(func(gtx C) D { return a.rowAction(gtx, &h.startPC, "Start", kind, !busy) }),
				layout.Rigid(spx(32).Layout), // in line with the buttons of the rooms
			)
		})
	})
	items = append(items, func(gtx C) D {
		return a.buttonIcon(gtx, &h.addRelay, icAdd, "Add a relay", btnGhost, 34, !busy)
	})
	return items
}

// rowAction is the button of a row; all of them are equally wide, so that they
// line up.
func (a *App) rowAction(gtx C, click *widget.Clickable, txt string, kind btnKind, enabled bool) D {
	gtx.Constraints.Min.X = gtx.Dp(64)
	return a.buttonIcon(gtx, click, -1, txt, kind, 36, enabled)
}

// relayCardHome is one relay with a row for each of its rooms.
func (a *App) relayCardHome(gtx C, r engine.RelayView, views []engine.RoomView, more *widget.Clickable, last roomKey, busy bool) D {
	state, col := relayState(views)
	return homeCard(gtx, 12, func(gtx C) D {
		kids := []layout.FlexChild{layout.Rigid(func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return dot(gtx, 9, col) }),
				layout.Rigid(spx(8).Layout),
				layout.Flexed(1, func(gtx C) D { return a.label(gtx, ltr(r.Label), 13, colSub, bold) }),
				layout.Rigid(spx(8).Layout),
				layout.Rigid(func(gtx C) D { return a.label(gtx, state, 12, col, oneLine) }),
				layout.Rigid(spx(4).Layout),
				layout.Rigid(func(gtx C) D { return a.iconButton(gtx, more, icMore, colSub, 32) }),
			)
		})}
		for _, v := range views {
			v := v
			kids = append(kids,
				layout.Rigid(sp(8).Layout),
				layout.Rigid(func(gtx C) D { return hline(gtx, colLine) }),
				layout.Rigid(sp(8).Layout),
				layout.Rigid(func(gtx C) D { return a.roomRowView(gtx, v, last == roomKey{v.Relay, v.Room}, busy) }),
			)
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}

// roomRowView is one room: its letter, name and state, its button and the dots
// that open its sheet.
func (a *App) roomRowView(gtx C, v engine.RoomView, last, busy bool) D {
	row := a.roomRow(v)
	state, col := shortState(v, last)
	txt, enabled := rowButton(v)
	kind := btnSecondary
	if last && txt == "Enter" {
		kind = btnPrimary
	}
	name := roomLabel(v)
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return a.tile(gtx, name, 36) }),
		layout.Rigid(spx(10).Layout),
		layout.Flexed(1, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				// Never cut: two names may differ only at the end.
				layout.Rigid(func(gtx C) D { return a.label(gtx, name, 14.5, colText, bold) }),
				layout.Rigid(func(gtx C) D { return a.label(gtx, state, 12.5, col) }),
			)
		}),
		layout.Rigid(spx(8).Layout),
		layout.Rigid(func(gtx C) D { return a.rowAction(gtx, &row.act, txt, kind, enabled && !busy) }),
		layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &row.more, icMore, colSub, 32) }),
	)
}

// ---- friends' rooms --------------------------------------------------------------

func (a *App) friendsRooms(gtx C, busy bool) []W {
	h := &a.home
	rooms := a.savedRooms()
	if len(rooms) == 0 {
		return nil
	}
	items := []W{func(gtx C) D {
		return layout.Inset{Top: 18}.Layout(gtx, func(gtx C) D { return a.label(gtx, "Friends' rooms", 17, colText, bold) })
	}}
	for _, r := range rooms {
		r := r
		id := r.ID()
		row := h.rows[id]
		if row == nil {
			row = &roomRow{}
			h.rows[id] = row
		}
		if row.join.Clicked(gtx) && !busy {
			a.startWork("Joining…", func() error { return a.be.JoinRoom(id) })
		}
		if row.remove.Clicked(gtx) {
			go func() {
				a.be.RemoveRoom(id)
				a.refreshData()
				a.invalidate()
			}()
		}
		items = append(items, func(gtx C) D {
			return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
				return homeCard(gtx, 12, func(gtx C) D { return a.friendRow(gtx, r, row, busy) })
			})
		})
	}
	return items
}

func (a *App) friendRow(gtx C, r client.Room, row *roomRow, busy bool) D {
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return a.tile(gtx, r.Label, 36) }),
		layout.Rigid(spx(10).Layout),
		layout.Flexed(1, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.label(gtx, ltr(r.Label), 14.5, colText, bold) }),
				layout.Rigid(func(gtx C) D {
					last := func(gtx C) D { return a.sub(gtx, "Last joined "+ago(r.LastJoined)) }
					if !r.Relay {
						return last(gtx)
					}
					// A small sign: this room lives on a relay. It goes below the text
					// when both do not fit on one line.
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(last),
						layout.Rigid(func(gtx C) D {
							return layout.Inset{Top: 3}.Layout(gtx, func(gtx C) D {
								gtx.Constraints.Min = image.Point{}
								return a.chip(gtx, "Relay", colAccent, mix(colPanel, colAccent, 0.18))
							})
						}),
					)
				}),
			)
		}),
		layout.Rigid(spx(8).Layout),
		layout.Rigid(func(gtx C) D { return a.rowAction(gtx, &row.join, "Join", btnSecondary, !busy) }),
		layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &row.remove, icClose, colSub, 32) }),
	)
}

func (a *App) doJoin() {
	code := strings.TrimSpace(a.home.join.Text())
	if code == "" || a.isBusy() {
		return
	}
	a.rl.flow.busyText = "Joining…"
	a.run(func() error { return a.be.Join(code) }, func() { a.home.clearJoin = true })
}

// pollPaste receives clipboard text requested by the Paste button.
func (a *App) pollPaste(gtx C) {
	for {
		ev, ok := gtx.Event(transfer.TargetFilter{Target: &a.pasteTag, Type: "application/text"})
		if !ok {
			return
		}
		if d, ok := ev.(transfer.DataEvent); ok {
			r := d.Open()
			b, _ := io.ReadAll(io.LimitReader(r, 4096))
			r.Close()
			a.home.join.SetText(strings.TrimSpace(string(b)))
		}
	}
}

// notices are the messages shown at the top of the home screen.
func (a *App) notices(snap engine.Snapshot) []notice {
	var out []notice
	note := a.rl.leftNote
	if snap.EndText != "" {
		msg := snap.EndText
		if note != "" {
			msg += " " + note // one dismissable notice, not two
		}
		out = append(out, notice{ic: icInfo, col: colWarn, msg: msg, dismiss: true})
		note = ""
	}
	if e := a.getErr(); e != "" {
		out = append(out, notice{ic: icError, col: colBad, msg: e})
	}
	if note != "" {
		out = append(out, notice{ic: icInfo, col: colAccent, msg: note, dismiss: true})
	}
	if snap.AudioError != "" {
		out = append(out, notice{ic: icWarning, col: colBad, msg: snap.AudioError})
	}
	if msg := a.relaysDamagedText(); msg != "" {
		out = append(out, notice{ic: icWarning, col: colWarn, msg: msg})
	}
	if n := a.cfg.Note(); n != "" {
		out = append(out, notice{ic: icWarning, col: colWarn, msg: n})
	}
	if e := a.cfg.SaveError(); e != "" {
		out = append(out, notice{ic: icError, col: colBad, msg: "Settings could not be saved. " + e})
	}
	return out
}

type notice struct {
	ic      iconID
	col     colorNRGBA
	msg     string
	dismiss bool
}

func (a *App) noticeRow(gtx C, n notice, dismiss *widget.Clickable) D {
	if !n.dismiss {
		return a.banner(gtx, n.ic, n.col, n.msg)
	}
	return layout.Stack{Alignment: layout.NE}.Layout(gtx,
		layout.Stacked(func(gtx C) D { return a.banner(gtx, n.ic, n.col, n.msg) }),
		layout.Stacked(func(gtx C) D { return a.iconButton(gtx, dismiss, icClose, colSub, 30) }),
	)
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return plural(int(d.Minutes()), "minute") + " ago"
	case d < 48*time.Hour:
		return plural(int(d.Hours()), "hour") + " ago"
	}
	return t.Format("2 Jan 2006")
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return strconvI(n) + " " + unit + "s"
}
