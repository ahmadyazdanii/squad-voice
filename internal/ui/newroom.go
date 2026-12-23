package ui

import (
	"image"
	"strings"

	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/widget"

	"squadvoice/internal/config"
	"squadvoice/internal/e2e"
	"squadvoice/internal/engine"
	"squadvoice/internal/proto"
)

// The page New room: a name and where the room lives, a saved relay or this PC.

// newRoomUI is made anew each time the page opens.
type newRoomUI struct {
	name widget.Editor
	// where is config.HostOnPC or the ID of a relay.
	where       string
	create, add widget.Clickable
	cards       map[string]*widget.Clickable // by where
}

// openNewRoom shows the page with relay chosen. Without one, the remembered
// place is chosen, otherwise the first relay, otherwise this PC.
func (a *App) openNewRoom(relay string) {
	n := &newRoomUI{where: relay, cards: map[string]*widget.Clickable{}}
	n.name.SingleLine, n.name.Submit, n.name.MaxLen = true, true, proto.MaxNameBytes
	if relay == "" {
		relays := a.relayList()
		usable := func(id string) bool {
			_, ok := a.findRelay(id)
			return ok && !needsUpdate(a.roomsOf(id))
		}
		switch last := a.cfg.Get().HostOn; {
		case last == config.HostOnPC || usable(last):
			n.where = last
		default:
			n.where = config.HostOnPC
			for _, r := range relays {
				if usable(r.ID) {
					n.where = r.ID
					break
				}
			}
		}
	}
	a.setErr("")
	a.rl.flow.newRoom, a.rl.flow.page = n, flowNew
}

func (n *newRoomUI) card(where string) *widget.Clickable {
	c := n.cards[where]
	if c == nil {
		c = new(widget.Clickable)
		n.cards[where] = c
	}
	return c
}

// submitNewRoom creates the room on the chosen relay, or starts the one on this
// PC. A creation that did not finish is finished by the same name.
func (a *App) submitNewRoom() {
	n := a.rl.flow.newRoom
	if a.isBusy() {
		return
	}
	if n.where == config.HostOnPC {
		a.startHost(config.HostOnPC, "", e2e.RoomID{})
		return
	}
	name := strings.TrimSpace(n.name.Text())
	switch {
	case name == "" || needsUpdate(a.roomsOf(n.where)):
		return
	case a.nameTaken(n.where, e2e.RoomID{}, name):
		a.setErr(errNameTaken)
		return
	}
	a.setErr("")
	a.createRoom(n.where, name)
}

