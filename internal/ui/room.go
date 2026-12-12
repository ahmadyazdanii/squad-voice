package ui

import (
	"image"
	"image/color"
	"io"
	"math"
	"strings"
	"time"

	"gioui.org/io/clipboard"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"

	"squadvoice/internal/config"
	"squadvoice/internal/engine"
)

type userRow struct {
	click        widget.Clickable
	vol          widget.Float
	mute         widget.Clickable
	smute        widget.Clickable
	watch        widget.Clickable
	stopShare    widget.Clickable
	kick         widget.Clickable
	confirm      bool
	confirmUntil time.Time
}

type reqRow struct{ once, remember, deny widget.Clickable }
type invRow struct{ copy, revoke widget.Clickable }

type roomState struct {
	wait     waitingState
	tab      int
	tabs     [2]widget.Clickable
	users    map[uint8]*userRow
	expanded int
	reqs     map[uint32]*reqRow
	invs     map[[8]byte]*invRow
	members  map[[32]byte]*widget.Clickable
	list     layout.List
	hostList layout.List

	mute, deaf, set, leave widget.Clickable
	invite                 widget.Clickable
	lock                   widget.Bool
	showAddr               bool
	showAddrBtn            widget.Clickable
}

func (a *App) writeClipboard(gtx C, text string) {
	gtx.Execute(clipboard.WriteCmd{Type: "application/text", Data: io.NopCloser(strings.NewReader(text))})
}

func (a *App) layoutRoom(gtx C, snap engine.Snapshot, s config.Settings) D {
	r := &a.room
	if r.mute.Clicked(gtx) {
		a.be.SetMuted(!snap.Muted)
	}
	if r.deaf.Clicked(gtx) {
		a.be.SetDeafened(!snap.Deafened)
	}
	if r.set.Clicked(gtx) {
		a.openSettings()
	}
	if r.leave.Clicked(gtx) {
		go func() { a.be.Leave(); a.invalidate() }()
	}
	for i := range r.tabs {
		if r.tabs[i].Clicked(gtx) {
			r.tab = i
		}
	}
	if !snap.Hosting {
		r.tab = 0
	}
	// With the host tabs a narrow header has no room for a third icon: the music
	// action then moves into the room list (see musicRow).
	a.music.tight = snap.Hosting && gtx.Constraints.Max.X < gtx.Dp(400)

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return a.roomHeader(gtx, snap) }),
		layout.Flexed(1, func(gtx C) D {
			var items []W
			items = append(items, a.roomNotices(snap)...)
			if r.tab == 0 || !snap.Hosting {
				items = append(items, a.musicCard(snap)...)
				if a.music.tight {
					items = append(items, a.musicRow(snap)...)
				}
			}
			if snap.Host != nil {
				items = append(items, a.requestCards(gtx, snap)...)
			}
			if r.tab == 1 && snap.Hosting {
				items = append(items, a.hostPanel(gtx, snap, s)...)
				return a.scrollWith(gtx, &r.hostList, items)
			}
			items = append(items, a.userRows(gtx, snap)...)
			return a.scrollWith(gtx, &r.list, items)
		}),
		layout.Rigid(func(gtx C) D { return a.bottomBar(gtx, snap, s) }),
	)
}

func (a *App) scrollWith(gtx C, l *layout.List, items []W) D {
	items = append(items, func(gtx C) D { return layout.Spacer{Height: 12}.Layout(gtx) })
	d := a.scroll(gtx, l, items)
	if t := a.currentToast(); t != "" {
		// A toast floats above the bottom bar.
		layout.S.Layout(gtx, func(gtx C) D {
			return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D {
				return panel(gtx, rgb(0x2b3a52), 10, 0, func(gtx C) D {
					return layout.Inset{Left: 14, Right: 14, Top: 9, Bottom: 9}.Layout(gtx, func(gtx C) D {
						return a.label(gtx, t, 13.5, colText, bold)
					})
				})
			})
		})
	}
	return d
}

