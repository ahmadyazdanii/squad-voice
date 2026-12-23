package ui

import (
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gioui.org/io/clipboard"
	"gioui.org/io/key"
	"gioui.org/io/transfer"
	"gioui.org/layout"
	"gioui.org/widget"

	"squadvoice/internal/config"
	"squadvoice/internal/e2e"
	"squadvoice/internal/engine"
)

// Where the room lives: the choice between this PC and a private relay, the
// question about opening a port on the router, and adding a relay. See
// docs/05 (the guide), docs/11 (11.16) and docs/12 (the relay).

// maxRelayName is the longest name the fields take, in characters.
const maxRelayName = 40

type flowPage int

// The pages of the host flow, shown instead of the home screen.
const (
	flowNone flowPage = iota
	flowChoose
	flowPortAsk
	flowRoom // the page of one room (rooms.go)
)

type hostFlow struct {
	page    flowPage
	pending string // where to host once the port question is answered
	back    widget.Clickable
	pc      widget.Clickable
	add     widget.Clickable
	change  widget.Clickable
	allow   widget.Clickable
	notNow  widget.Clickable
	here    map[string]*relayBlockUI
	rooms   map[roomKey]*roomRowUI
	room    *roomPage
	list    layout.List
	// busyText says what is under way; it is read while the app is busy.
	busyText string
	// created and deleted are set (with a.mu held) by a finished call; the next
	// frame of the pages acts on them.
	created *roomKey
	deleted string
}

type addRelayUI struct {
	open                        bool
	addr, code, name            widget.Editor
	pasteAddr, pasteCode, claim widget.Clickable
	back                        widget.Clickable
	addrTag, codeTag            struct{ _ int }
	list                        layout.List
	// done is set (with a.mu held) by a finished claim; the next frame closes
	// the page.
	done bool
}

// relayRowUI is the state of one saved relay in Settings, Hosting.
type relayRowUI struct {
	rename, remove, save, cancel, confirm, keep widget.Clickable
	move, stop                                  widget.Clickable
	edit                                        widget.Editor
	mode                                        relayRowMode
}

type relayRowMode int

const (
	relayRowNormal relayRowMode = iota
	relayRowRenaming
	relayRowConfirming
)

// canJoinUI is the switch "Can join without me" of one remembered device. The
// engine confirms with the next snapshot; until then the switch keeps what the
// user chose.
type canJoinUI struct {
	b       widget.Bool
	changed time.Time
	send    latest[bool]
}

// latest hands the values of a switch to the engine off the UI goroutine, one
// call at a time, and always the newest value: two quick clicks can never reach
// the engine in the wrong order.
type latest[T any] struct {
	mu   sync.Mutex // held during a call
	want atomic.Pointer[T]
}

// set makes v the value to hand over and returns the call that does it.
func (l *latest[T]) set(v T, f func(T) error) func() error {
	l.want.Store(&v)
	return func() error {
		l.mu.Lock()
		defer l.mu.Unlock()
		return f(*l.want.Load())
	}
}

type relayUI struct {
	flow     hostFlow
	add      addRelayUI
	rows     map[string]*relayRowUI
	canJoin  map[[32]byte]*canJoinUI
	addBtn   widget.Clickable // "Add a relay" in Settings
	mapOn    widget.Bool
	mapSend  latest[string]
	randPort widget.Bool
	netSet   widget.Clickable // "Hosting settings" in the host panel
	leftNote string           // shown once on the home screen after leaving a relay room
}

func (a *App) initRelayUI() {
	r := &a.rl
	r.flow.here = map[string]*relayBlockUI{}
	r.flow.rooms = map[roomKey]*roomRowUI{}
	r.flow.list.Axis = layout.Vertical
	r.add.list.Axis = layout.Vertical
	r.add.addr.SingleLine, r.add.addr.Submit, r.add.addr.Mask, r.add.addr.MaxLen = true, true, '•', 4096
	r.add.code.SingleLine, r.add.code.Submit, r.add.code.Mask, r.add.code.MaxLen = true, true, '•', 128
	r.add.name.SingleLine, r.add.name.Submit, r.add.name.MaxLen = true, true, maxRelayName
	r.rows = map[string]*relayRowUI{}
	r.canJoin = map[[32]byte]*canJoinUI{}
}

