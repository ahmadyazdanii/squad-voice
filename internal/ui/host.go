package ui

import (
	"fmt"
	"time"

	"gioui.org/layout"
	"gioui.org/widget"

	"squadvoice/internal/config"
	"squadvoice/internal/e2e"
	"squadvoice/internal/engine"
	"squadvoice/internal/server"
)

type inviteState struct {
	open                        bool
	expiry                      int
	uses                        int
	exp                         [3]widget.Clickable
	minus, plus, create, cancel widget.Clickable
	// The room the dialog was opened for. target is empty for the room on this
	// PC; remote says that making the invite waits for the relay.
	target inviteTarget
	remote bool
	onHome bool // opened from a room's sheet on the home screen
}

// inviteTarget is one room of a relay and what it is called.
type inviteTarget struct {
	relay string
	room  e2e.RoomID
	name  string
}

// inviteSent is an invite the relay made, on its way to the clipboard. The code
// is never drawn or logged.
type inviteSent struct{ code, name string }

func (a *App) openInvite(target inviteTarget, remote, onHome bool) {
	st := &a.inviteUI
	st.open, st.target, st.remote, st.onHome = true, target, remote, onHome
}

// makeInvite creates the invite of the dialog's room.
func (a *App) makeInvite(gtx C) {
	st := &a.inviteUI
	d, uses, t := expiryChoices[st.expiry].d, st.uses, st.target
	if !st.remote {
		code, err := a.be.CreateInvite(d, uses)
		a.inviteMade(err)
		if err == nil {
			a.writeClipboard(gtx, code)
			a.showToast("Invite copied to clipboard")
		}
		return
	}
	go func() {
		var code string
		var err error
		if t.relay == "" {
			code, err = a.be.CreateInvite(d, uses)
		} else {
			code, _, err = a.be.CreateInviteFor(t.relay, t.room, d, uses)
		}
		if err != nil && t.name != "" {
			err = fmt.Errorf("%s: %w", t.name, err)
		}
		a.inviteMade(err)
		if err == nil {
			a.mu.Lock()
			a.invite = inviteSent{code, t.name}
			a.mu.Unlock()
		}
		a.invalidate()
	}()
}

func (a *App) inviteMade(err error) {
	if err != nil {
		a.setErr(err.Error())
		a.showToast(err.Error())
	}
}

// takeInvite puts an invite the relay made on the clipboard.
func (a *App) takeInvite(gtx C) {
	a.mu.Lock()
	sent := a.invite
	a.invite = inviteSent{}
	a.mu.Unlock()
	if sent.code == "" {
		return
	}
	a.writeClipboard(gtx, sent.code)
	txt := "Invite copied to clipboard"
	if sent.name != "" {
		txt = "Invite to " + sent.name + " copied to clipboard"
	}
	a.showToast(txt)
}

var expiryChoices = []struct {
	label string
	d     time.Duration
}{{"15 minutes", 15 * time.Minute}, {"1 hour", time.Hour}, {"24 hours", 24 * time.Hour}}

func (a *App) inviteList(gtx C, h *engine.HostView) D {
	if len(h.Invites) == 0 {
		return layout.Inset{Top: 10}.Layout(gtx, func(gtx C) D { return a.sub(gtx, "No active invites.") })
	}
	var kids []layout.FlexChild
	for _, inv := range h.Invites {
		inv := inv
		row := a.room.invs[inv.ID]
		if row == nil {
			row = &invRow{}
			a.room.invs[inv.ID] = row
		}
		if row.copy.Clicked(gtx) {
			if code, ok := a.be.InviteCode(inv.ID); ok {
				a.writeClipboard(gtx, code)
				a.showToast("Invite copied to clipboard")
			}
		}
		if row.revoke.Clicked(gtx) {
			a.be.RevokeInvite(inv.ID)
		}
		kids = append(kids, layout.Rigid(func(gtx C) D {
			return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
				return panel(gtx, colPanel2, 10, 10, func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Flexed(1, func(gtx C) D {
							return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
								layout.Rigid(func(gtx C) D { return a.label(gtx, "Expires in "+untilText(inv.Expires), 13.5, colText, bold, oneLine) }),
								layout.Rigid(func(gtx C) D {
									t := plural(inv.UsesLeft, "use") + " left"
									if inv.Reserved {
										t += " · someone is waiting"
									}
									return a.sub(gtx, t)
								}),
							)
						}),
						layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &row.copy, icCopy, colSub, 36) }),
						layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &row.revoke, icDelete, colBad, 36) }),
					)
				})
			})
		}))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

