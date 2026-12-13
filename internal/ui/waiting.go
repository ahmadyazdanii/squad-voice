package ui

import (
	"gioui.org/layout"
	"gioui.org/widget"

	"squadvoice/internal/engine"
)

type waitingState struct{ cancel widget.Clickable }

func (a *App) layoutWaiting(gtx C, snap engine.Snapshot) D {
	w := &a.room.wait
	if w.cancel.Clicked(gtx) {
		go func() { a.be.Leave(); a.invalidate() }()
	}
	return layout.Inset{Left: pagePad + 6, Right: pagePad + 6, Top: 24, Bottom: 24}.Layout(gtx, func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical, Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, func(gtx C) D {
				return layout.Center.Layout(gtx, func(gtx C) D {
					if snap.Phase == engine.PhaseConnecting || snap.SafetyCode == "" {
						return layout.Flex{Axis: layout.Vertical, Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(func(gtx C) D { return a.label(gtx, connectingTitle(snap), 22, colText, bold, center) }),
							layout.Rigid(sp(8).Layout),
							layout.Rigid(func(gtx C) D {
								return a.label(gtx, connectingText(snap), 13.5, colSub, center)
							}),
						)
					}
					return layout.Flex{Axis: layout.Vertical, Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return a.label(gtx, "Waiting for the host", 22, colText, bold, center) }),
						layout.Rigid(sp(6).Layout),
						layout.Rigid(func(gtx C) D {
							return a.label(gtx, "You hear nothing, and nobody hears you, until the host lets you in.", 13.5, colSub, center)
						}),
						layout.Rigid(sp(26).Layout),
						layout.Rigid(func(gtx C) D { return a.sub(gtx, "Your safety code") }),
						layout.Rigid(sp(8).Layout),
						layout.Rigid(func(gtx C) D {
							return outlined(gtx, colPanel, colAccent, 16, 18, func(gtx C) D {
								return a.label(gtx, snap.SafetyCode, 44, colText, bold, center, oneLine)
							})
						}),
						layout.Rigid(sp(18).Layout),
						layout.Rigid(func(gtx C) D {
							return a.label(gtx, "Compare this code with the host over another channel, such as a call or a message. If the codes differ, tell the host to deny you.", 14, colText, center)
						}),
					)
				})
			}),
			layout.Rigid(func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return a.button(gtx, &w.cancel, "Cancel", btnSecondary, 46)
			}),
		)
	})
}

// connectingTitle is "Connecting...", or the update message while this app
// comes back after restarting for an update.
func connectingTitle(snap engine.Snapshot) string {
	if snap.Resuming != "" {
		return snap.Resuming
	}
	return "Connecting…"
}

func connectingText(snap engine.Snapshot) string {
	if snap.Resuming != "" {
		return "SquadVoice was updated. You are being put back in your room."
	}
	return "Reaching the host. This takes a few seconds."
}