func (a *App) roomHeader(gtx C, snap engine.Snapshot) D {
	r := &a.room
	title := "Voice room"
	if snap.Hosting {
		title = "Your room"
	} else {
		for _, u := range snap.Users {
			if u.Host {
				title = ltr(u.Name) + "'s room"
			}
		}
	}
	status := strconvI(len(snap.Users)) + " in room"
	if snap.Phase == engine.PhaseReconnecting {
		status = "Reconnecting…"
	} else if snap.Self.PingMs > 0 {
		status += " · " + strconvI(snap.Self.PingMs) + " ms"
	}
	return layout.Inset{Left: pagePad, Right: pagePad, Top: 14, Bottom: 8}.Layout(gtx, func(gtx C) D {
		pend := 0
		tabPad := unit.Dp(14)
		if snap.Hosting {
			pend = len(snap.Host.Pending)
			if gtx.Constraints.Max.X < gtx.Dp(400) { // the tabs give room to the share pill
				tabPad = 11
			}
		}
		a.share.budget = 0
		if snap.Hosting {
			// Keep about 8 characters of the title visible: give the share pill
			// what is left, and tighten the tabs if even its compact form misses.
			tp := []rune(title)
			if len(tp) > 8 {
				tp = append(tp[:8], '…')
			}
			mg := gtx
			mg.Constraints = layout.Constraints{Max: image.Pt(gtx.Constraints.Max.X, gtx.Dp(60))}
			rec := op.Record(gtx.Ops)
			titleMin := a.label(mg, string(tp), 19, colText, bold, oneLine).Size.X + gtx.Dp(6) // slack for the ellipsis fit
			rec.Stop()
			tabsW := func(pad unit.Dp) int {
				rec := op.Record(gtx.Ops)
				defer rec.Stop()
				return a.tabBody(mg, "Voice", false, 0, pad).Size.X + a.tabBody(mg, "Host", false, pend, pad).Size.X + 2*gtx.Dp(3)
			}
			gap, gear := gtx.Dp(6), gtx.Dp(40)
			if !a.music.tight {
				gear += gtx.Dp(40) // the music action
			}
			budget := shareBudget(gtx.Constraints.Max.X, titleMin, tabsW(tabPad), gap, gear)
			if a.share.ctl.cur > 0 || a.share.ctl.to > 0 {
				cw := a.pillWidth(gtx, a.share.pill, 0)
				for _, pad := range []unit.Dp{8, 6} {
					if tabPad > pad && cw > budget {
						tabPad = pad
						budget = shareBudget(gtx.Constraints.Max.X, titleMin, tabsW(tabPad), gap, gear)
					}
				}
			}
			a.share.budget = budget
		}
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.label(gtx, title, 19, colText, bold, oneLine) }),
					layout.Rigid(func(gtx C) D { return a.label(gtx, status, 12.5, colSub, oneLine) }),
				)
			}),
			layout.Rigid(func(gtx C) D {
				if !snap.Hosting {
					return D{}
				}
				return panel(gtx, colPanel, 10, 3, func(gtx C) D {
					return layout.Flex{}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return a.tab(gtx, &r.tabs[0], "Voice", r.tab == 0, 0, tabPad) }),
						layout.Rigid(func(gtx C) D { return a.tab(gtx, &r.tabs[1], "Host", r.tab == 1, pend, tabPad) }),
					)
				})
			}),
			layout.Rigid(spx(6).Layout),
			layout.Rigid(func(gtx C) D { return a.shareControl(gtx, snap) }),
			layout.Rigid(func(gtx C) D {
				if a.music.tight {
					return D{}
				}
				return a.musicControl(gtx, snap)
			}),
			layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &r.set, icSettings, colSub, 40) }),
		)
	})
}

