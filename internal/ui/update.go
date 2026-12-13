package ui

import (
	"image"
	"strings"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/widget"

	"squadvoice/internal/engine"
	"squadvoice/internal/update"
)

// UpdateControl is what the UI needs from the updater and the app. Nothing is
// ever installed without the user pressing a button that calls InstallNow or
// InstallAfterLeave.
type UpdateControl interface {
	Status() update.Status
	CheckNow()
	SetAuto(on bool)
	// InstallNow restarts into the new version; in a room the call is carried
	// over (docs/10-updates.md).
	InstallNow()
	// InstallAfterLeave installs when the user leaves the room (or quits).
	InstallAfterLeave()
	AfterLeave() bool
	// OpenPage opens the release page in the browser.
	OpenPage(url string)
}

type updateUI struct {
	homeRestart, homeOpen widget.Clickable
	roomNow, roomLater    widget.Clickable
	cardNow, cardLater    widget.Clickable
	cardCheck, cardOpen   widget.Clickable
}

// updateStatus is the updater's status, or the zero value without an updater.
func (a *App) updateStatus() update.Status {
	if a.upd == nil {
		return update.Status{State: update.StateDisabled}
	}
	return a.upd.Status()
}

// updateReady: a verified update is waiting for the user.
func (a *App) updateReady() bool { return a.upd != nil && a.upd.Status().State == update.StateReady }

// withUpdateDot draws w and, when on, a small amber dot at its top right.
func (a *App) withUpdateDot(gtx C, size int, on bool, w W) D {
	m := op.Record(gtx.Ops)
	d := w(gtx)
	call := m.Stop()
	call.Add(gtx.Ops)
	if on {
		dot, ring := gtx.Dp(9), gtx.Dp(2)
		x, y := d.Size.X-dot-gtx.Dp(7), gtx.Dp(7)
		st := op.Offset(image.Pt(x-ring, y-ring)).Push(gtx.Ops)
		circle(gtx, dot+2*ring, colBg)
		st.Pop()
		st = op.Offset(image.Pt(x, y)).Push(gtx.Ops)
		circle(gtx, dot, colWarn)
		st.Pop()
	}
	return d
}

// homeUpdateBanner is the banner on the home screen: "SquadVoice 1.4.0 is
// ready" with a restart button, or a download hint when the update cannot be
// installed in place.
func (a *App) homeUpdateBanner(gtx C, snap engine.Snapshot) W {
	if a.upd == nil {
		return nil
	}
	st := a.upd.Status()
	u := &a.updUI
	switch st.State {
	case update.StateReady:
		if u.homeRestart.Clicked(gtx) {
			go a.upd.InstallNow()
		}
		return func(gtx C) D {
			return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D {
				return outlined(gtx, mix(colPanel, colAccent, 0.14), mix(colPanel, colAccent, 0.5), 10, 10, func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return a.icon(gtx, icInfo, 20, colAccent) }),
						layout.Rigid(spx(10).Layout),
						layout.Flexed(1, func(gtx C) D {
							return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
								layout.Rigid(func(gtx C) D { return a.label(gtx, "SquadVoice "+st.Version+" is ready", 13.5, colText, bold) }),
								layout.Rigid(func(gtx C) D { return a.sub(gtx, homeReadyHint(st)) }),
							)
						}),
						layout.Rigid(spx(8).Layout),
						layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &u.homeRestart, -1, "Restart to update", btnPrimary, 34, true) }),
					)
				})
			})
		}
	case update.StateManual:
		if u.homeOpen.Clicked(gtx) && st.ReleaseURL != "" {
			go a.upd.OpenPage(st.ReleaseURL)
		}
		return func(gtx C) D {
			return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D {
				return outlined(gtx, mix(colPanel, colAccent, 0.14), mix(colPanel, colAccent, 0.5), 10, 10, func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return a.icon(gtx, icInfo, 20, colAccent) }),
						layout.Rigid(spx(10).Layout),
						layout.Flexed(1, func(gtx C) D {
							return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
								layout.Rigid(func(gtx C) D { return a.label(gtx, "SquadVoice "+st.Version+" is available", 13.5, colText, bold) }),
								layout.Rigid(func(gtx C) D {
									return a.sub(gtx, "It cannot be installed from here. Download it from the release page.")
								}),
							)
						}),
						layout.Rigid(spx(8).Layout),
						layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &u.homeOpen, -1, "Open page", btnSecondary, 34, true) }),
					)
				})
			})
		}
	}
	return nil
}