func (a *App) relayRow(id string) *relayRowUI {
	r := a.rl.rows[id]
	if r == nil {
		r = &relayRowUI{}
		r.edit.SingleLine, r.edit.Submit, r.edit.MaxLen = true, true, maxRelayName
		a.rl.rows[id] = r
	}
	return r
}

// bg runs a quick backend action off the UI goroutine. A failure is shown as
// the page's error. It does not block other actions (see run for those).
func (a *App) bg(f func() error) {
	a.setErr("")
	go func() {
		if err := f(); err != nil {
			a.setErr(err.Error())
		}
		a.invalidate()
	}()
}

// ---- where to host ---------------------------------------------------------

// hostChoice is the remembered place to host: config.HostOnPC, the ID of a saved
// relay, or "" when nothing was chosen yet (or the relay is gone).
func hostChoice(s config.Settings, relays []engine.RelayView) (where, label string) {
	switch s.HostOn {
	case "":
		return "", ""
	case config.HostOnPC:
		return config.HostOnPC, "this PC"
	}
	for _, r := range relays {
		if r.ID == s.HostOn {
			return r.ID, r.Label
		}
	}
	return "", ""
}

// startHost starts the room where the user chose, and remembers the choice:
// for a relay also the room (see roomSetting). The first time on this PC it asks
// about the router port first.
func (a *App) startHost(where, remember string, room e2e.RoomID) {
	if a.isBusy() {
		return
	}
	a.cfg.Update(func(s *config.Settings) { s.HostOn, s.HostRoom = where, remember })
	a.rl.flow.busyText = "Starting the room…"
	if where == config.HostOnPC {
		if a.cfg.Get().PortMapping == "" {
			a.rl.flow.page, a.rl.flow.pending = flowPortAsk, where
			return
		}
		a.run(a.be.Host, nil)
		return
	}
	a.run(func() error {
		if remember == "" {
			return a.be.HostOnRelay(where)
		}
		return a.be.HostRoomOnRelay(where, room)
	}, nil)
}

// openChoice opens "Where should the room live?" and asks the relays for their
// rooms.
func (a *App) openChoice() {
	a.rl.flow.page = flowChoose
	a.mu.Lock()
	a.rl.flow.created, a.rl.flow.deleted = nil, "" // of an earlier visit
	a.mu.Unlock()
	go func() {
		for _, r := range a.be.Relays() {
			_ = a.be.RefreshRooms(r.ID) // a relay that cannot say keeps what is shown
		}
		a.refreshData()
		a.invalidate()
	}()
}

// answerPort stores the answer to the port question and goes on hosting.
func (a *App) answerPort(on bool) {
	v := config.PortMappingOff
	if on {
		v = config.PortMappingOn
	}
	where := a.rl.flow.pending
	a.rl.flow.page, a.rl.flow.pending = flowNone, ""
	if where == "" {
		where = config.HostOnPC
	}
	// The setting is stored before the room starts, so that the new server
	// starts with the answer. Hosting never waits for the router.
	a.cfg.Update(func(s *config.Settings) { s.PortMapping = v })
	a.rl.flow.busyText = "Starting the room…"
	a.run(func() error {
		a.be.SetPortMapping(v)
		return a.be.Host()
	}, nil)
}

func (a *App) escapePressed(gtx C) bool {
	hit := false
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
		if !ok {
			return hit
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press {
			hit = true
		}
	}
}

// pageTop is the back arrow and the title of a full page.
func (a *App) pageTop(gtx C, back *widget.Clickable, title string) D {
	return layout.Inset{Left: pagePad, Right: pagePad, Top: 12, Bottom: 6}.Layout(gtx, func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return a.iconButton(gtx, back, icBack, colText, 42) }),
			layout.Rigid(spx(6).Layout),
			layout.Flexed(1, func(gtx C) D { return a.h1(gtx, title) }),
		)
	})
}

