package ui

import (
	"image"
	"io"
	"strings"
	"time"

	"gioui.org/io/clipboard"
	"gioui.org/io/transfer"
	"gioui.org/layout"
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
	a.home.onScreen, a.home.sheet = false, nil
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
	a.nameInput(gtx)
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
	items := []W{a.homeHeader}
	if w := a.homeUpdateBanner(gtx, snap); w != nil {
		items = append(items, w)
	}
	for _, m := range a.notices(snap) {
		m := m
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: cardGap}.Layout(gtx, func(gtx C) D {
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
	items = append(items, layout.Spacer{Height: sectionGap}.Layout)
	return h.list.Layout(gtx, len(items), func(gtx C, i int) D {
		if i == 0 {
			return items[0](gtx) // the header is as wide as the window, like the room's
		}
		return homeColumn(gtx, items[i])
	})
}

// ---- the header and the name ---------------------------------------------------

// nameInput saves the name as it is typed, on first start and on the Profile
// page, and reports whether Enter was pressed.
func (a *App) nameInput(gtx C) (submit bool) {
	for {
		ev, ok := a.home.name.Update(gtx)
		if !ok {
			return submit
		}
		switch ev.(type) {
		case widget.ChangeEvent:
			name := proto.TruncateName(strings.TrimSpace(a.home.name.Text()), proto.MaxNameBytes)
			a.cfg.Update(func(s *config.Settings) { s.Name = name })
		case widget.SubmitEvent:
			submit = true
		}
	}
}

// nameField is the field of the name.
func (a *App) nameField(gtx C) D {
	return measured(gtx, "nameField", func(gtx C) D { return a.boxField(gtx, &a.home.name, proto.DefaultName, nil) })
}

// homeHeader is the title and the settings button.
func (a *App) homeHeader(gtx C) D {
	return layout.Inset{Bottom: cardGap - headerBottom}.Layout(gtx, func(gtx C) D {
		return headerBar(gtx,
			layout.Flexed(1, func(gtx C) D {
				width := gtx.Constraints.Max.X
				gtx.Constraints.Min.X = 0
				d := measured(gtx, "title", func(gtx C) D { return a.label(gtx, "SquadVoice", 22, colText, bold, oneLine) })
				d.Size.X = width
				return d
			}),
			layout.Rigid(func(gtx C) D { return a.gearButton(gtx, &a.home.settings) }),
		)
	})
}

// ---- joining -------------------------------------------------------------------

func (a *App) canJoin(busy bool) bool {
	return !busy && strings.TrimSpace(a.home.join.Text()) != ""
}

// inviteField is the field for an invite, with Paste inside it.
func (a *App) inviteField(gtx C, hint string) D {
	return measured(gtx, "invite", func(gtx C) D {
		return a.boxField(gtx, &a.home.join, hint, func(gtx C) D { return a.iconButton(gtx, &a.home.paste, icPaste, colSub, 36) })
	})
}

// joinRow is the invite field and Join, equally high.
func (a *App) joinRow(gtx C, busy bool) D {
	h := &a.home
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Flexed(1, func(gtx C) D { return a.inviteField(gtx, "Paste an invite to join") }),
		layout.Rigid(layout.Spacer{Width: gapAction}.Layout),
		layout.Rigid(func(gtx C) D {
			gtx.Constraints.Min.X, gtx.Constraints.Max.X = gtx.Dp(joinW), gtx.Dp(joinW)
			return measured(gtx, "join", func(gtx C) D { return a.buttonIcon(gtx, &h.joinBtn, -1, "Join", btnSecondary, fieldH, a.canJoin(busy)) })
		}),
	)
}

// firstStartCards are the two ways to begin.
func (a *App) firstStartCards(busy bool) []W {
	h := &a.home
	card := func(top unit.Dp, title, text string, body ...layout.FlexChild) W {
		return spaced(top, 0, func(gtx C) D {
			return homeCard(gtx, func(gtx C) D {
				return layout.Inset{Top: cardPadX - cardPadY, Bottom: cardPadX - cardPadY}.Layout(gtx, func(gtx C) D {
					kids := []layout.FlexChild{
						layout.Rigid(func(gtx C) D { return a.label(gtx, title, 16, colText, bold) }),
						layout.Rigid(sp(4).Layout),
						layout.Rigid(func(gtx C) D { return a.sub(gtx, text) }),
						layout.Rigid(sp(12).Layout),
					}
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx, append(kids, body...)...)
				})
			})
		})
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
				layout.Rigid(layout.Spacer{Height: sectionGap}.Layout),
				layout.Rigid(func(gtx C) D { return a.sub(gtx, "Your name") }),
				layout.Rigid(layout.Spacer{Height: headingGap}.Layout),
				layout.Rigid(a.nameField),
			)
		},
		card(sectionGap, "Join a friend", "Paste the invite your friend sent you.",
			layout.Rigid(func(gtx C) D { return a.inviteField(gtx, "Paste the invite here") }),
			layout.Rigid(sp(10).Layout),
			full(func(gtx C) D { return a.buttonIcon(gtx, &h.joinBtn, -1, "Join", btnPrimary, fieldH, a.canJoin(busy)) }),
		),
		card(cardGap, "Make your own room", "On this PC, or on your own server.",
			full(func(gtx C) D { return a.buttonIcon(gtx, &h.newRoom, icAdd, "New room", btnSecondary, fieldH, !busy) }),
		),
	}
}