// tabBody lays out one header tab (text and badge) with horizontal padding pad.
func (a *App) tabBody(gtx C, txt string, on bool, badge int, pad unit.Dp) D {
	return layout.Inset{Left: pad, Right: pad, Top: 6, Bottom: 6}.Layout(gtx, func(gtx C) D {
		col := colSub
		if on {
			col = colText
		}
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return a.label(gtx, txt, 13.5, col, bold, oneLine) }),
			layout.Rigid(func(gtx C) D {
				if badge == 0 {
					return D{}
				}
				return layout.Inset{Left: 6}.Layout(gtx, func(gtx C) D { return a.chip(gtx, strconvI(badge), rgb(0x1a1204), colWarn) })
			}),
		)
	})
}

func (a *App) tab(gtx C, c *widget.Clickable, txt string, on bool, badge int, pad unit.Dp) D {
	return c.Layout(gtx, func(gtx C) D {
		m := op.Record(gtx.Ops)
		dims := a.tabBody(gtx, txt, on, badge, pad)
		call := m.Stop()
		if on {
			rrect(gtx, dims.Size, gtx.Dp(8), colPanel2)
		}
		call.Add(gtx.Ops)
		return dims
	})
}

func (a *App) roomNotices(snap engine.Snapshot) []W {
	var items []W
	add := func(ic iconID, col colorNRGBA, msg string) {
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: 8}.Layout(gtx, func(gtx C) D { return a.banner(gtx, ic, col, msg) })
		})
	}
	if snap.Phase == engine.PhaseReconnecting {
		add(icWarning, colWarn, "Connection lost. Reconnecting…")
	}
	if snap.AudioError != "" {
		add(icWarning, colBad, snap.AudioError)
	}
	if snap.Self.ServerMuted {
		add(icBlock, colWarn, "The host has muted you.")
	}
	if snap.MyShare.EndReason != "" && !snap.MyShare.Active {
		items = append(items, a.shareEndBanner(snap))
	}
	if snap.Music.EndReason != "" && !snap.Music.Active {
		items = append(items, a.musicEndBanner(snap))
	}
	if e := a.cfg.SaveError(); e != "" {
		add(icError, colBad, "Settings could not be saved. "+e)
	}
	return items
}

func (a *App) requestCards(gtx C, snap engine.Snapshot) []W {
	var items []W
	for i, p := range snap.Host.Pending {
		p := p
		row := a.room.reqs[p.ID]
		if row == nil {
			row = &reqRow{}
			a.room.reqs[p.ID] = row
		}
		if row.once.Clicked(gtx) {
			a.report(a.be.Allow(p.ID, false))
		}
		if row.remember.Clicked(gtx) {
			a.report(a.be.Allow(p.ID, true))
		}
		if row.deny.Clicked(gtx) {
			a.report(a.be.Deny(p.ID))
		}
		more := len(snap.Host.Pending) - 1
		first := i == 0
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D {
				return outlined(gtx, colPanel, colAccent, 14, 14, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
								layout.Rigid(func(gtx C) D { return a.icon(gtx, icPerson, 20, colAccent) }),
								layout.Rigid(spx(8).Layout),
								layout.Flexed(1, func(gtx C) D { return a.label(gtx, ltr(p.Name)+" wants to join", 16, colText, bold) }),
							)
						}),
						layout.Rigid(func(gtx C) D {
							if !p.DuplicateName {
								return D{}
							}
							return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
								return layout.Flex{}.Layout(gtx,
									layout.Rigid(func(gtx C) D { return a.icon(gtx, icWarning, 16, colWarn) }),
									layout.Rigid(spx(6).Layout),
									layout.Flexed(1, func(gtx C) D { return a.label(gtx, "Someone here already has this name.", 13, colWarn) }),
								)
							})
						}),
						layout.Rigid(sp(10).Layout),
						layout.Rigid(func(gtx C) D { return a.sub(gtx, "Safety code") }),
						layout.Rigid(func(gtx C) D { return a.label(gtx, p.SafetyCode, 32, colText, bold, oneLine) }),
						layout.Rigid(func(gtx C) D {
							return a.sub(gtx, "Ask them to read their code over a call or message. If it differs, deny.")
						}),
						layout.Rigid(func(gtx C) D {
							return layout.Inset{Top: 4}.Layout(gtx, func(gtx C) D {
								return a.label(gtx, "Device fingerprint "+p.Fingerprint, 11.5, colDim, oneLine)
							})
						}),
						layout.Rigid(sp(12).Layout),
						layout.Rigid(func(gtx C) D {
							return layout.Flex{}.Layout(gtx,
								layout.Flexed(1, func(gtx C) D {
									gtx.Constraints.Min.X = gtx.Constraints.Max.X
									return a.button(gtx, &row.once, "Allow once", btnPrimary, 42)
								}),
								layout.Rigid(spx(8).Layout),
								layout.Flexed(1, func(gtx C) D {
									gtx.Constraints.Min.X = gtx.Constraints.Max.X
									return a.button(gtx, &row.remember, "Allow & remember", btnGood, 42)
								}),
							)
						}),
						layout.Rigid(sp(8).Layout),
						layout.Rigid(func(gtx C) D {
							gtx.Constraints.Min.X = gtx.Constraints.Max.X
							return a.button(gtx, &row.deny, "Deny", btnDanger, 40)
						}),
						layout.Rigid(func(gtx C) D {
							if !first || more == 0 {
								return D{}
							}
							return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D { return a.sub(gtx, "+"+strconvI(more)+" more waiting") })
						}),
					)
				})
			})
		})
		break // one card at a time keeps the screen readable
	}
	return items
}

