package ui

import (
	"net/netip"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/config"
	"squadvoice/internal/engine"
	"squadvoice/internal/server"
)

// The screens of relay mode and the router port. Every name, address and
// number here is made up.

const longRelayName = "The relay of the Friday evening squad"

func fakeRelays() []engine.RelayView {
	return []engine.RelayView{
		{ID: "r1", Label: "Home relay", Claimed: time.Now().Add(-48 * time.Hour)},
		{ID: "r2", Label: longRelayName, Claimed: time.Now().Add(-5 * 24 * time.Hour)},
	}
}

// relayApp is an app on the home screen with saved relays.
func relayApp(relays []engine.RelayView, set func(*config.Settings)) *App {
	fb := &fakeBackend{}
	fb.relays = relays
	fb.rooms = []client.Room{
		{HostKey: [32]byte{1}, Label: "Mehdi's room", LastJoined: time.Now().Add(-3 * time.Hour)},
		{HostKey: [32]byte{2}, Label: "Friday squad", LastJoined: time.Now().Add(-5 * 24 * time.Hour), Relay: true},
	}
	a := newShotApp(fb)
	if set != nil {
		a.cfg.Update(set)
	}
	return a
}

// relayHostSnap is the host panel snapshot of a room on a relay.
func relayHostSnap(connected bool, errText string) engine.Snapshot {
	sn := docRoom(true)
	sn.Host = docHostView()
	sn.Host.Pending = nil
	sn.Host.Members[0].CanJoinWithoutOwner = true
	sn.HostMode, sn.RelayRoom = engine.HostRelay, true
	sn.Host.Mode = engine.HostRelay
	sn.Host.Relay = &engine.RelayStatusView{ID: "r1", Label: "Home relay", Connected: connected, Members: 5, MaxMembers: 16,
		Waiting: 1, EgressKbps: 412, IngressKbps: 96, Version: "v2.0.0", Uptime: 51*time.Hour + 12*time.Minute, Err: errText}
	sn.Host.Network = server.NetworkStatus{}
	return sn
}

