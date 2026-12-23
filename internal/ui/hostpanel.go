package ui

import (
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"

	"squadvoice/internal/config"
	"squadvoice/internal/engine"
)

// The host panel: a page of the room window, opened with the crown of the
// header. It holds what only the host does: invites, the lock, the remembered
// devices and the network. People who wait to be let in are answered in the room
// list; the panel only points there.

// hostPanelKeys closes the panel with Escape.
func (a *App) hostPanelKeys(gtx C) {
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
		if !ok {
			return
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press {
			a.room.hostOpen = false
		}
	}
}

// hostPageHeader is the top of the page: the back arrow and the title.
func (a *App) hostPageHeader(gtx C) D {
	return layout.Inset{Left: pagePad, Right: pagePad, Top: 12, Bottom: 6}.Layout(gtx, func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &a.room.hostBack, icBack, colText, 42) }),
			layout.Rigid(spx(6).Layout),
			layout.Rigid(func(gtx C) D { return a.h1(gtx, "Hosting") }),
		)
	})
}

func (a *App) section(title string, body W) W {
	return func(gtx C) D {
		return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D {
			return panel(gtx, colPanel, 12, 14, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.label(gtx, title, 15, colText, bold) }),
					layout.Rigid(sp(10).Layout),
					layout.Rigid(body),
				)
			})
		})
	}
}

// hostPanel returns the cards of the page.
func (a *App) hostPanel(gtx C, snap engine.Snapshot, s config.Settings) []W {
	r := &a.room
	h := snap.Host
	if r.invite.Clicked(gtx) {
		var target inviteTarget
		if v, ok := a.hereRoom(); ok && h.Mode == engine.HostRelay {
			target = inviteTarget{relay: v.Relay, room: v.Room, name: a.nameOf(v)}
		}
		a.openInvite(target, h.Mode == engine.HostRelay, false)
	}
	if r.lock.Update(gtx) {
		a.be.SetLocked(r.lock.Value)
	} else {
		r.lock.Value = h.Locked
	}
	if r.showAddrBtn.Clicked(gtx) {
		r.showAddr = !r.showAddr
	}
	if r.waiting.Clicked(gtx) {
		r.hostOpen = false
	}
	if r.roomSet.Clicked(gtx) || a.rl.netSet.Clicked(gtx) {
		a.openSettingsAt(pageHosting)
	}

	var items []W
	if n := a.badge(snap); n > 0 {
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D {
				return r.waiting.Layout(gtx, func(gtx C) D {
					txt := strconvI(n) + " people are waiting to join. Tap to answer."
					if n == 1 {
						txt = "Someone is waiting to join. Tap to answer."
					}
					return a.notice(gtx, icPerson, colWarn, txt, nil)
				})
			})
		})
	}
	items = append(items, a.section("Invite friends", func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D {
				whose := "your"
				if h.Mode == engine.HostRelay {
					whose = "the relay's"
				}
				return a.sub(gtx, "The invite is copied to your clipboard and never shown here, because it contains "+whose+" IP address. Send it privately.")
			}),
			layout.Rigid(sp(10).Layout),
			layout.Rigid(func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return a.buttonIcon(gtx, &r.invite, icLink, "Create invite", btnPrimary, 44, true)
			}),
			layout.Rigid(func(gtx C) D { return a.inviteList(gtx, h) }),
		)
	}))
	items = append(items, a.section("Room", func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, func(gtx C) D {
						return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
							layout.Rigid(func(gtx C) D { return a.label(gtx, "Lock room", 14, colText) }),
							layout.Rigid(func(gtx C) D { return a.sub(gtx, "No new people can join. People already in can reconnect.") }),
						)
					}),
					layout.Rigid(spx(10).Layout),
					layout.Rigid(func(gtx C) D { return a.toggle(gtx, &r.lock) }),
				)
			}),
			layout.Rigid(sp(10).Layout),
			layout.Rigid(func(gtx C) D { return hline(gtx, colLine) }),
			layout.Rigid(func(gtx C) D { return a.roomSettingsRow(gtx) }),
		)
	}))
	items = append(items, a.section("Remembered devices", func(gtx C) D { return a.memberList(gtx, h) }))
	if h.Mode == engine.HostRelay {
		items = append(items, a.section("Relay", func(gtx C) D { return a.relayCard(gtx, h.Relay) }))
	} else {
		items = append(items, a.section("Network", func(gtx C) D { return a.networkView(gtx, h.Network, s) }))
	}
	return items
}

// roomSettingsRow opens Settings on Hosting, where the room rules are: who can
// share, who can play music and the video upload limit.
func (a *App) roomSettingsRow(gtx C) D {
	r := &a.room
	return r.roomSet.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		return layout.Inset{Top: 10}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Flexed(1, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return a.label(gtx, "Room settings", 14, colText) }),
						layout.Rigid(func(gtx C) D { return a.sub(gtx, "Who can share, who can play music, upload limit.") }),
					)
				}),
				layout.Rigid(spx(10).Layout),
				layout.Rigid(func(gtx C) D { return a.icon(gtx, icChevronRight, 22, colDim) }),
			)
		})
	})
}
