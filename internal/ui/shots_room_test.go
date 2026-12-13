package ui

import (
	"fmt"
	"time"

	"gioui.org/layout"

	"squadvoice/internal/engine"
	"squadvoice/internal/server"
)

// calmRoom is a guest room where nobody speaks.
func calmRoom() engine.Snapshot {
	sn := shareRoom(false)
	for i := range sn.Users {
		sn.Users[i].Speaking = false
		sn.Users[i].Muted, sn.Users[i].Deafened, sn.Users[i].ServerMuted, sn.Users[i].LocalMuted = false, false, false, false
		sn.Users[i].LossPct = 0
	}
	sn.Users[0].PingMs = 0
	return sn
}

// busyRoom has a speaker, a LIVE sharer with sound, a paused sharer and a muted
// person.
func busyRoom(host bool) engine.Snapshot {
	sn := shareRoom(host)
	sn.Users[2].Sharing, sn.Users[2].ShareAudio = true, true
	sn.Users[3].Sharing, sn.Users[3].SharePaused = true, true
	sn.Users[4].Watching = true
	return sn
}

// roomApp is an app over a fake backend that has sources and music apps.
func roomApp(sn engine.Snapshot) *App {
	fb := &fakeBackend{snap: sn, sources: fakeSources()}
	fb.music.apps, fb.music.icons = fakeApps(), fakeAppIcons()
	return newShotApp(fb)
}

// roomScenarios are the pictures of the redesigned room screen.
func roomScenarios() []scenario {
	var out []scenario
	add := func(name string, w, h int, a *App) { out = append(out, scenario{name: name, w: w, h: h, app: a}) }
	app := roomApp

	add("80-room-guest-idle", 420, 640, app(calmRoom()))
	add("80b-room-guest-busy", 420, 640, app(busyRoom(false)))
	add("80c-room-guest-sharing-self", 420, 640, app(sharingSnap(false, false)))

	ms := busyRoom(false)
	ms.Music = musicSnap(false, listening).Music
	add("81-room-guest-music-collapsed", 420, 700, app(ms))
	ex := app(ms)
	ex.music.strip.expanded = true
	add("81b-room-guest-music-expanded", 420, 700, ex)
	pl := busyRoom(false)
	pl.Music = musicSnap(false, playing).Music
	add("82-room-guest-music-player", 420, 700, app(pl))
	nm := busyRoom(false)
	nm.Music = musicSnap(false, playing).Music
	nm.Music.Art, nm.Music.ArtVersion, nm.Music.Title, nm.Music.Artist = nil, 9, "", ""
	nm.Music.CanControl = false
	add("82b-room-guest-music-player-no-session", 420, 700, app(nm))

	nr := busyRoom(false)
	nr.Music = musicSnap(false, listening).Music
	add("83-room-guest-narrow", 340, 560, app(nr))
	nre := app(nr)
	nre.music.strip.expanded = true
	add("83b-room-guest-narrow-music-expanded", 340, 560, nre)
	npl := busyRoom(false)
	npl.Music = musicSnap(false, playing).Music
	add("83c-room-guest-narrow-music-player", 340, 560, app(npl))

	long := busyRoom(false)
	for i := 7; i <= 16; i++ {
		long.Users = append(long.Users, engine.UserView{ID: uint8(i), Name: fmt.Sprintf("Friend %d", i), PingMs: 20 + 7*i, VolumePct: 100})
	}
	add("84-room-guest-long", 420, 640, app(long))
	scrolled := app(long)
	scrolled.room.list.Position = layout.Position{First: 6}
	add("84b-room-guest-long-scrolled", 420, 640, scrolled)

	rc := busyRoom(false)
	rc.Phase = engine.PhaseReconnecting
	rc.AudioError = "Microphone: no audio device available"
	rc.Music = musicSnap(false, listening).Music
	add("85-room-guest-reconnecting", 420, 640, app(rc))
	endBan := calmRoom()
	endBan.Music.EndReason = "The host stopped your music."
	endBan.MyShare.EndReason = "Screen sharing stopped because the window was closed."
	add("85b-room-guest-notices", 420, 640, app(endBan))

	gs := busyRoom(false)
	gs.Users[2].PingMs, gs.Users[2].LossPct = 61, 2
	gsa := app(gs)
	gsa.room.sheet.id = 3
	add("86-user-sheet-guest", 420, 640, gsa)
	gm := busyRoom(false)
	gm.Users[2].LocalMuted = true
	gma := app(gm)
	gma.room.sheet.id = 3
	add("86b-user-sheet-guest-muted-narrow", 340, 560, gma)

	// Host.
	hr := busyRoom(true)
	hr.Host.Pending = []server.PendingInfo{{ID: 7, Name: "Dara", SafetyCode: "K3QD-8M2V", Fingerprint: "A1B2-C3D4-E5F6"}}
	add("90-room-host-request", 420, 700, app(hr))
	hd := busyRoom(true)
	hd.Host.Pending = []server.PendingInfo{{ID: 7, Name: "Sara", SafetyCode: "K3QD-8M2V", Fingerprint: "A1B2-C3D4-E5F6", DuplicateName: true}, {ID: 8, Name: "Other"}}
	add("90b-room-host-request-duplicate-name", 420, 700, app(hd))

	hs := busyRoom(true)
	hs.Music = musicSnap(true, listening).Music
	hs.Music.PlayerID, hs.Music.PlayerName = 3, "علی"
	hs.Users[2].PingMs, hs.Users[2].LossPct = 61, 2
	hsa := app(hs)
	hsa.room.sheet.id = 3
	add("91-user-sheet-host", 420, 760, hsa)
	hsa2 := app(hs)
	hsa2.room.sheet.id = 3
	hsa2.room.users[3] = &userRow{confirm: true, confirmUntil: time.Now().Add(time.Hour)}
	add("91b-user-sheet-host-confirm-small-window", 340, 520, hsa2)

	hp := busyRoom(true)
	hp.Host = hostView()
	hp.Music = musicSnap(true, listening).Music
	hpa := app(hp)
	hpa.room.hostOpen = true
	add("92-host-panel", 420, 900, hpa)
	hq := busyRoom(true)
	hq.Host = hostView()
	hq.Host.Pending = nil
	hqa := app(hq)
	hqa.room.hostOpen = true
	add("92b-host-panel-no-requests", 420, 900, hqa)
	hna := app(hp)
	hna.room.hostOpen = true
	add("92c-host-panel-narrow", 340, 700, hna)

	hn := busyRoom(true)
	hn.Host.Pending = hostView().Pending
	add("93-host-narrow-badge", 340, 560, app(hn))
	hnl := sharingSnap(true, false)
	hnl.Host.Pending = hostView().Pending
	hnla := app(hnl)
	hnla.share.ctl = morph{init: true, cur: 1, from: 1, to: 1}
	add("93b-host-narrow-badge-live", 340, 560, hnla)
	hnwa := app(hnl)
	hnwa.share.ctl = morph{init: true, cur: 1, from: 1, to: 1}
	add("93c-host-wide-badge-live", 420, 560, hnwa)
	alone := shareRoom(true)
	alone.Users = alone.Users[:1]
	add("94-host-alone", 420, 640, app(alone))
	return out
}
