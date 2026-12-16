package ui

import (
	"fmt"
	"time"

	"gioui.org/layout"

	"squadvoice/internal/engine"
)

// relayCard is the Network card of a room hosted on a relay: how the relay is
// doing. It shows no address.
func (a *App) relayCard(gtx C, rs *engine.RelayStatusView) D {
	if rs == nil {
		return a.sub(gtx, "Connecting to the relay…")
	}
	state, col := "Connected", colGood
	if !rs.Connected {
		state, col = "Not connected", colBad
	}
	people := strconvI(rs.Members)
	if rs.MaxMembers > 0 {
		people += " of " + strconvI(rs.MaxMembers)
	}
	if rs.Waiting > 0 {
		people += " · " + strconvI(rs.Waiting) + " waiting"
	}
	rate := fmt.Sprintf("%d kbit/s out · %d kbit/s in", rs.EgressKbps, rs.IngressKbps)
	line := func(name, val string) layout.FlexChild {
		return layout.Rigid(func(gtx C) D {
			return layout.Inset{Top: 6}.Layout(gtx, func(gtx C) D {
				return layout.Flex{}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.label(gtx, name, 13.5, colSub, oneLine) }),
					layout.Rigid(spx(10).Layout),
					layout.Flexed(1, func(gtx C) D { return a.label(gtx, val, 13.5, colText, endAlign, oneLine) }),
				)
			})
		})
	}
	kids := []layout.FlexChild{
		layout.Rigid(func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return dot(gtx, 9, col) }),
				layout.Rigid(spx(10).Layout),
				layout.Flexed(1, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return a.label(gtx, ltr(rs.Label), 14, colText, bold, oneLine) }),
						layout.Rigid(func(gtx C) D { return a.label(gtx, state, 12.5, col, oneLine) }),
					)
				}),
			)
		}),
		line("People", people),
		line("Data rate now", rate),
	}
	if rs.Version != "" {
		kids = append(kids, line("Relay version", rs.Version))
	}
	if rs.Uptime > 0 {
		kids = append(kids, line("Relay uptime", uptimeText(rs.Uptime)))
	}
	if rs.Err != "" {
		kids = append(kids, layout.Rigid(func(gtx C) D {
			return layout.Inset{Top: 10}.Layout(gtx, func(gtx C) D { return a.banner(gtx, icWarning, colWarn, rs.Err) })
		}))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

// uptimeText is a duration in its two biggest units: "3 d 4 h", "2 h 5 min".
func uptimeText(d time.Duration) string {
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%d d %d h", int(d.Hours())/24, int(d.Hours())%24)
	case d >= time.Hour:
		return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
	case d >= time.Minute:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	return "under a minute"
}
