package ui

import (
	"time"

	"squadvoice/internal/engine"
	"squadvoice/internal/update"
)

// updateScenarios are the pictures of the update screens.
func updateScenarios() []scenario {
	var out []scenario
	add := func(name string, w, h int, a *App) { out = append(out, scenario{name: name, w: w, h: h, app: a}) }
	ready := readyStatus()

	h := newShotApp(&fakeBackend{})
	withUpdate(h, ready)
	add("a1-update-home-ready", 420, 640, h)

	hm := newShotApp(&fakeBackend{})
	withUpdate(hm, update.Status{State: update.StateManual, Version: "1.4.0", ReleaseURL: update.ReleasePageURL("v1.4.0")})
	add("a1b-update-home-manual", 420, 640, hm)

	hf := newShotApp(&fakeBackend{})
	withUpdate(hf, update.Status{State: update.StateReady, Version: "1.4.0", InstallError: "The new version did not start, so nothing was changed."})
	add("a1c-update-home-failed", 340, 560, hf)

	r := roomApp(calmRoom())
	withUpdate(r, ready)
	add("a2-update-room-notice", 420, 640, r)

	rl := roomApp(calmRoom())
	f := withUpdate(rl, ready)
	f.later = true
	add("a2b-update-room-after-leave", 420, 640, rl)

	hs := busyRoom(true)
	hr := roomApp(hs)
	withUpdate(hr, ready)
	add("a2c-update-room-host-narrow", 340, 560, hr)

	hu := calmRoom()
	hu.Phase, hu.HostUpdating = engine.PhaseReconnecting, true
	hua := roomApp(hu)
	add("a2d-room-host-updating", 420, 640, hua)

	rs := newShotApp(&fakeBackend{snap: engine.Snapshot{Phase: engine.PhaseConnecting, Resuming: "Updating… rejoining"}})
	add("a2e-resuming-rejoin", 340, 480, rs)

	st := settingsApp(pageGeneral, nil, nil)
	withUpdate(st, update.Status{State: update.StateIdle, Auto: true, LastResult: "You have the latest version.", LastCheck: time.Now().Add(-12 * time.Minute)})
	add("a3-settings-updates-idle", 420, 760, st)

	sr := settingsApp(pageGeneral, nil, nil)
	withUpdate(sr, ready)
	add("a3b-settings-updates-ready-room", 420, 760, sr)

	so := settingsApp(pageGeneral, func(s *engine.Snapshot) { *s = engine.Snapshot{} }, nil)
	withUpdate(so, ready)
	add("a3c-settings-updates-ready-no-room", 420, 760, so)

	sd := settingsApp(pageGeneral, func(s *engine.Snapshot) { *s = engine.Snapshot{} }, nil)
	withUpdate(sd, update.Status{State: update.StateDisabled, DisabledReason: "This build has no update key, so updates are turned off."})
	add("a3d-settings-updates-disabled-narrow", 340, 760, sd)

	se := settingsApp(pageGeneral, func(s *engine.Snapshot) { *s = engine.Snapshot{} }, nil)
	withUpdate(se, update.Status{State: update.StateError, Auto: true, LastResult: "Could not check for updates: GitHub answered HTTP 403.", LastCheck: time.Now()})
	add("a3e-settings-updates-error", 420, 760, se)
	return out
}