// bullets lays out short muted lines, each behind a dot.
func (a *App) bullets(lines ...string) W {
	return func(gtx C) D {
		var kids []layout.FlexChild
		for i, l := range lines {
			l := l
			if i > 0 {
				kids = append(kids, layout.Rigid(sp(4).Layout))
			}
			kids = append(kids, layout.Rigid(func(gtx C) D {
				return layout.Flex{}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return layout.Inset{Right: 8}.Layout(gtx, func(gtx C) D { return a.sub(gtx, "•") }) }),
					layout.Flexed(1, func(gtx C) D { return a.sub(gtx, l) }),
				)
			}))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	}
}

// errBanner shows the last action's error, as the engine worded it.
func (a *App) errBanner() []W {
	e := a.getErr()
	if e == "" {
		return nil
	}
	return []W{func(gtx C) D {
		return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D { return a.banner(gtx, icError, colBad, e) })
	}}
}

// choiceCard is a card of the host choice; the remembered one has an accent
// frame and says "Last used".
func (a *App) choiceCard(gtx C, last bool, title string, body ...W) D {
	border := colLine
	if last {
		border = colAccent
	}
	return layout.Inset{Bottom: 12}.Layout(gtx, func(gtx C) D {
		return outlined(gtx, colPanel, border, 12, 14, func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			kids := []layout.FlexChild{
				layout.Rigid(func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Flexed(1, func(gtx C) D { return a.label(gtx, title, 16, colText, bold) }),
						layout.Rigid(func(gtx C) D {
							if !last {
								return D{}
							}
							return a.chip(gtx, "Last used", colAccent, mix(colPanel, colAccent, 0.18))
						}),
					)
				}),
			}
			for _, w := range body {
				kids = append(kids, layout.Rigid(sp(8).Layout), layout.Rigid(w))
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
		})
	})
}

// layoutHostChoice is the page "Where should the room live?".
func (a *App) layoutHostChoice(gtx C, snap engine.Snapshot, s config.Settings) D {
	f := &a.rl.flow
	if f.back.Clicked(gtx) || a.escapePressed(gtx) {
		f.page = flowNone
		return a.layoutHome(gtx, snap, s)
	}
	a.mu.Lock()
	created, deleted := f.created, f.deleted
	f.created, f.deleted = nil, ""
	a.mu.Unlock()
	if deleted != "" {
		f.page, f.room = flowChoose, nil
		a.showToast(deleted + " deleted")
	}
	if created != nil {
		a.openRoomPage(created.relay, created.room)
		return a.layoutRoomPage(gtx, snap, s)
	}
	relays := a.be.Relays()
	last, _ := hostChoice(s, relays)
	if last != "" && last != config.HostOnPC {
		if _, ok := a.lastRoom(s, last); !ok {
			last = ""
		}
	}
	if f.pc.Clicked(gtx) {
		a.startHost(config.HostOnPC, "", e2e.RoomID{})
	}
	if f.add.Clicked(gtx) {
		a.openAddRelay()
	}
	a.relayInput(gtx, relays)
	busy := a.isBusy()

	items := a.errBanner()
	items = append(items, a.busyBanner(busy)...)
	if msg := a.relaysDamagedText(); msg != "" {
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D { return a.banner(gtx, icWarning, colWarn, msg) })
		})
	}
	items = append(items, a.requestCards(gtx, snap)...)
	items = append(items,
		func(gtx C) D {
			return a.choiceCard(gtx, last == config.HostOnPC, "On this PC",
				func(gtx C) D { return a.sub(gtx, "Free and simple. The room is open while you are in it.") },
				a.bullets(
					"Guests can see your home IP address.",
					"A port is opened on your router, if you allow it.",
					"It does not work behind a full-tunnel VPN, or at a provider that shares one address between customers (CGNAT).",
				),
				func(gtx C) D {
					gtx.Constraints.Min.X = gtx.Constraints.Max.X
					return a.buttonIcon(gtx, &f.pc, icStar, "Host on this PC", btnPrimary, 44, !busy)
				},
			)
		},
		func(gtx C) D {
			body := []W{
				func(gtx C) D {
					return a.sub(gtx, "The room stays open for remembered friends, also when you are away. Nobody sees your home IP address except the relay.")
				},
				a.bullets("Whoever runs the server sees who is connected and when, and their IP addresses, but not what is said, shared or written."),
			}
			for _, r := range relays {
				r := r
				views := a.roomsOf(r.ID)
				body = append(body, func(gtx C) D { return a.relayRooms(gtx, r, views, last, s, busy) })
			}
			if len(relays) == 0 {
				body = append(body, func(gtx C) D { return a.sub(gtx, "You have no relay yet.") })
			}
			body = append(body, func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return a.buttonIcon(gtx, &f.add, icAdd, "Add a relay", btnSecondary, 44, !busy)
			})
			return a.choiceCard(gtx, last != "" && last != config.HostOnPC, "On a private relay", body...)
		},
	)
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return a.pageTop(gtx, &f.back, "Where should the room live?") }),
		layout.Flexed(1, func(gtx C) D { return a.scrollWith(gtx, &f.list, items) }),
	)
}

