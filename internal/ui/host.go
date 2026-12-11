package ui

import (
	"fmt"
	"time"

	"gioui.org/layout"
	"gioui.org/widget"

	"squadvoice/internal/config"
	"squadvoice/internal/engine"
	"squadvoice/internal/server"
)

type inviteState struct {
	open                        bool
	expiry                      int
	uses                        int
	exp                         [3]widget.Clickable
	minus, plus, create, cancel widget.Clickable
}

var expiryChoices = []struct {
	label string
	d     time.Duration
}{{"15 minutes", 15 * time.Minute}, {"1 hour", time.Hour}, {"24 hours", 24 * time.Hour}}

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

func (a *App) hostPanel(gtx C, snap engine.Snapshot, s config.Settings) []W {
	r := &a.room
	h := snap.Host
	if r.invite.Clicked(gtx) {
		a.inviteUI.open = true
	}
	if r.lock.Update(gtx) {
		a.be.SetLocked(r.lock.Value)
	} else {
		r.lock.Value = h.Locked
	}
	if r.showAddrBtn.Clicked(gtx) {
		r.showAddr = !r.showAddr
	}

	var items []W
	items = append(items, a.section("Invite friends", func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D {
				return a.sub(gtx, "The invite is copied to your clipboard and never shown here, because it contains your IP address. Send it privately.")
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
	}))
	items = append(items, a.section("Remembered devices", func(gtx C) D { return a.memberList(gtx, h) }))
	items = append(items, a.section("Network", func(gtx C) D { return a.networkView(gtx, h.Network, s) }))
	return items
}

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
		kids = append(kids, layout.Rigid(func(gtx C) D {
			return layout.Inset{Bottom: 6}.Layout(gtx, func(gtx C) D {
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
			})
		}))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

func (a *App) networkView(gtx C, n server.NetworkStatus, s config.Settings) D {
	var msg string
	var col colorNRGBA
	port := s.Port
	if len(n.Listen) > 0 {
		port = int(n.Listen[0].Port())
	}
	switch n.UPnP {
	case server.UPnPMapped:
		msg, col = "UPnP worked: your router forwards UDP port "+strconvI(port)+" to this PC.", colGood
	case server.UPnPFailed:
		msg, col = "UPnP failed. Forward UDP port "+strconvI(port)+" to this PC on your router, or play over a VPN such as Tailscale or Radmin.", colWarn
	case server.UPnPSearching:
		msg, col = "Looking for your router (UPnP)…", colSub
	default:
		msg, col = "UPnP is off. Friends outside your network need UDP port "+strconvI(port)+" forwarded.", colWarn
	}
	pub := "unknown yet"
	switch {
	case n.UPnPAddr.IsValid():
		pub = n.UPnPAddr.String()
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
			if !n.VPNSuspected() {
				return D{}
			}
			return layout.Inset{Top: 10}.Layout(gtx, func(gtx C) D {
				return layout.Flex{}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return layout.Inset{Top: 5}.Layout(gtx, func(gtx C) D { return dot(gtx, 9, colWarn) }) }),
					layout.Rigid(spx(10).Layout),
					layout.Flexed(1, func(gtx C) D {
						return a.label(gtx, "Your internet traffic seems to go through a VPN. Turn it off while hosting, or exclude SquadVoice from it, or friends may not be able to connect.", 13.5, colText)
					}),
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
	if st.cancel.Clicked(gtx) {
		st.open = false
	}
	if st.create.Clicked(gtx) {
		code, err := a.be.CreateInvite(expiryChoices[st.expiry].d, st.uses)
		if err != nil {
			a.setErr(err.Error())
			a.showToast(err.Error())
		} else {
			a.writeClipboard(gtx, code)
			a.showToast("Invite copied to clipboard")
		}
		st.open = false
	}
	fill(gtx, colScrim)
	return layout.Center.Layout(gtx, func(gtx C) D {
		return layout.Inset{Left: 20, Right: 20}.Layout(gtx, func(gtx C) D {
			return outlined(gtx, colPanel, colLine, 16, 18, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.label(gtx, "Create invite", 18, colText, bold) }),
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
								return a.button(gtx, &st.exp[i], c.label, k, 40)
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
