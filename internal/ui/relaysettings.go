package ui

import (
	"strings"

	"gioui.org/layout"
	"gioui.org/widget"

	"squadvoice/internal/config"
	"squadvoice/internal/engine"
	"squadvoice/internal/server"
)

// Settings, Hosting: the saved relays, moving the room to a relay, and the
// router port.

// relaysGroup lists the saved relays with Rename and Remove, and Add a relay.
func (a *App) relaysGroup(relays []engine.RelayView) pageItem {
	var rows []setRow
	for i, r := range relays {
		r := r
		key := []string(nil)
		if i == 0 {
			key = []string{"host.relays"}
		}
		rows = append(rows, setRow{keys: key, w: func(gtx C) D { return a.relayRowView(gtx, r, a.relayRow(r.ID)) }})
	}
	if len(relays) == 0 {
		rows = append(rows, setRow{keys: []string{"host.relays"}, w: func(gtx C) D {
			return a.sub(gtx, "No relay yet. A relay keeps your room open for remembered friends while you are away.")
		}})
	}
	rows = append(rows, setRow{click: &a.rl.addBtn, bare: true, w: func(gtx C) D {
		return layout.Inset{Left: rowPadX, Right: rowPadX, Top: rowPadY, Bottom: rowPadY}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.icon(gtx, icAdd, 20, colAccent) }),
				layout.Rigid(spx(10).Layout),
				layout.Flexed(1, func(gtx C) D { return a.label(gtx, "Add a relay", 14, colText, oneLine) }),
				layout.Rigid(func(gtx C) D { return a.icon(gtx, icChevronRight, 20, colDim) }),
			)
		})
	}})
	return a.groupNote("Private relays", "Removing a relay here removes it from this app, with what the app keeps about its further rooms. It does not erase anything on the server; use reset-owner there for that.", nil, rows...)
}

// relayRowView is one relay: its name and state, Rename and Remove, or the
// rename field, or the question before removing it. The relay sheet of the home
// screen draws the latter two with its own widgets.
func (a *App) relayRowView(gtx C, r engine.RelayView, ui *relayRowUI) D {
	switch ui.mode {
	case relayRowRenaming:
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return a.field(gtx, &ui.edit, "Name") }),
			layout.Rigid(sp(8).Layout),
			layout.Rigid(func(gtx C) D {
				return layout.Flex{}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.button(gtx, &ui.save, "Save", btnPrimary, 36) }),
					layout.Rigid(spx(8).Layout),
					layout.Rigid(func(gtx C) D { return a.button(gtx, &ui.cancel, "Cancel", btnGhost, 36) }),
				)
			}),
		)
	case relayRowConfirming:
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return a.label(gtx, "Remove "+ltr(r.Label)+"?", 14, colText, bold) }),
			layout.Rigid(sp(4).Layout),
			layout.Rigid(func(gtx C) D {
				return a.sub(gtx, a.forgetText(r.ID))
			}),
			layout.Rigid(sp(8).Layout),
			layout.Rigid(func(gtx C) D {
				return layout.Flex{}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.button(gtx, &ui.confirm, "Remove", btnDeny, 36) }),
					layout.Rigid(spx(8).Layout),
					layout.Rigid(func(gtx C) D { return a.button(gtx, &ui.keep, "Keep it", btnGhost, 36) }),
				)
			}),
		)
	}
	state := "Saved"
	if r.Hosting {
		state = "Hosting now"
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Flexed(1, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.label(gtx, ltr(r.Label), 14, colText, bold, oneLine) }),
				layout.Rigid(func(gtx C) D { return a.sub(gtx, state) }),
			)
		}),
		layout.Rigid(func(gtx C) D { return a.button(gtx, &ui.rename, "Rename", btnGhost, 34) }),
		layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &ui.remove, -1, "Remove", btnGhost, 34, !r.Hosting) }),
	)
}

// forgetText is what removing the relay loses.
func (a *App) forgetText(id string) string {
	var names []string
	for _, v := range a.roomsOf(id) {
		if !v.First && v.Sync != engine.RoomNotHere {
			names = append(names, roomLabel(v))
		}
	}
	txt := "The app forgets this relay. The server keeps its owner until you run reset-owner on it."
	if len(names) > 0 {
		txt += " The app also deletes what it keeps about these rooms, and cannot bring it back: " + strings.Join(names, ", ") + "."
	}
	return txt
}

// moveGroup moves the room hosted on this PC to a relay: the members learn the
// new place by themselves (AnnounceRelayMove).
func (a *App) moveGroup(relays []engine.RelayView) pageItem {
	var rows []setRow
	active := ""
	for i, r := range relays {
		r := r
		key := []string(nil)
		if i == 0 {
			key = []string{"host.move"}
		}
		if r.Announcing {
			active = r.Label
		}
		ui := a.relayRow(r.ID)
		rows = append(rows, setRow{keys: key, w: func(gtx C) D {
			state, col := "Not moving", colSub
			if r.Announcing {
				state, col = "Active: friends are told to come here", colGood
			}
			btn := func(gtx C) D { return a.button(gtx, &ui.move, "Move here", btnSecondary, 34) }
			if r.Announcing {
				btn = func(gtx C) D { return a.button(gtx, &ui.stop, "Stop", btnDeny, 34) }
			}
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Flexed(1, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return a.label(gtx, ltr(r.Label), 14, colText, bold, oneLine) }),
						layout.Rigid(func(gtx C) D { return a.label(gtx, state, 12.5, col) }),
					)
				}),
				layout.Rigid(spx(8).Layout),
				layout.Rigid(btn),
			)
		}})
	}
	if len(relays) == 0 {
		rows = append(rows, setRow{keys: []string{"host.move"}, w: func(gtx C) D {
			return a.sub(gtx, "Add a relay first. Then you can move your room to it.")
		}})
	}
	note := "Friends who are connected now, or who connect to this PC later, learn the new place by themselves. After that, host on the relay."
	if active != "" {
		note = "Active. " + note
	}
	return a.groupNote("Move my room to a relay", note, nil, rows...)
}