func (a *App) userRows(gtx C, snap engine.Snapshot) []W {
	r := &a.room
	var items []W
	for _, u := range snap.Users {
		u := u
		row := r.users[u.ID]
		if row == nil {
			row = &userRow{}
			r.users[u.ID] = row
		}
		if u.Self {
			// Your own roster flags can lag behind the share itself.
			u.Sharing = u.Sharing || snap.MyShare.Active
			u.SharePaused = snap.MyShare.Active && snap.MyShare.Paused || (!snap.MyShare.Active && u.SharePaused)
		} else if row.watch.Clicked(gtx) && u.Sharing {
			a.toggleWatch(u.ID, u.Name, u.Viewing)
		}
		if !u.Self && row.click.Clicked(gtx) {
			if r.expanded == int(u.ID) {
				r.expanded = -1
			} else {
				r.expanded = int(u.ID)
			}
			row.confirm = false
		}
		expanded := r.expanded == int(u.ID) && !u.Self
		if !expanded {
			row.confirm = false
		}
		if expanded {
			a.userControls(gtx, snap, u, row)
		}
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: 8}.Layout(gtx, func(gtx C) D {
				return panel(gtx, colPanel, 12, 0, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return a.userHeader(gtx, u, row, expanded) }),
						layout.Rigid(func(gtx C) D {
							if !expanded {
								return D{}
							}
							return a.userExpanded(gtx, snap, u, row)
						}),
					)
				})
			})
		})
	}
	if len(snap.Users) == 1 && snap.Hosting {
		items = append(items, func(gtx C) D {
			return layout.Inset{Top: 14}.Layout(gtx, func(gtx C) D {
				return a.label(gtx, "You are the only one here. Open the Host tab and create an invite to bring a friend in.", 13.5, colSub, center)
			})
		})
	}
	return items
}