func untilText(t time.Time) string {
	d := time.Until(t)
	switch {
	case d <= 0:
		return "0 min"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes())+1)
	}
	return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
}

func (a *App) memberList(gtx C, h *engine.HostView) D {
	if len(h.Members) == 0 {
		return a.sub(gtx, "Nobody is remembered yet. Choose Allow & remember when someone asks to join, and they can come back without an invite.")
	}
	var kids []layout.FlexChild
	for _, m := range h.Members {
		m := m
		btn := a.room.members[m.Key]
		if btn == nil {
			btn = new(widget.Clickable)
			a.room.members[m.Key] = btn
		}
		if btn.Clicked(gtx) {
			a.report(a.be.RemoveMember(m.Key))
		}
		cj := a.rl.canJoin[m.Key]
		if cj == nil {
			cj = new(canJoinUI)
			a.rl.canJoin[m.Key] = cj
		}
		if cj.b.Update(gtx) {
			cj.changed = time.Now()
			a.bg(cj.send.set(cj.b.Value, func(v bool) error { return a.be.SetMemberCanJoinWithoutOwner(m.Key, v) }))
		} else if time.Since(cj.changed) > 2*time.Second {
			cj.b.Value = m.CanJoinWithoutOwner // follows the engine once it has had time to answer
		}
		kids = append(kids, layout.Rigid(func(gtx C) D {
			return layout.Inset{Bottom: 12}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D {
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(func(gtx C) D {
								col := colDim
								if m.Online {
									col = colGood
								}
								return dot(gtx, 9, col)
							}),
							layout.Rigid(spx(10).Layout),
							layout.Flexed(1, func(gtx C) D {
								return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
									layout.Rigid(func(gtx C) D { return a.label(gtx, ltr(m.Name), 14, colText, bold, oneLine) }),
									layout.Rigid(func(gtx C) D { return a.label(gtx, "Fingerprint "+m.Fingerprint, 11.5, colDim, oneLine) }),
								)
							}),
							layout.Rigid(func(gtx C) D { return a.button(gtx, btn, "Remove", btnGhost, 34) }),
						)
					}),
					layout.Rigid(sp(4).Layout),
					layout.Rigid(func(gtx C) D {
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(spx(19).Layout),
							layout.Flexed(1, func(gtx C) D {
								return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
									layout.Rigid(func(gtx C) D { return a.label(gtx, "Can join without me", 13, colText) }),
									layout.Rigid(func(gtx C) D { return a.sub(gtx, "Counts only on a relay, while you are away.") }),
								)
							}),
							layout.Rigid(spx(10).Layout),
							layout.Rigid(func(gtx C) D { return a.toggle(gtx, &cj.b) }),
						)
					}),
				)
			})
		}))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

func (a *App) networkView(gtx C, n server.NetworkStatus, s config.Settings) D {
	port := s.Port
	if len(n.Listen) > 0 {
		port = int(n.Listen[0].Port())
	}
	msg, col := portStatusLine(n, port, s)
	pub := "unknown yet"
	switch {
	case n.PortMapAddr.IsValid():
		pub = n.PortMapAddr.String()
	case n.STUNAddr.IsValid():
		pub = n.STUNAddr.String()
	case s.PublicAddr != "":
		pub = s.PublicAddr
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			return layout.Flex{}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return layout.Inset{Top: 5}.Layout(gtx, func(gtx C) D { return dot(gtx, 9, col) }) }),
				layout.Rigid(spx(10).Layout),
				layout.Flexed(1, func(gtx C) D { return a.label(gtx, msg, 13.5, colText) }),
			)
		}),
		layout.Rigid(func(gtx C) D {
			switch n.PortMap {
			case server.PortMapMapped, server.PortMapSearching:
				return D{}
			}
			return layout.Inset{Top: 6}.Layout(gtx, func(gtx C) D { return a.button(gtx, &a.rl.netSet, "Hosting settings", btnGhost, 34) })
		}),
		layout.Rigid(func(gtx C) D {
			var warn string
			switch n.Problem() {
			case server.NATVPN:
				warn = "Your internet traffic seems to go through a VPN. Turn it off while hosting, or exclude SquadVoice from it, or friends may not be able to connect. A private relay does not have this problem."
			case server.NATCGNAT:
				warn = "Your internet provider or a second router shares one address between several homes (CGNAT), so friends cannot reach this PC directly. Host on a private relay, or use an overlay VPN such as Tailscale."
			default:
				return D{}
			}
			return layout.Inset{Top: 10}.Layout(gtx, func(gtx C) D {
				return layout.Flex{}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return layout.Inset{Top: 5}.Layout(gtx, func(gtx C) D { return dot(gtx, 9, colWarn) }) }),
					layout.Rigid(spx(10).Layout),
					layout.Flexed(1, func(gtx C) D { return a.label(gtx, warn, 13.5, colText) }),
				)
			})
		}),
		layout.Rigid(sp(10).Layout),
		layout.Rigid(func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Flexed(1, func(gtx C) D {
					txt := "Public address: hidden"
					if a.room.showAddr {
						txt = "Public address: " + pub
					}
					return a.label(gtx, txt, 13.5, colSub, oneLine)
				}),
				layout.Rigid(func(gtx C) D {
					txt := "Show"
					if a.room.showAddr {
						txt = "Hide"
					}
					return a.button(gtx, &a.room.showAddrBtn, txt, btnGhost, 34)
				}),
			)
		}),
	)
}