// ---- my rooms --------------------------------------------------------------------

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
	items := []W{spaced(sectionGap, headingGap, func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, func(gtx C) D { return a.heading(gtx, "My rooms") }),
			layout.Rigid(layout.Spacer{Width: gapAction}.Layout),
			layout.Rigid(func(gtx C) D { return a.link(gtx, &h.newRoom, icAdd, "New room", "newroom", !busy) }),
		)
	})}
	if gone {
		items = append(items, spaced(0, headingGap, func(gtx C) D { return a.sub(gtx, "The room you used last is not available.") }))
	}
	first := true
	card := func(w W) {
		top := cardGap
		if first {
			top, first = 0, false
		}
		items = append(items, spaced(top, 0, w))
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
		return cardRows(gtx, []W{func(gtx C) D {
			return gridRow(gtx,
				func(gtx C) D {
					return measured(gtx, "tile", func(gtx C) D { return a.iconBadge(gtx, icComputer, colLead) })
				},
				func(gtx C) D {
					if where == config.HostOnPC {
						return a.twoLines(gtx, "This PC", "Last used", colAccent)
					}
					return a.twoLines(gtx, "This PC", "Open while you are in it", colSub)
				},
				func(gtx C) D { return a.rowAction(gtx, &h.startPC, "Start", !busy) },
				nil)
		}})
	})
	items = append(items, spaced(cardGap, 0, func(gtx C) D { return a.addRelayRow(gtx, busy) }))
	return items
}

// heading names a section.
func (a *App) heading(gtx C, txt string) D {
	return measured(gtx, "heading", func(gtx C) D { return a.label(gtx, txt, 17, colText, bold) })
}

// twoLines is the text of a row: a name, never cut (two may differ only at the
// end), and what there is to say about it.
func (a *App) twoLines(gtx C, name, state string, col colorNRGBA) D {
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			return measured(gtx, "rowName", func(gtx C) D { return a.label(gtx, name, 14.5, colText, bold) })
		}),
		layout.Rigid(func(gtx C) D {
			if state == "" {
				return D{}
			}
			return a.label(gtx, state, 12.5, col)
		}),
	)
}