// layoutPortAsk is the first-time question about opening a port.
func (a *App) layoutPortAsk(gtx C, snap engine.Snapshot, s config.Settings) D {
	f := &a.rl.flow
	if f.back.Clicked(gtx) || a.escapePressed(gtx) {
		f.page, f.pending = flowNone, ""
		return a.layoutHome(gtx, snap, s)
	}
	if f.allow.Clicked(gtx) {
		a.answerPort(true)
	}
	if f.notNow.Clicked(gtx) {
		a.answerPort(false)
	}
	items := []W{
		func(gtx C) D {
			return outlined(gtx, colPanel, colLine, 12, 14, func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.label(gtx, "What it does", 15, colText, bold) }),
					layout.Rigid(sp(8).Layout),
					layout.Rigid(a.bullets(
						"It asks your router to open one UDP port and send it to this PC.",
						"Only while you host. The port is closed again when you stop.",
						"Only your own router is asked. Nothing else is contacted for this.",
					)),
					layout.Rigid(sp(12).Layout),
					layout.Rigid(func(gtx C) D {
						return a.sub(gtx, "Without it, friends outside your home network can join only if you forward the port by hand, or if you host on a private relay.")
					}),
					layout.Rigid(sp(8).Layout),
					layout.Rigid(func(gtx C) D { return a.sub(gtx, "You can change this later in Settings → Hosting.") }),
				)
			})
		},
		func(gtx C) D {
			return layout.Inset{Top: 14}.Layout(gtx, func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return a.buttonIcon(gtx, &f.allow, icCheck, "Allow", btnPrimary, 48, true)
			})
		},
		func(gtx C) D {
			return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return a.buttonIcon(gtx, &f.notNow, -1, "Not now", btnSecondary, 44, true)
			})
		},
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return a.pageTop(gtx, &f.back, "May SquadVoice ask your router to open a port?") }),
		layout.Flexed(1, func(gtx C) D { return a.scrollWith(gtx, &f.list, items) }),
	)
}

// ---- adding a relay -----------------------------------------------------------

func (a *App) openAddRelay() {
	a.setErr("")
	a.mu.Lock()
	a.rl.add.done = false // of a claim whose page was closed before it ended
	a.mu.Unlock()
	a.rl.add.open = true
}

func (a *App) closeAddRelay() {
	ad := &a.rl.add
	ad.open = false
	ad.addr.SetText("")
	ad.code.SetText("")
	ad.name.SetText("")
	a.setErr("")
}

// readClip reads a pasted text of at most limit bytes from a paste request.
func readClip(gtx C, tag any, limit int64) (string, bool) {
	got := false
	text := ""
	for {
		ev, ok := gtx.Event(transfer.TargetFilter{Target: tag, Type: "application/text"})
		if !ok {
			return text, got
		}
		if d, ok := ev.(transfer.DataEvent); ok {
			r := d.Open()
			b, _ := io.ReadAll(io.LimitReader(r, limit))
			r.Close()
			text, got = strings.TrimSpace(string(b)), true
		}
	}
}

// claim sends the address and the code to the engine. The code leaves the
// editor at once: it is never kept, shown again, logged or put in a message.
func (a *App) claim() {
	ad := &a.rl.add
	addr := strings.TrimSpace(ad.addr.Text())
	code := strings.TrimSpace(ad.code.Text())
	name := strings.TrimSpace(ad.name.Text())
	if addr == "" || code == "" || a.isBusy() {
		return
	}
	ad.code.SetText("")
	a.run(func() error {
		_, err := a.be.ClaimRelay(addr, code, name)
		return err
	}, func() { ad.done = true })
}