func (a *App) layoutInviteDialog(gtx C) D {
	st := &a.inviteUI
	for i := range st.exp {
		if st.exp[i].Clicked(gtx) {
			st.expiry = i
		}
	}
	if st.minus.Clicked(gtx) && st.uses > 1 {
		st.uses--
	}
	if st.plus.Clicked(gtx) && st.uses < 15 {
		st.uses++
	}
	if st.cancel.Clicked(gtx) || a.escapePressed(gtx) {
		st.open = false
	}
	if st.create.Clicked(gtx) && st.open {
		a.makeInvite(gtx)
		st.open = false
	}
	title := "Create invite"
	if st.target.name != "" {
		title = "Invite to " + st.target.name
	}
	fill(gtx, colScrim)
	return layout.Center.Layout(gtx, func(gtx C) D {
		return layout.Inset{Left: 20, Right: 20}.Layout(gtx, func(gtx C) D {
			return outlined(gtx, colPanel, colLine, 16, 18, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.label(gtx, title, 18, colText, bold) }),
					layout.Rigid(sp(14).Layout),
					layout.Rigid(func(gtx C) D { return a.sub(gtx, "Expires after") }),
					layout.Rigid(sp(6).Layout),
					layout.Rigid(func(gtx C) D {
						var kids []layout.FlexChild
						for i, c := range expiryChoices {
							i, c := i, c
							if i > 0 {
								kids = append(kids, layout.Rigid(spx(8).Layout))
							}
							kids = append(kids, layout.Flexed(1, func(gtx C) D {
								gtx.Constraints.Min.X = gtx.Constraints.Max.X
								k := btnSecondary
								if st.expiry == i {
									k = btnPrimary
								}
								return a.compactButton(gtx, &st.exp[i], c.label, k)
							}))
						}
						return layout.Flex{}.Layout(gtx, kids...)
					}),
					layout.Rigid(sp(14).Layout),
					layout.Rigid(func(gtx C) D { return a.sub(gtx, "How many people can use it") }),
					layout.Rigid(sp(6).Layout),
					layout.Rigid(func(gtx C) D {
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &st.minus, icRemove, "", btnSecondary, 40, st.uses > 1) }),
							layout.Flexed(1, func(gtx C) D {
								return a.label(gtx, strconvI(st.uses), 20, colText, bold, center)
							}),
							layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &st.plus, icAdd, "", btnSecondary, 40, st.uses < 15) }),
						)
					}),
					layout.Rigid(sp(14).Layout),
					layout.Rigid(func(gtx C) D {
						return a.sub(gtx, "Each person still needs your approval. The invite goes to your clipboard and is never displayed.")
					}),
					layout.Rigid(sp(16).Layout),
					layout.Rigid(func(gtx C) D {
						return layout.Flex{}.Layout(gtx,
							layout.Flexed(1, func(gtx C) D {
								gtx.Constraints.Min.X = gtx.Constraints.Max.X
								return a.button(gtx, &st.cancel, "Cancel", btnSecondary, 44)
							}),
							layout.Rigid(spx(8).Layout),
							layout.Flexed(1.5, func(gtx C) D {
								gtx.Constraints.Min.X = gtx.Constraints.Max.X
								return a.buttonIcon(gtx, &st.create, icCopy, "Create & copy", btnPrimary, 44, true)
							}),
						)
					}),
				)
			})
		})
	})
}