// userControls handles the input of an expanded user row before layout.
func (a *App) userControls(gtx C, snap engine.Snapshot, u engine.UserView, row *userRow) {
	if row.vol.Update(gtx) {
		pct := int(math.Round(float64(row.vol.Value) * 200))
		if pct >= 96 && pct <= 104 {
			pct = 100
		}
		a.be.SetUserVolume(u.ID, pct)
		row.vol.Value = float32(pct) / 200
	} else if !row.vol.Dragging() {
		row.vol.Value = float32(u.VolumePct) / 200
	}
	if row.mute.Clicked(gtx) {
		a.be.SetUserMuted(u.ID, !u.LocalMuted)
	}
	if snap.Hosting {
		if row.smute.Clicked(gtx) {
			a.report(a.be.SetServerMuted(u.ID, !u.ServerMuted))
		}
		if row.stopShare.Clicked(gtx) {
			a.report(a.be.StopUserShare(u.ID))
		}
		if row.kick.Clicked(gtx) {
			if row.confirm && time.Now().Before(row.confirmUntil) {
				row.confirm = false
				a.report(a.be.Kick(u.ID))
			} else {
				row.confirm = true
				row.confirmUntil = time.Now().Add(4 * time.Second)
				time.AfterFunc(4100*time.Millisecond, a.invalidate)
			}
		}
		if row.confirm && time.Now().After(row.confirmUntil) {
			row.confirm = false
		}
	}
}

func (a *App) userHeader(gtx C, u engine.UserView, row *userRow, expanded bool) D {
	content := func(gtx C) D {
		return layout.UniformInset(10).Layout(gtx, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.avatar(gtx, u.Name, 42, u.Speaking && !u.LocalMuted) }),
				layout.Rigid(spx(12).Layout),
				layout.Flexed(1, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
								layout.Flexed(1, func(gtx C) D {
									return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
										layout.Flexed(1, func(gtx C) D { return a.label(gtx, ltr(u.Name), 15, colText, bold, oneLine) }),
										layout.Rigid(func(gtx C) D {
											if u.Self {
												return layout.Inset{Left: 6}.Layout(gtx, func(gtx C) D { return a.chip(gtx, "YOU", colSub, colPanel2) })
											}
											return D{}
										}),
										layout.Rigid(func(gtx C) D {
											if !u.Sharing {
												return D{}
											}
											return layout.Inset{Left: 6}.Layout(gtx, func(gtx C) D { return a.shareChip(gtx, u, &row.watch) })
										}),
										layout.Rigid(func(gtx C) D {
											if !u.Sharing || !u.ShareAudio {
												return D{}
											}
											// The share has sound.
											return layout.Inset{Left: 4}.Layout(gtx, func(gtx C) D { return a.icon(gtx, icVolumeUp, 15, colSub) })
										}),
										layout.Rigid(func(gtx C) D {
											if u.Host {
												return layout.Inset{Left: 6}.Layout(gtx, func(gtx C) D { return a.icon(gtx, icStar, 16, colWarn) })
											}
											return D{}
										}),
									)
								}),
							)
						}),
						layout.Rigid(func(gtx C) D { return a.sub(gtx, userStatus(u)) }),
						layout.Rigid(func(gtx C) D {
							txt := ownConnection(u)
							if txt == "" {
								return D{}
							}
							return layout.Inset{Top: 2}.Layout(gtx, func(gtx C) D { return a.label(gtx, txt, 11.5, colDim) })
						}),
					)
				}),
				layout.Rigid(func(gtx C) D { return a.userIcons(gtx, u) }),
				layout.Rigid(func(gtx C) D {
					if u.Self {
						return D{}
					}
					ic := icExpandMore
					if expanded {
						ic = icExpandLess
					}
					return layout.Inset{Left: 4}.Layout(gtx, func(gtx C) D { return a.icon(gtx, ic, 20, colDim) })
				}),
			)
		})
	}
	if u.Self {
		return content(gtx)
	}
	return row.click.Layout(gtx, content)
}

// ownConnection describes the user's own network link on their row, for
// example "Your connection: 23 ms, upload loss 0%, download loss 2%". Parts
// that are not known yet are left out, and the whole line is empty when
// nothing is known or the link is loopback (the host's own client).
func ownConnection(u engine.UserView) string {
	if !u.Self || !u.LinkKnown {
		return ""
	}
	var parts []string
	if u.PingMs > 0 {
		parts = append(parts, strconvI(u.PingMs)+" ms")
	}
	if u.UpLossPct >= 0 {
		parts = append(parts, "upload loss "+strconvI(u.UpLossPct)+"%")
	}
	if u.DownLossPct >= 0 {
		parts = append(parts, "download loss "+strconvI(u.DownLossPct)+"%")
	}
	if len(parts) == 0 {
		return ""
	}
	return "Your connection: " + strings.Join(parts, ", ")
}