func relayScenarios() []scenario {
	var out []scenario
	add := func(name string, w, h int, a *App) { out = append(out, scenario{name: name, w: w, h: h, app: a}) }

	// Home: two relays, and This PC remembered.
	add("70-home-two-relays", 420, 760, relayApp(fakeRelays(), func(s *config.Settings) { s.HostOn = "r1" }))
	add("70b-home-two-relays-narrow", 340, 760, relayApp(fakeRelays(), func(s *config.Settings) { s.HostOn = config.HostOnPC }))
	add("70c-home-friends-only", 420, 640, relayApp(nil, nil))
	add("70d-home-first-start", 420, 640, newShotApp(&fakeBackend{}))
	add("70e-home-first-start-narrow", 340, 640, newShotApp(&fakeBackend{}))

	// New room.
	newRoom := func(relays []engine.RelayView, where string, set func(*config.Settings)) *App {
		a := relayApp(relays, set)
		a.openNewRoom(where)
		return a
	}
	add("71-new-room-this-pc-first-time", 420, 640, newRoom(nil, "", nil))
	named := newRoom(fakeRelays(), "r1", nil)
	named.rl.flow.newRoom.name.SetText("Movie night")
	add("71b-new-room-relay", 420, 640, named)
	add("71c-new-room-this-pc-narrow", 340, 640, newRoom(fakeRelays(), config.HostOnPC, nil))
	busy := newRoom(fakeRelays(), "r2", nil)
	busy.rl.flow.newRoom.name.SetText("Movie night")
	busy.home.busy, busy.rl.flow.busyText = true, "Creating the room…"
	add("71d-new-room-busy-narrow", 340, 720, busy)
	starting := relayApp(fakeRelays(), func(s *config.Settings) { s.HostOn = "r1" })
	starting.home.busy, starting.rl.flow.busyText = true, "Starting the room…"
	add("71e-home-busy", 420, 640, starting)

	// The port question.
	ask := relayApp(nil, nil)
	ask.rl.flow.page, ask.rl.flow.pending = flowPortAsk, config.HostOnPC
	add("72-port-question", 420, 720, ask)
	add("72b-port-question-narrow", 340, 800, func() *App {
		a := relayApp(nil, nil)
		a.rl.flow.page, a.rl.flow.pending = flowPortAsk, config.HostOnPC
		return a
	}())

	// Add a relay.
	empty := relayApp(nil, nil)
	empty.rl.add.open = true
	add("73-add-relay-empty", 420, 700, empty)
	filled := relayApp(nil, nil)
	filled.rl.add.open = true
	filled.rl.add.addr.SetText("SQR1-EXAMPLEEXAMPLEEXAMPLEEXAMPLE")
	filled.rl.add.code.SetText("1234-5678")
	filled.rl.add.name.SetText("Home relay")
	add("73b-add-relay-filled", 420, 700, filled)
	bad := relayApp(nil, nil)
	bad.rl.add.open = true
	bad.rl.add.addr.SetText("SQR1-EXAMPLEEXAMPLEEXAMPLEEXAMPLE")
	bad.errMsg = engine.ErrRelayUnreachable.Error()
	add("73c-add-relay-error", 420, 760, bad)
	badNarrow := relayApp(nil, nil)
	badNarrow.rl.add.open = true
	badNarrow.errMsg = engine.ErrRelayUnreachable.Error()
	add("73d-add-relay-error-narrow", 340, 820, badNarrow)
	claiming := relayApp(nil, nil)
	claiming.rl.add.open = true
	claiming.rl.add.addr.SetText("SQR1-EXAMPLEEXAMPLEEXAMPLEEXAMPLE")
	claiming.home.busy = true // the code left the field when Claim was pressed
	add("73e-add-relay-claiming", 420, 700, claiming)

	// Settings, Hosting.
	hosting := func(relays []engine.RelayView, mod func(*engine.Snapshot), pre func(*App)) *App {
		a := settingsApp(pageHosting, func(s *engine.Snapshot) {
			*s = engine.Snapshot{}
			if mod != nil {
				mod(s)
			}
		}, func(a *App) {
			a.be.(*fakeBackend).relays = relays
			if pre != nil {
				pre(a)
			}
		})
		return a
	}
	rl := fakeRelays()
	rl[0].Hosting = true
	rl[1].Announcing = true
	add("74-settings-hosting-relays", 420, 1300, hosting(rl, nil, func(a *App) {
		a.cfg.Update(func(s *config.Settings) { s.PortMapping = config.PortMappingOn })
	}))
	add("74b-settings-hosting-no-relays", 420, 1000, hosting(nil, nil, nil))
	add("74c-settings-hosting-narrow", 340, 1500, hosting(rl, nil, func(a *App) {
		a.cfg.Update(func(s *config.Settings) { s.PortMapping = config.PortMappingOn })
	}))
	add("74d-settings-hosting-rename-remove", 420, 1300, hosting(fakeRelays(), nil, func(a *App) {
		a.relayRow("r1").mode = relayRowRenaming
		a.relayRow("r1").edit.SetText("Home relay")
		a.relayRow("r2").mode = relayRowConfirming
	}))
	add("74e-settings-hosting-random-port", 420, 1000, hosting(fakeRelays(), nil, func(a *App) {
		a.cfg.SetRandomPort(true)
		a.settings.port.SetText(a.cfg.Get().PortString()) // what the app does at start
	}))

	// The host panel on a relay.
	panel := func(sn engine.Snapshot) *App {
		a := newShotApp(&fakeBackend{snap: sn})
		a.room.hostOpen = true
		return a
	}
	add("75-host-relay-card", 420, 1350, panel(relayHostSnap(true, "")))
	add("75b-host-relay-card-trouble", 340, 1500, panel(relayHostSnap(false, "The relay did not answer the last update. Trying again.")))
	long := relayHostSnap(true, "")
	long.Host.Relay.Label = longRelayName
	add("75c-host-relay-long-name", 340, 1500, panel(long))

	// The host panel on this PC with a shared address provider (CGNAT), and a VPN.
	cg := docRoom(true)
	cg.HostMode = engine.HostLocal
	cg.Host = docHostView()
	cg.Host.Pending = nil
	cg.Host.Mode = engine.HostLocal
	cg.Host.Network = server.NetworkStatus{PortMap: server.PortMapMapped, PortMapMethod: "UPnP",
		PortMapAddr: netip.MustParseAddrPort("100.64.12.34:7788"), STUNAddr: netip.MustParseAddrPort("203.0.113.5:7788"),
		Listen: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:7788")}}
	add("76-host-cgnat", 420, 1350, panel(cg))
	vpn := cg
	hv := *cg.Host
	hv.Network.PortMapAddr = netip.MustParseAddrPort("198.51.100.20:7788")
	vpn.Host = &hv
	add("76b-host-vpn", 420, 1350, panel(vpn))
	ok := cg
	hv2 := *cg.Host
	hv2.Network.PortMapAddr = netip.MustParseAddrPort("203.0.113.5:7788")
	ok.Host = &hv2
	add("76c-host-port-open", 420, 1350, panel(ok))
	lost := cg
	hv3 := *cg.Host
	hv3.Network = server.NetworkStatus{PortMap: server.PortMapLost, PortMapMethod: "UPnP", Listen: hv3.Network.Listen}
	lost.Host = &hv3
	add("76d-host-port-lost", 420, 1350, panel(lost))

	// A guest in a relay room whose owner is away, and the owner's header.
	away := docRoom(false)
	away.RelayRoom, away.OwnerAway = true, true
	away.Users = away.Users[:4]
	add("77-owner-away", 420, 700, newShotApp(&fakeBackend{snap: away}))
	own := relayHostSnap(true, "")
	add("77b-owner-room-on-relay", 420, 700, newShotApp(&fakeBackend{snap: own}))
	return out
}

// relayDocImages are the pictures of the guide (docs/05): the scenario, the
// file name in docs/images and the height to cut the picture to.
var relayDocImages = []struct {
	scenario, file string
	crop           int
}{
	{"71b-new-room-relay", "host-choice", 560},
	{"72-port-question", "port-question", 430},
	{"73-add-relay-empty", "add-relay", 470},
	{"73c-add-relay-error", "add-relay-error", 570},
	{"74-settings-hosting-relays", "settings-hosting", 1020},
	{"75-host-relay-card", "host-relay", 970},
	{"76-host-cgnat", "host-cgnat", 970},
	{"77-owner-away", "owner-away", 340},
}

// docRelayShots renders those pictures into dir.
func docRelayShots(t *testing.T, dir string) {
	byName := map[string]scenario{}
	for _, sc := range relayScenarios() {
		byName[sc.name] = sc
	}
	for _, d := range relayDocImages {
		sc, ok := byName[d.scenario]
		if !ok {
			t.Fatalf("no scenario %s", d.scenario)
		}
		shotCrop(t, dir, d.file, sc.w, sc.h, d.crop, sc.layouter())
	}
}
