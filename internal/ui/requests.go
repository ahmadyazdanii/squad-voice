package ui

import (
	"gioui.org/layout"
	"gioui.org/widget"

	"squadvoice/internal/engine"
)

// The top of the room list: notices (connection, audio, end reasons) and, for
// the host, the join requests.

type reqRow struct{ once, remember, deny widget.Clickable }

// roomNotices are the compact messages at the top of the list.
func (a *App) roomNotices(snap engine.Snapshot) []W {
	var items []W
	add := func(ic iconID, col colorNRGBA, msg string) {
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: 8}.Layout(gtx, func(gtx C) D { return a.notice(gtx, ic, col, msg, nil) })
		})
	}
	if snap.Phase == engine.PhaseReconnecting && !snap.HostUpdating {
		add(icWarning, colWarn, "Connection lost. Reconnecting…")
	}
	if snap.AudioError != "" {
		add(icWarning, colBad, snap.AudioError)
	}
	if snap.Self.ServerMuted {
		add(icBlock, colWarn, "The host has muted you.")
	}
	if snap.OwnerAway {
		add(icInfo, colSub, "This room is open without its owner. New people can join only when they are back.")
	}
	if snap.HostUpdating {
		add(icInfo, colWarn, "Host is updating — reconnecting…")
	}
	if w := a.roomUpdateNotice(snap); w != nil {
		items = append(items, w)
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

// requestCards is the card of the person who waits to be let in (the first
// one; the others queue behind it). Allow remembers the device, Allow once
// lets the person in until they leave: after a Leave (or more than two minutes
// of absence) they need a new invite, and a new approval.
func (a *App) requestCards(gtx C, snap engine.Snapshot) []W {
	var items []W
	for _, p := range snap.Host.Pending {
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
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D {
				return a.requestCard(gtx, p.Name, p.SafetyCode, p.Fingerprint, p.DuplicateName, more, row)
			})
		})
		break // one card at a time keeps the screen readable
	}
	return items
}

// requestCard is the amber card of one join request.
func (a *App) requestCard(gtx C, name, code, fingerprint string, dup bool, more int, row *reqRow) D {
	amber := mix(colPanel, colWarn, 0.10)
	return outlined(gtx, amber, mix(colPanel, colWarn, 0.55), 14, 14, func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.avatarOn(gtx, name, 38, false, amber) }),
					layout.Rigid(spx(12).Layout),
					layout.Flexed(1, func(gtx C) D {
						return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
							layout.Rigid(func(gtx C) D { return a.label(gtx, ltr(name)+" wants to join", 15, colText, bold, oneLine) }),
							layout.Rigid(func(gtx C) D {
								return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
									layout.Rigid(func(gtx C) D { return a.label(gtx, "Safety code", 12, colSub, oneLine) }),
									layout.Rigid(spx(8).Layout),
									layout.Rigid(func(gtx C) D { return a.label(gtx, code, 15, colWarn, bold, mono, oneLine) }),
								)
							}),
						)
					}),
				)
			}),
			layout.Rigid(func(gtx C) D {
				if !dup {
					return D{}
				}
				return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
					return layout.Flex{}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return a.icon(gtx, icWarning, 16, colWarn) }),
						layout.Rigid(spx(6).Layout),
						layout.Flexed(1, func(gtx C) D { return a.label(gtx, "Someone here already has this name.", 12.5, colWarn) }),
					)
				})
			}),
			layout.Rigid(func(gtx C) D {
				return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
					return a.label(gtx, "Ask them to read their code over a call or message. If it differs, deny.", 12, colSub)
				})
			}),
			layout.Rigid(func(gtx C) D {
				if fingerprint == "" {
					return D{}
				}
				return layout.Inset{Top: 3}.Layout(gtx, func(gtx C) D {
					return a.label(gtx, "Device fingerprint "+fingerprint, 11, colDim, oneLine)
				})
			}),
			layout.Rigid(sp(12).Layout),
			layout.Rigid(func(gtx C) D {
				return layout.Flex{}.Layout(gtx,
					layout.Flexed(1, func(gtx C) D { return a.compactButton(gtx, &row.remember, "Allow", btnGood) }),
					layout.Rigid(spx(6).Layout),
					layout.Flexed(1, func(gtx C) D { return a.compactButton(gtx, &row.once, "Allow once", btnSecondary) }),
					layout.Rigid(spx(6).Layout),
					layout.Flexed(1, func(gtx C) D { return a.compactButton(gtx, &row.deny, "Deny", btnDeny) }),
				)
			}),
			layout.Rigid(func(gtx C) D {
				if more == 0 {
					return D{}
				}
				return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D { return a.label(gtx, "+"+strconvI(more)+" more waiting", 12, colSub) })
			}),
		)
	})
}