func userStatus(u engine.UserView) string {
	switch {
	case u.Deafened:
		return "Deafened"
	case u.ServerMuted:
		return "Muted by the host"
	case u.Muted:
		return "Muted"
	case u.LocalMuted:
		return "Muted for you"
	case u.Speaking:
		return "Speaking"
	}
	if u.PingMs > 0 || u.LossPct > 0 {
		s := strconvI(u.PingMs) + " ms"
		if u.LossPct > 0 {
			s += " · " + strconvI(u.LossPct) + "% loss"
		}
		return s
	}
	return "Connected"
}

func (a *App) userIcons(gtx C, u engine.UserView) D {
	var kids []layout.FlexChild
	add := func(ic iconID, col colorNRGBA, strike bool) {
		kids = append(kids, layout.Rigid(func(gtx C) D {
			return layout.Inset{Left: 6}.Layout(gtx, func(gtx C) D {
				d := a.icon(gtx, ic, 18, col)
				if strike {
					slash(gtx, d.Size.X, col, float32(gtx.Dp(2)))
				}
				return d
			})
		}))
	}
	if u.Watching {
		add(icEye, colSub, false)
	}
	if u.ServerMuted {
		add(icBlock, colWarn, false)
	}
	if u.Deafened {
		add(icHeadset, colBad, true)
	} else if u.Muted {
		add(icMicOff, colBad, false)
	}
	if u.LocalMuted {
		add(icVolumeOff, colWarn, false)
	}
	if u.LossPct >= 5 {
		kids = append(kids, layout.Rigid(func(gtx C) D {
			return layout.Inset{Left: 8}.Layout(gtx, func(gtx C) D { return a.chip(gtx, strconvI(u.LossPct)+"%", rgb(0x1a1204), colWarn) })
		}))
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx, kids...)
}

func (a *App) userExpanded(gtx C, snap engine.Snapshot, u engine.UserView, row *userRow) D {
	return layout.Inset{Left: 12, Right: 12, Bottom: 12}.Layout(gtx, func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.icon(gtx, icVolumeUp, 18, colSub) }),
					layout.Rigid(spx(8).Layout),
					layout.Flexed(1, func(gtx C) D { return a.slider(gtx, &row.vol, colAccent) }),
					layout.Rigid(spx(10).Layout),
					layout.Rigid(func(gtx C) D {
						gtx.Constraints.Min.X = gtx.Dp(44)
						return a.label(gtx, strconvI(int(math.Round(float64(row.vol.Value)*200)))+"%", 13, colText, oneLine)
					}),
				)
			}),
			layout.Rigid(sp(8).Layout),
			layout.Rigid(func(gtx C) D {
				txt := "Mute for me"
				if u.LocalMuted {
					txt = "Unmute for me"
				}
				kids := []layout.FlexChild{
					layout.Flexed(1, func(gtx C) D {
						gtx.Constraints.Min.X = gtx.Constraints.Max.X
						return a.button(gtx, &row.mute, txt, btnSecondary, 38)
					}),
				}
				if snap.Hosting {
					st := "Mute for everyone"
					if u.ServerMuted {
						st = "Unmute for everyone"
					}
					kids = append(kids, layout.Rigid(spx(8).Layout), layout.Flexed(1, func(gtx C) D {
						gtx.Constraints.Min.X = gtx.Constraints.Max.X
						return a.button(gtx, &row.smute, st, btnSecondary, 38)
					}))
				}
				return layout.Flex{}.Layout(gtx, kids...)
			}),
			layout.Rigid(func(gtx C) D {
				if !snap.Hosting || !u.Sharing {
					return D{}
				}
				return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
					gtx.Constraints.Min.X = gtx.Constraints.Max.X
					return a.buttonIcon(gtx, &row.stopShare, icScreen, "Stop sharing", btnSecondary, 38, true)
				})
			}),
			layout.Rigid(func(gtx C) D {
				if !snap.Hosting {
					return D{}
				}
				return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
					gtx.Constraints.Min.X = gtx.Constraints.Max.X
					txt := "Kick"
					if row.confirm {
						txt = "Click again to kick " + ltr(u.Name)
					}
					return a.button(gtx, &row.kick, txt, btnDanger, 38)
				})
			}),
		)
	})
}

