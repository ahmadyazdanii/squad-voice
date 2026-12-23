package ui

import (
	"image"
	"io"
	"strings"
	"time"

	"gioui.org/io/clipboard"
	"gioui.org/io/transfer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"

	"squadvoice/internal/config"
	"squadvoice/internal/engine"
	"squadvoice/internal/proto"
)

type roomRow struct{ join, remove widget.Clickable }

type homeState struct {
	name, join widget.Editor
	host       widget.Clickable
	joinBtn    widget.Clickable
	paste      widget.Clickable
	settings   widget.Clickable
	dismiss    widget.Clickable
	rows       map[string]*roomRow
	list       layout.List
	busy       bool
	clearJoin  bool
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

func (a *App) layoutHome(gtx C, snap engine.Snapshot, s config.Settings) D {
	h := &a.home
	// Name edits are saved as they happen.
	for {
		ev, ok := h.name.Update(gtx)
		if !ok {
			break
		}
		if _, ch := ev.(widget.ChangeEvent); ch {
			name := proto.TruncateName(strings.TrimSpace(h.name.Text()), proto.MaxNameBytes)
			a.cfg.Update(func(s *config.Settings) { s.Name = name })
		}
	}
	a.mu.Lock()
	if h.clearJoin {
		h.clearJoin = false
		h.join.SetText("")
	}
	a.mu.Unlock()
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
	where, whereLabel := hostChoice(s, a.be.Relays())
	// The room of the relay, and whether the remembered one is gone.
	var room engine.RoomView
	gone := false
	if where != "" && where != config.HostOnPC {
		var ok bool
		if room, ok = a.lastRoom(s, where); !ok {
			where, gone = "", true
		}
	}
	if h.host.Clicked(gtx) && !a.isBusy() {
		if where == "" {
			a.openChoice() // the first time, or the room is gone: ask where
		} else {
			a.startHost(where, s.HostRoom, room.Room)
		}
	}
	if a.rl.flow.change.Clicked(gtx) {
		a.openChoice()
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

	busy := a.isBusy()
	var items []W
	items = append(items, func(gtx C) D {
		return layout.Inset{Top: 18, Bottom: 14}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Flexed(1, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return a.label(gtx, "SquadVoice", 26, colText, bold) }),
						layout.Rigid(func(gtx C) D { return a.sub(gtx, "Private voice chat for your squad") }),
					)
				}),
				layout.Rigid(func(gtx C) D {
					return a.withUpdateDot(gtx, 40, a.updateReady(), func(gtx C) D { return a.iconButton(gtx, &h.settings, icSettings, colSub, 40) })
				}),
			)
		})
	})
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
	items = append(items, a.requestCards(gtx, snap)...)
	items = append(items,
		func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.sub(gtx, "Your name") }),
				layout.Rigid(sp(6).Layout),
				layout.Rigid(func(gtx C) D { return a.field(gtx, &h.name, proto.DefaultName) }),
			)
		},
		func(gtx C) D {
			return layout.Inset{Top: 16}.Layout(gtx, func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return a.buttonIcon(gtx, &h.host, icStar, "Host a room", btnPrimary, 54, !busy)
			})
		},
		func(gtx C) D {
			if where == "" {
				return layout.Inset{Top: 6}.Layout(gtx, func(gtx C) D {
					if gone {
						return a.sub(gtx, "The room you used last is not available. Press Host a room to choose one.")
					}
					return a.sub(gtx, "Start a room and send invites to your friends.")
				})
			}
			// The choice is remembered: Host starts it at once.
			txt := "On this PC"
			if where != config.HostOnPC {
				txt = "On the relay " + ltr(whereLabel)
				if len(a.roomsOf(where)) > 1 {
					txt = a.nameOf(room) + " on the relay " + ltr(whereLabel)
				}
			}
			return layout.Inset{Top: 4}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, func(gtx C) D { return a.label(gtx, txt, 12.5, colSub) }),
					layout.Rigid(func(gtx C) D { return a.button(gtx, &a.rl.flow.change, "Change", btnGhost, 34) }),
				)
			})
		},
		func(gtx C) D {
			return layout.Inset{Top: 24}.Layout(gtx, func(gtx C) D { return a.label(gtx, "Join a room", 16, colText, bold) })
		},
		func(gtx C) D {
			return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, func(gtx C) D { return a.field(gtx, &h.join, "Paste the invite here") }),
					layout.Rigid(spx(8).Layout),
					layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &h.paste, icPaste, "Paste", btnSecondary, 42, true) }),
				)
			})
		},
		func(gtx C) D {
			return layout.Inset{Top: 10}.Layout(gtx, func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return a.buttonIcon(gtx, &h.joinBtn, -1, "Join", btnSecondary, 44, !busy && strings.TrimSpace(h.join.Text()) != "")
			})
		},
	)
	rooms := a.be.Rooms()
	if len(rooms) > 0 {
		items = append(items, func(gtx C) D {
			return layout.Inset{Top: 26, Bottom: 4}.Layout(gtx, func(gtx C) D { return a.label(gtx, "Saved rooms", 16, colText, bold) })
		})
		for _, r := range rooms {
			r := r
			id := r.ID()
			row := h.rows[id]
			if row == nil {
				row = &roomRow{}
				h.rows[id] = row
			}
			if row.join.Clicked(gtx) && !busy {
				a.run(func() error { return a.be.JoinRoom(id) }, nil)
			}
			if row.remove.Clicked(gtx) {
				a.be.RemoveRoom(id)
			}
			items = append(items, func(gtx C) D {
				return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
					return panel(gtx, colPanel, 12, 12, func(gtx C) D {
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Flexed(1, func(gtx C) D {
								return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
									layout.Rigid(func(gtx C) D {
										name := func(gtx C) D { return a.label(gtx, ltr(r.Label), 14.5, colText, bold, oneLine) }
										if !r.Relay {
											return name(gtx)
										}
										// A small sign right behind the name: this room lives on a relay.
										chip := func(gtx C) D {
											return layout.Inset{Left: 6}.Layout(gtx, func(gtx C) D { return a.chip(gtx, "Relay", colAccent, mix(colPanel, colAccent, 0.18)) })
										}
										mg := gtx
										mg.Constraints.Min = image.Point{} // measure its natural width
										m := op.Record(gtx.Ops)
										w := chip(mg).Size.X
										m.Stop()
										return textThen(gtx, name, chip, w)
									}),
									layout.Rigid(func(gtx C) D { return a.sub(gtx, "Last joined "+ago(r.LastJoined)) }),
								)
							}),
							layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &row.join, -1, "Rejoin", btnPrimary, 36, !busy) }),
							layout.Rigid(spx(4).Layout),
							layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &row.remove, icClose, colSub, 36) }),
						)
					})
				})
			})
		}
	}
	items = append(items, func(gtx C) D { return layout.Spacer{Height: 24}.Layout(gtx) })
	return a.scroll(gtx, &h.list, items)
}

func (a *App) doJoin() {
	code := strings.TrimSpace(a.home.join.Text())
	if code == "" || a.isBusy() {
		return
	}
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

var _ = unit.Dp(0)