// addRelayRow is Add a relay as a row of the grid, without a card.
func (a *App) addRelayRow(gtx C, busy bool) D {
	return layout.Inset{Left: cardPadX}.Layout(gtx, func(gtx C) D {
		return measured(gtx, "addrelay", func(gtx C) D {
			return quietButton(gtx, &a.home.addRelay, !busy, 0, linkPad, func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D {
						gtx.Constraints = layout.Exact(image.Pt(gtx.Dp(colLead), gtx.Dp(actionH)))
						return layout.Center.Layout(gtx, func(gtx C) D {
							return measured(gtx, "addIcon", func(gtx C) D { return a.icon(gtx, icAdd, 18, quietColor(!busy)) })
						})
					}),
					layout.Rigid(layout.Spacer{Width: gapLead}.Layout),
					layout.Rigid(func(gtx C) D {
						return measured(gtx, "addText", func(gtx C) D { return a.label(gtx, "Add a relay", 14, quietColor(!busy), bold, oneLine) })
					}),
				)
			})
		})
	})
}

// relayCardHome is one relay with a row for each of its rooms.
func (a *App) relayCardHome(gtx C, r engine.RelayView, views []engine.RoomView, more *widget.Clickable, last roomKey, busy bool) D {
	state, col := relayState(views)
	if col == colGood {
		state = "" // the dot says it
	}
	rows := []W{func(gtx C) D {
		return gridRow(gtx,
			func(gtx C) D { return measured(gtx, "dot", func(gtx C) D { return dot(gtx, 9, col) }) },
			func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D {
						return measured(gtx, "relayName", func(gtx C) D { return a.label(gtx, ltr(r.Label), 13, colSub, bold) })
					}),
					layout.Rigid(func(gtx C) D {
						if state == "" {
							return D{}
						}
						return a.label(gtx, state, 12, col)
					}),
				)
			},
			nil,
			func(gtx C) D { return a.trailButton(gtx, more, icMore) })
	}}
	for _, v := range views {
		v := v
		rows = append(rows, func(gtx C) D { return a.roomRowView(gtx, v, last == roomKey{v.Relay, v.Room}, busy) })
	}
	return cardRows(gtx, rows)
}

// roomRowView is one room: its letter, name and state, its button and the dots
// that open its sheet.
func (a *App) roomRowView(gtx C, v engine.RoomView, last, busy bool) D {
	row := a.roomRow(v)
	state, col := shortState(v, last)
	txt, enabled := rowButton(v)
	name := roomLabel(v)
	return gridRow(gtx,
		func(gtx C) D { return measured(gtx, "tile", func(gtx C) D { return a.tile(gtx, name, colLead) }) },
		func(gtx C) D { return a.twoLines(gtx, name, state, col) },
		func(gtx C) D { return a.rowAction(gtx, &row.act, txt, enabled && !busy) },
		func(gtx C) D { return a.trailButton(gtx, &row.more, icMore) })
}

// ---- friends' rooms --------------------------------------------------------------

func (a *App) friendsRooms(gtx C, busy bool) []W {
	h := &a.home
	rooms := a.savedRooms()
	if len(rooms) == 0 {
		return nil
	}
	var rows []W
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
		rows = append(rows, func(gtx C) D { return a.friendRow(gtx, r, row, busy) })
	}
	return []W{
		spaced(sectionGap, headingGap, func(gtx C) D { return a.heading(gtx, "Friends' rooms") }),
		func(gtx C) D { return cardRows(gtx, rows) },
	}
}

func (a *App) friendRow(gtx C, r client.Room, row *roomRow, busy bool) D {
	sub := "Last joined " + ago(r.LastJoined)
	if r.Relay {
		sub = "Relay · " + sub // this room lives on a relay
	}
	return gridRow(gtx,
		func(gtx C) D { return measured(gtx, "tile", func(gtx C) D { return a.tile(gtx, r.Label, colLead) }) },
		func(gtx C) D { return a.twoLines(gtx, ltr(r.Label), sub, colSub) },
		func(gtx C) D { return a.rowAction(gtx, &row.join, "Join", !busy) },
		func(gtx C) D { return a.trailButton(gtx, &row.remove, icClose) })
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