func (a *App) layoutNewRoom(gtx C, snap engine.Snapshot, s config.Settings) D {
	f := &a.rl.flow
	n := f.newRoom
	if f.back.Clicked(gtx) || a.escapePressed(gtx) {
		a.setErr("")
		f.page = flowNone
		return a.layoutHome(gtx, snap, s)
	}
	relays := a.relayList()
	if _, ok := a.findRelay(n.where); !ok && n.where != config.HostOnPC {
		n.where = config.HostOnPC // the chosen relay is gone
	}
	for where, c := range n.cards {
		if c.Clicked(gtx) && (where == config.HostOnPC || !needsUpdate(a.roomsOf(where))) {
			if where != n.where {
				a.setErr("")
			}
			n.where = where
		}
	}
	busy := a.isBusy()
	if n.add.Clicked(gtx) && !busy {
		a.openAddRelay()
	}
	submit := false
	for {
		ev, ok := n.name.Update(gtx)
		if !ok {
			break
		}
		if _, sub := ev.(widget.SubmitEvent); sub {
			submit = true
		}
	}
	if n.create.Clicked(gtx) || submit {
		a.submitNewRoom()
		busy = a.isBusy()
	}
	onPC := n.where == config.HostOnPC

	items := a.errBanner()
	items = append(items, a.busyBanner(busy)...)
	items = append(items, a.requestCards(gtx, snap)...)
	if !onPC {
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: 14}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.label(gtx, "Name", 13.5, colText, bold) }),
					layout.Rigid(sp(6).Layout),
					layout.Rigid(func(gtx C) D { return a.field(gtx, &n.name, "Name of the new room") }),
					layout.Rigid(sp(4).Layout),
					layout.Rigid(func(gtx C) D { return a.sub(gtx, "The people in the room see this name. The relay does not.") }),
				)
			})
		})
	}
	items = append(items, func(gtx C) D {
		return layout.Inset{Bottom: 8}.Layout(gtx, func(gtx C) D { return a.label(gtx, "Where", 13.5, colText, bold) })
	})
	choice := func(where, title, line string, can bool, facts ...string) {
		c := n.card(where)
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: 8}.Layout(gtx, func(gtx C) D {
				return a.placeCard(gtx, c, title, line, n.where == where, can, facts)
			})
		})
	}
	old := false // the chosen relay cannot make rooms
	for _, r := range relays {
		views := a.roomsOf(r.ID)
		line, can := "Stays open when you leave", !needsUpdate(views)
		if !can {
			line = "Update the relay to make new rooms on it."
			old = old || n.where == r.ID
		}
		choice(r.ID, ltr(r.Label), line, can,
			"Nobody but the relay sees your home IP address.",
			"Whoever runs the server sees who is connected, when, and their IP addresses, but not what is said, shared or written.")
	}
	choice(config.HostOnPC, "This PC", "Open while you are in it", true,
		"Guests can see your home IP address.",
		"A port is opened on your router, if you allow it.",
		"It does not work behind a full-tunnel VPN, or at a provider that shares one address between customers (CGNAT).")
	items = append(items, func(gtx C) D {
		return a.buttonIcon(gtx, &n.add, icAdd, "Add a relay", btnGhost, 34, !busy)
	})
	items = append(items, func(gtx C) D {
		return layout.Inset{Top: 14}.Layout(gtx, func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			txt, can := "Create room", !old && strings.TrimSpace(n.name.Text()) != ""
			if onPC {
				txt, can = "Start", true
			}
			return a.buttonIcon(gtx, &n.create, -1, txt, btnPrimary, 48, can && !busy)
		})
	})
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return a.pageTop(gtx, &f.back, "New room") }),
		layout.Flexed(1, func(gtx C) D { return a.scrollWith(gtx, &f.list, items) }),
	)
}

// placeCard is one place a room can live. The chosen one has an accent frame and
// says the facts that matter.
func (a *App) placeCard(gtx C, click *widget.Clickable, title, line string, chosen, can bool, facts []string) D {
	border, lineCol := colLine, colSub
	if chosen {
		border = colAccent
	}
	if !can {
		lineCol = colWarn
	}
	content := func(gtx C) D {
		return outlined(gtx, colPanel, border, 14, 12, func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			kids := []layout.FlexChild{layout.Rigid(func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return radio(gtx, chosen, can) }),
					layout.Rigid(spx(12).Layout),
					layout.Flexed(1, func(gtx C) D {
						return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
							layout.Rigid(func(gtx C) D { return a.label(gtx, title, 14.5, colText, bold) }),
							layout.Rigid(func(gtx C) D { return a.label(gtx, line, 12.5, lineCol) }),
						)
					}),
				)
			})}
			if chosen {
				kids = append(kids, layout.Rigid(sp(10).Layout), layout.Rigid(a.bullets(facts...)))
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
		})
	}
	if !can {
		return content(gtx)
	}
	return click.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		return content(gtx)
	})
}

// radio is the round mark of a choice.
func radio(gtx C, on, can bool) D {
	d := gtx.Dp(18)
	ring := colDim
	if on {
		ring = colAccent
	}
	if !can {
		ring = colLine
	}
	circle(gtx, d, ring)
	inner := func(size int, col colorNRGBA) {
		off := (d - size) / 2
		defer op.Offset(image.Pt(off, off)).Push(gtx.Ops).Pop()
		circle(gtx, size, col)
	}
	inner(d-gtx.Dp(4), colPanel)
	if on {
		inner(d-gtx.Dp(8), colAccent)
	}
	return D{Size: image.Pt(d, d)}
}