// roomUpdateNotice is the one line in the room: "Update ready" with Update now
// and After I leave.
func (a *App) roomUpdateNotice(snap engine.Snapshot) W {
	if a.upd == nil {
		return nil
	}
	st := a.upd.Status()
	if st.State != update.StateReady {
		return nil
	}
	u := &a.updUI
	later := a.upd.AfterLeave()
	return func(gtx C) D {
		if u.roomNow.Clicked(gtx) {
			go a.upd.InstallNow()
		}
		if u.roomLater.Clicked(gtx) {
			a.upd.InstallAfterLeave()
		}
		msg := "Update ready"
		switch {
		case later:
			msg = "Updates when you leave"
		}
		buttons := func(gtx C) D {
			kids := []layout.FlexChild{layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &u.roomNow, -1, "Update now", btnPrimary, 32, true) })}
			if !later {
				kids = append(kids, layout.Rigid(spx(6).Layout),
					layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &u.roomLater, -1, "After I leave", btnSecondary, 32, true) }))
			}
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, kids...)
		}
		return layout.Inset{Bottom: 8}.Layout(gtx, func(gtx C) D {
			return outlined(gtx, mix(colPanel, colAccent, 0.12), mix(colPanel, colAccent, 0.42), 10, 0, func(gtx C) D {
				return layout.Inset{Left: 11, Right: 8, Top: 9, Bottom: 8}.Layout(gtx, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
								layout.Rigid(func(gtx C) D { return a.icon(gtx, icInfo, 18, colAccent) }),
								layout.Rigid(spx(9).Layout),
								layout.Flexed(1, func(gtx C) D { return a.label(gtx, msg, 12.5, colText) }),
							)
						}),
						layout.Rigid(sp(8).Layout),
						layout.Rigid(buttons),
					)
				})
			})
		})
	}
}

// updatesCard is the Updates card of Settings > General.
func (a *App) updatesCard(snap engine.Snapshot) W {
	return func(gtx C) D {
		u, st := &a.updUI, a.upd.Status()
		busy := st.State == update.StateChecking || st.State == update.StateDownloading
		if u.cardCheck.Clicked(gtx) && !busy && st.State != update.StateDisabled {
			go a.upd.CheckNow()
		}
		if u.cardNow.Clicked(gtx) {
			go a.upd.InstallNow()
		}
		if u.cardLater.Clicked(gtx) {
			a.upd.InstallAfterLeave()
		}
		if u.cardOpen.Clicked(gtx) && st.ReleaseURL != "" {
			go a.upd.OpenPage(st.ReleaseURL)
		}
		inRoom := snap.Phase == engine.PhaseConnected || snap.Phase == engine.PhaseReconnecting
		kids := []layout.FlexChild{
			layout.Rigid(func(gtx C) D { return a.sub(gtx, "Current version: "+a.version) }),
			layout.Rigid(sp(8).Layout),
			layout.Rigid(a.toggleRowIf("Check for updates automatically", "A few times a day. Nothing is installed without your OK.", &a.settings.updAuto, st.State != update.StateDisabled)),
			layout.Rigid(sp(10).Layout),
			layout.Rigid(func(gtx C) D { return a.label(gtx, updateStatusText(st), 13, updateStatusColor(st)) }),
			layout.Rigid(func(gtx C) D {
				if st.InstallError == "" {
					return D{}
				}
				return layout.Inset{Top: 6}.Layout(gtx, func(gtx C) D { return a.label(gtx, st.InstallError, 13, colBad) })
			}),
			layout.Rigid(sp(10).Layout),
			layout.Rigid(func(gtx C) D {
				var row []layout.FlexChild
				row = append(row, layout.Rigid(func(gtx C) D {
					return a.buttonIcon(gtx, &u.cardCheck, -1, "Check now", btnSecondary, 38, !busy && st.State != update.StateDisabled)
				}))
				switch {
				case st.State == update.StateReady && inRoom:
					row = append(row, layout.Rigid(spx(8).Layout),
						layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &u.cardNow, -1, "Update now", btnPrimary, 38, true) }))
					if !a.upd.AfterLeave() {
						row = append(row, layout.Rigid(spx(8).Layout),
							layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &u.cardLater, -1, "After I leave", btnSecondary, 38, true) }))
					}
				case st.State == update.StateReady:
					row = append(row, layout.Rigid(spx(8).Layout),
						layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &u.cardNow, -1, "Restart to update", btnPrimary, 38, true) }))
				case st.State == update.StateManual:
					row = append(row, layout.Rigid(spx(8).Layout),
						layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &u.cardOpen, -1, "Open page", btnPrimary, 38, true) }))
				}
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx, row...)
			}),
			layout.Rigid(sp(10).Layout),
			layout.Rigid(func(gtx C) D {
				return a.sub(gtx, "Only github.com is contacted, with an ordinary web request. Every update is checked against a signature built into this app before it is used.")
			}),
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	}
}

func updateStatusText(st update.Status) string {
	switch st.State {
	case update.StateDisabled:
		return st.DisabledReason
	case update.StateChecking:
		return "Checking for updates…"
	case update.StateDownloading:
		return "Downloading and checking version " + st.Version + "…"
	case update.StateReady:
		return "Version " + st.Version + " is ready to install."
	}
	var parts []string
	if st.LastResult != "" {
		parts = append(parts, st.LastResult)
	} else {
		parts = append(parts, "No check yet.")
	}
	if !st.LastCheck.IsZero() {
		parts = append(parts, "Last check: "+ago(st.LastCheck)+".")
	}
	return strings.Join(parts, " ")
}

func updateStatusColor(st update.Status) colorNRGBA {
	switch st.State {
	case update.StateError:
		return colWarn
	case update.StateReady:
		return colGood
	case update.StateDisabled:
		return colSub
	}
	return colText
}

var _ = time.Second

func homeReadyHint(st update.Status) string {
	if st.InstallError != "" {
		return st.InstallError
	}
	return "It restarts the app. Your settings stay."
}