// portStatusLine is the sentence about the router port, for Settings and the
// host panel.
func portStatusLine(n server.NetworkStatus, port int, s config.Settings) (string, colorNRGBA) {
	switch n.PortMap {
	case server.PortMapMapped:
		if n.PortMapWarn {
			return "The router has not confirmed the open port lately. Trying again.", colWarn
		}
		return "Your router opened UDP port " + strconvI(int(n.PortMapAddr.Port())) + " for this PC (" + string(n.PortMapMethod) + ").", colGood
	case server.PortMapFailed:
		return "Could not open a port: " + n.PortMapError + " Forward UDP port " + strconvI(port) + " to this PC on your router, host on a private relay, or use a VPN such as Tailscale.", colWarn
	case server.PortMapSearching:
		return "Asking your router to open UDP port " + strconvI(port) + "…", colSub
	case server.PortMapLost:
		return "The router forgot the open port. Looking for it again.", colWarn
	case server.PortMapNotAsked:
		return "SquadVoice has not asked your router to open a port. Friends outside your network need UDP port " + strconvI(port) + " forwarded.", colWarn
	}
	return "Opening a port on the router is off. Friends outside your network need UDP port " + strconvI(port) + " forwarded.", colWarn
}

// portGroup is the router port: the permission, the random port and what the
// router said.
func (a *App) portGroup(snap engine.Snapshot, s config.Settings) pageItem {
	st := &a.rl
	desc := "Asks your router to open the UDP port while you host. It is closed again when you stop."
	switch {
	case snap.Host != nil && snap.Host.Mode == engine.HostLocal:
		desc, _ = portStatusLine(snap.Host.Network, s.Port, s)
	case s.PortMapping == "":
		desc = "Not asked yet. You are asked when you first host on this PC."
	}
	return a.groupNote("Router port", "Applies to rooms on this PC. A room on a relay needs no port.", nil,
		setRow{keys: []string{"host.map"}, w: a.toggleLine("Open a port on the router", desc, &st.mapOn, true)},
		setRow{keys: []string{"host.random"}, w: a.toggleLine("Use a random port", "Picks one port from 20000 to 59999 and keeps it. Off goes back to 7788. Applies the next time you host.", &st.randPort, true)},
	)
}

// relayRowInput handles Rename and Remove of one relay: Settings and the relay
// sheet share it.
func (a *App) relayRowInput(gtx C, r engine.RelayView, ui *relayRowUI) {
	if ui.rename.Clicked(gtx) {
		ui.mode = relayRowRenaming
		ui.edit.SetText(r.Label)
	}
	if ui.remove.Clicked(gtx) && !r.Hosting {
		ui.mode = relayRowConfirming
	}
	if ui.cancel.Clicked(gtx) || ui.keep.Clicked(gtx) {
		ui.mode = relayRowNormal
	}
	submit := false
	for {
		ev, ok := ui.edit.Update(gtx)
		if !ok {
			break
		}
		if _, sub := ev.(widget.SubmitEvent); sub {
			submit = true
		}
	}
	if (ui.save.Clicked(gtx) || submit) && ui.mode == relayRowRenaming {
		label := strings.TrimSpace(ui.edit.Text())
		ui.mode = relayRowNormal
		if label != "" {
			a.bg(func() error {
				err := a.be.SetRelayLabel(r.ID, label)
				a.refreshData()
				return err
			})
		}
	}
	if ui.confirm.Clicked(gtx) && ui.mode == relayRowConfirming {
		ui.mode = relayRowNormal
		a.bg(func() error {
			err := a.be.ForgetRelay(r.ID)
			a.refreshData()
			return err
		})
	}
}

// syncRelaySettings handles the widgets of the relay groups of Hosting.
func (a *App) syncRelaySettings(gtx C, s config.Settings, relays []engine.RelayView) {
	st := &a.rl
	if st.mapOn.Update(gtx) {
		v := config.PortMappingOff
		if st.mapOn.Value {
			v = config.PortMappingOn
		}
		a.cfg.Update(func(c *config.Settings) { c.PortMapping = v })
		// Takes effect at once, also while hosting.
		go st.mapSend.set(v, func(v string) error { a.be.SetPortMapping(v); return nil })()
	} else {
		st.mapOn.Value = s.PortMapping == config.PortMappingOn
	}
	if st.randPort.Update(gtx) {
		a.cfg.SetRandomPort(st.randPort.Value)
	} else {
		st.randPort.Value = s.RandomPort
	}
	if st.addBtn.Clicked(gtx) {
		a.openAddRelay()
	}
	for _, r := range relays {
		r := r
		ui := a.relayRow(r.ID)
		a.relayRowInput(gtx, r, ui)
		if ui.move.Clicked(gtx) {
			a.bg(func() error { return a.be.AnnounceRelayMove(r.ID) })
		}
		if ui.stop.Clicked(gtx) {
			a.bg(func() error { return a.be.StopRelayMove(r.ID) })
		}
	}
	// A port chosen at random is shown, not typed; the editor follows the
	// stored port when it is not being edited.
	if p := &a.settings.port; !gtx.Focused(p) && p.Text() != s.PortString() {
		p.SetText(s.PortString())
	}
}