// layoutAddRelay is the page "Add a relay".
func (a *App) layoutAddRelay(gtx C) D {
	ad := &a.rl.add
	a.mu.Lock()
	done := ad.done
	ad.done = false
	a.mu.Unlock()
	if done {
		a.closeAddRelay()
		a.showToast("Relay added")
		return D{}
	}
	if ad.back.Clicked(gtx) || a.escapePressed(gtx) {
		a.closeAddRelay()
		return D{}
	}
	if ad.pasteAddr.Clicked(gtx) {
		gtx.Execute(clipboard.ReadCmd{Tag: &ad.addrTag})
	}
	if ad.pasteCode.Clicked(gtx) {
		gtx.Execute(clipboard.ReadCmd{Tag: &ad.codeTag})
	}
	if t, ok := readClip(gtx, &ad.addrTag, 4096); ok {
		ad.addr.SetText(t)
	}
	if t, ok := readClip(gtx, &ad.codeTag, 128); ok {
		ad.code.SetText(t)
	}
	for _, ed := range []*widget.Editor{&ad.addr, &ad.code, &ad.name} {
		for {
			ev, ok := ed.Update(gtx)
			if !ok {
				break
			}
			if _, sub := ev.(widget.SubmitEvent); sub {
				a.claim()
			}
		}
	}
	if ad.claim.Clicked(gtx) {
		a.claim()
	}
	busy := a.isBusy()
	ready := strings.TrimSpace(ad.addr.Text()) != "" && strings.TrimSpace(ad.code.Text()) != ""

	items := a.errBanner()
	items = append(items,
		func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					return a.sub(gtx, "When you set up a relay, the server prints its address (it starts with SQR1-) and a one-time claim code. Paste both here.")
				}),
				layout.Rigid(sp(4).Layout),
				layout.Rigid(func(gtx C) D { return a.sub(gtx, "More: docs/12-relay.md") }),
			)
		},
		func(gtx C) D {
			return layout.Inset{Top: 14}.Layout(gtx, func(gtx C) D {
				return a.pasteField(gtx, "Relay address", "SQR1-…", &ad.addr, &ad.pasteAddr, "It holds the relay's IP address, so it is hidden here.")
			})
		},
		func(gtx C) D {
			return layout.Inset{Top: 12}.Layout(gtx, func(gtx C) D {
				return a.pasteField(gtx, "Claim code", "Paste the code", &ad.code, &ad.pasteCode, "The code is used once. It is not saved.")
			})
		},
		func(gtx C) D {
			return layout.Inset{Top: 12}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.label(gtx, "Name (optional)", 13.5, colText, bold) }),
					layout.Rigid(sp(6).Layout),
					layout.Rigid(func(gtx C) D { return a.field(gtx, &ad.name, "For example: Home relay") }),
				)
			})
		},
		func(gtx C) D {
			txt := "Claim"
			if busy {
				txt = "Claiming…"
			}
			return layout.Inset{Top: 16}.Layout(gtx, func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return a.buttonIcon(gtx, &ad.claim, icCheck, txt, btnPrimary, 48, ready && !busy)
			})
		},
		func(gtx C) D {
			if !busy {
				return D{}
			}
			return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D { return a.sub(gtx, "This can take up to 20 seconds.") })
		},
	)
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return a.pageTop(gtx, &ad.back, "Add a relay") }),
		layout.Flexed(1, func(gtx C) D { return a.scrollWith(gtx, &ad.list, items) }),
	)
}

// pasteField is a caption, a field and its Paste button, and a muted line.
func (a *App) pasteField(gtx C, title, hint string, ed *widget.Editor, paste *widget.Clickable, note string) D {
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return a.label(gtx, title, 13.5, colText, bold) }),
		layout.Rigid(sp(6).Layout),
		layout.Rigid(func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Flexed(1, func(gtx C) D { return a.field(gtx, ed, hint) }),
				layout.Rigid(spx(8).Layout),
				layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, paste, icPaste, "Paste", btnSecondary, 42, true) }),
			)
		}),
		layout.Rigid(sp(4).Layout),
		layout.Rigid(func(gtx C) D { return a.sub(gtx, note) }),
	)
}