// selfStatus is the one-line description of your own transmit state.
func (a *App) selfStatus(snap engine.Snapshot, s config.Settings) (string, colorNRGBA) {
	switch {
	case snap.Deafened:
		return "You are deafened and muted", colBad
	case snap.Self.ServerMuted:
		return "The host muted you", colWarn
	case snap.Muted:
		return "You are muted", colWarn
	case snap.Talking:
		return "Talking", colGood
	case s.GateMode == config.GatePTT:
		return "Hold " + s.Hotkeys.PTT.String() + " to talk", colSub
	}
	return "Voice activation: speak to talk", colSub
}

var (
	_ = image.Pt
	_ = unit.Dp(0)
)

// Sizes of the voice circle, in dp. The cell is as high as the widest halo so
// nothing is clipped or overlaps the buttons beside it.
const (
	circleCell  = 128
	circleBtn   = 72
	sideBtn     = 56
	haloInner   = 4  // gap between the button and the inner halo at rest
	haloInnerGr = 12 // extra radius at full level
	haloOuter   = 8
	haloOuterGr = 20
)

func (a *App) bottomBar(gtx C, snap engine.Snapshot, s config.Settings) D {
	r := &a.room
	statusTxt, statusCol := a.selfStatus(snap, s)
	m := op.Record(gtx.Ops)
	dims := layout.Inset{Left: pagePad, Right: pagePad, Top: 4, Bottom: 12}.Layout(gtx, func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D {
				gtx.Constraints.Min.Y = gtx.Dp(circleCell)
				gtx.Constraints.Max.Y = gtx.Dp(circleCell)
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, func(gtx C) D {
						return a.sideButton(gtx, &r.deaf, "Deafen", func(gtx C) D {
							bg := colPanel2
							if snap.Deafened {
								bg = colBad
							}
							return a.roundButton(gtx, &r.deaf, icHeadset, bg, colText, sideBtn, snap.Deafened)
						})
					}),
					layout.Flexed(1, func(gtx C) D { return a.voiceCircle(gtx, snap) }),
					layout.Flexed(1, func(gtx C) D {
						return a.sideButton(gtx, &r.leave, "Leave", func(gtx C) D {
							return a.roundButton(gtx, &r.leave, icCallEnd, rgb(0xc43b4f), rgb(0xffffff), sideBtn, false)
						})
					}),
				)
			}),
			layout.Rigid(sp(3).Layout),
			layout.Rigid(func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return a.label(gtx, statusTxt, 12.5, statusCol, bold, center, oneLine)
			}),
		)
	})
	call := m.Stop()
	rrect(gtx, dims.Size, 0, colPanel)
	call.Add(gtx.Ops)
	return dims
}

// sideButton centres a round button with a caption in its column.
func (a *App) sideButton(gtx C, _ *widget.Clickable, caption string, w W) D {
	gtx.Constraints.Min = gtx.Constraints.Max
	return layout.Center.Layout(gtx, func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(w),
			layout.Rigid(sp(4).Layout),
			layout.Rigid(func(gtx C) D { return a.label(gtx, caption, 11.5, colSub, oneLine) }),
		)
	})
}

// voiceState picks the circle's look from the self state.
type voiceState int

const (
	voiceIdle voiceState = iota // listening, below the gate
	voiceTalking
	voiceMuted
	voiceServerMuted
)

func selfVoiceState(snap engine.Snapshot) voiceState {
	switch {
	case snap.Muted:
		return voiceMuted
	case snap.Self.ServerMuted:
		return voiceServerMuted
	case snap.Talking:
		return voiceTalking
	}
	return voiceIdle
}

// voiceCircle is the mute button with two translucent halos that beat with the
// microphone level.
func (a *App) voiceCircle(gtx C, snap engine.Snapshot) D {
	r := &a.room
	st := selfVoiceState(snap)
	size := image.Pt(gtx.Constraints.Max.X, gtx.Dp(circleCell))
	gtx.Constraints = layout.Exact(size)

	target := 0.0
	if (st == voiceIdle || st == voiceTalking) && snap.AudioRunning {
		target = pulseTarget(snap.MicLevelDB)
	}
	if st == voiceMuted || st == voiceServerMuted {
		a.pulse.reset()
		a.pulseMov.Store(false)
	} else {
		a.pulseMov.Store(a.pulse.step(gtx.Now, target))
	}
	inner, outer := math.Min(1, a.pulse.inner), math.Min(1, a.pulse.outer)

	var bg, fg, halo color.NRGBA
	icon := icMic
	switch st {
	case voiceTalking:
		bg, fg, halo = colGood, rgb(0x07140e), colGood
	case voiceMuted:
		bg, fg, icon = colBad, rgb(0xffffff), icMicOff
	case voiceServerMuted:
		bg, fg, icon = colWarn, rgb(0x1a1204), icMicOff
	default:
		bg, fg, halo = mix(colPanel2, colAccent, 0.3), colText, colAccent
	}
	cx, cy := float32(size.X)/2, float32(size.Y)/2
	r0 := float32(gtx.Dp(circleBtn)) / 2
	if halo.A != 0 {
		rOut := r0 + float32(gtx.Dp(haloOuter)) + float32(gtx.Dp(haloOuterGr))*float32(outer)
		rIn := r0 + float32(gtx.Dp(haloInner)) + float32(gtx.Dp(haloInnerGr))*float32(inner)
		haloDisc(gtx, cx, cy, rOut, withAlpha(halo, uint8(20+22*outer)), withAlpha(halo, uint8(40+50*outer)))
		haloDisc(gtx, cx, cy, rIn, withAlpha(halo, uint8(36+40*inner)), withAlpha(halo, uint8(70+110*inner)))
	}
	scale := float32(1)
	if halo.A != 0 {
		scale += 0.08 * float32(inner)
	}
	rb := r0 * scale
	hit := int(2 * r0)
	hitOff := op.Offset(image.Pt(int(cx-r0), int(cy-r0))).Push(gtx.Ops)
	hg := gtx
	hg.Constraints = layout.Exact(image.Pt(hit, hit))
	r.mute.Layout(hg, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		return D{Size: image.Pt(hit, hit)}
	})
	hitOff.Pop()
	// Button face, drawn centred and scaled.
	d := int(2 * rb)
	st2 := op.Offset(image.Pt(int(cx)-d/2, int(cy)-d/2)).Push(gtx.Ops)
	circle(gtx, d, bg)
	in := d / 2
	off := (d - in) / 2
	st3 := op.Offset(image.Pt(off, off)).Push(gtx.Ops)
	a.icon(gtx, icon, unit.Dp(float32(in)/gtx.Metric.PxPerDp), fg)
	st3.Pop()
	st2.Pop()
	return D{Size: size}
}

// haloDisc draws a translucent disc with a thin brighter rim.
func haloDisc(gtx C, cx, cy, r float32, fill, rim color.NRGBA) {
	min := image.Pt(int(cx-r), int(cy-r))
	max := image.Pt(int(cx+r), int(cy+r))
	e := clip.Ellipse{Min: min, Max: max}
	paint.FillShape(gtx.Ops, fill, e.Op(gtx.Ops))
	w := float32(gtx.Dp(1.5))
	paint.FillShape(gtx.Ops, rim, clip.Stroke{Path: e.Path(gtx.Ops), Width: w}.Op())
}
