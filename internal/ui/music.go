package ui

import (
	"image"
	"strings"
	"sync"

	"gioui.org/io/key"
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

// The music player UI of the main window: the header action, the app picker
// sheet, and the glue between them. The Music player card of the room list is in
// musiccard.go.

// musicQualities are the picker's quality choices, in button order.
var musicQualities = [...]struct {
	label string
	value config.MusicQuality
}{{"Low", config.MusicLow}, {"Normal", config.MusicNormal}, {"High", config.MusicHigh}}

// musicQualityLine names what a quality sends.
func musicQualityLine(q config.MusicQuality) string {
	switch q {
	case config.MusicLow:
		return "Stereo, 96 kbit/s. Saves data."
	case config.MusicHigh:
		return "Stereo, 320 kbit/s. Best sound; needs a good connection."
	}
	return "Stereo, 128 kbit/s. Good for most music."
}

type musicUI struct {
	// UI goroutine only.
	btn, refresh, start widget.Clickable
	rows                []widget.Clickable
	list                layout.List
	qual                [len(musicQualities)]widget.Clickable
	dismiss             widget.Clickable
	row                 widget.Clickable // the music action in the room list (tight header)
	tight               bool
	card                musicCardState
	ops                 map[uint32]opCache // GPU images of app icons by pid

	// Written by background goroutines, guarded by App.mu.
	apps     []engine.MusicApp
	icons    map[uint32]*image.RGBA
	loaded   bool
	loading  bool
	listErr  string
	sel      uint32
	starting bool
	startErr string
	gen      uint64 // bumped whenever the list is rebuilt or dropped
}

// musicSheetOpen reports whether the app picker is on screen.
func (a *App) musicSheetOpen() bool { return a.share.sheet == sheetMusic }

// musicInput keeps the music sheet consistent with the snapshot. It runs at the
// start of every frame of the main window, after shareInput.
func (a *App) musicInput(snap engine.Snapshot) {
	if a.share.sheet != sheetMusic {
		a.pruneMusic()
		return
	}
	// Music that began (also from another place) or a room that no longer lets
	// you play closes the picker.
	if snap.Music.Self || roomEnded(snap.Phase) {
		a.share.sheet = sheetNone
	}
}

// pruneMusic drops the app list and the icons once the picker is not on screen.
func (a *App) pruneMusic() {
	mu := &a.music
	a.mu.Lock()
	if mu.icons != nil || mu.apps != nil {
		mu.icons, mu.apps, mu.loaded, mu.gen = nil, nil, false, mu.gen+1
	}
	a.mu.Unlock()
	mu.ops = nil
}

// openMusicPicker shows the app picker and lists the apps.
func (a *App) openMusicPicker() {
	if a.settings.open {
		a.closeSettings()
	}
	a.share.sheet = sheetMusic
	a.mu.Lock()
	a.music.startErr, a.music.starting = "", false
	a.mu.Unlock()
	a.refreshMusicApps()
}

// refreshMusicApps lists the apps that make sound, off the UI goroutine.
func (a *App) refreshMusicApps() {
	mu := &a.music
	a.mu.Lock()
	if mu.loading {
		a.mu.Unlock()
		return
	}
	mu.loading = true
	a.mu.Unlock()
	go func() {
		list, err := a.be.MusicApps()
		a.mu.Lock()
		mu.loading, mu.loaded = false, true
		mu.apps, mu.listErr = list, ""
		if err != nil {
			mu.listErr = err.Error()
		}
		found := false
		for _, app := range list {
			if app.PID == mu.sel {
				found = true
			}
		}
		if !found {
			mu.sel = 0
			if len(list) > 0 && list[0].Active {
				mu.sel = list[0].PID // the one that plays now is the likely choice
			}
		}
		mu.gen++
		gen := mu.gen
		mu.icons = map[uint32]*image.RGBA{}
		a.mu.Unlock()
		a.invalidate()
		if err == nil {
			a.loadMusicIcons(list, gen)
		}
	}()
}

// loadMusicIcons fetches the program icons one after the other.
func (a *App) loadMusicIcons(list []engine.MusicApp, gen uint64) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for _, app := range list {
			a.mu.Lock()
			current := a.music.gen == gen && a.music.icons != nil
			a.mu.Unlock()
			if !current {
				return
			}
			ic, err := a.be.MusicIcon(app, iconPx)
			if err != nil || ic == nil {
				continue
			}
			a.mu.Lock()
			if a.music.gen == gen && a.music.icons != nil {
				a.music.icons[app.PID] = ic
			}
			a.mu.Unlock()
			a.invalidate()
		}
	}()
	wg.Wait()
}

// startMusic starts the music off the UI goroutine.
func (a *App) startMusic(pid uint32) {
	mu := &a.music
	a.mu.Lock()
	if mu.starting {
		a.mu.Unlock()
		return
	}
	mu.starting, mu.startErr = true, ""
	a.mu.Unlock()
	go func() {
		err := a.be.StartMusic(pid)
		a.mu.Lock()
		mu.starting = false
		if err != nil {
			mu.startErr = err.Error()
		}
		a.mu.Unlock()
		a.invalidate()
	}()
}

// musicReason is the sentence that says why music cannot start now.
func musicReason(snap engine.Snapshot) string {
	if r := snap.Music.Reason; r != "" {
		return r
	}
	if !snap.Music.Supported {
		return "The host needs SquadVoice 1.3 for the Music player."
	}
	return "You cannot play music in this room right now."
}

// musicButtonClicked is a click on the music action of the room header.
func (a *App) musicButtonClicked(snap engine.Snapshot) {
	m := snap.Music
	switch {
	case m.Self:
		a.showToast("Your music is playing. Stop it on the Music player card.")
	case !m.Supported || !m.MayPlay:
		a.showToast(musicReason(snap))
	case !m.CaptureOK:
		a.showToast(m.CaptureReason)
	default:
		a.openMusicPicker()
	}
}

// musicControl is the header action: a music note icon button that sits beside
// the share control. It is dimmed when music cannot be played now (a click says
// why) and lit while you play.
func (a *App) musicControl(gtx C, snap engine.Snapshot) D {
	mu := &a.music
	if mu.btn.Clicked(gtx) {
		a.musicButtonClicked(snap)
	}
	m := snap.Music
	enabled := m.Supported && m.MayPlay
	size := gtx.Dp(ctlSize)
	hover := mu.btn.Hovered()
	return mu.btn.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		col := colSub
		switch {
		case m.Self:
			col = colAccent
			rrect2(gtx, image.Rect(0, 0, size, size), gtx.Dp(8), mix(colPanel, colAccent, 0.28))
		case !enabled:
			col = colDim
		case hover:
			col = colText
		}
		if hover && !m.Self {
			rrect2(gtx, image.Rect(0, 0, size, size), gtx.Dp(8), colPanel2)
		}
		in := size * 5 / 9
		st := op.Offset(image.Pt((size-in)/2, (size-in)/2)).Push(gtx.Ops)
		a.icon(gtx, icMusic, unit.Dp(float32(in)/gtx.Metric.PxPerDp), col)
		st.Pop()
		return D{Size: image.Pt(size, size)}
	})
}

// musicEndBanner is the dismissable note about why your music ended.
func (a *App) musicEndBanner(snap engine.Snapshot) W {
	return func(gtx C) D {
		if a.music.dismiss.Clicked(gtx) {
			a.be.DismissMusicEnd()
		}
		col := colWarn
		return layout.Inset{Bottom: 8}.Layout(gtx, func(gtx C) D {
			return outlined(gtx, mix(colPanel, col, 0.14), mix(colPanel, col, 0.5), 10, 10, func(gtx C) D {
				return layout.Flex{Alignment: layout.Start}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.icon(gtx, icMusic, 20, col) }),
					layout.Rigid(spx(10).Layout),
					layout.Flexed(1, func(gtx C) D { return a.label(gtx, snap.Music.EndReason, 13, colText) }),
					layout.Rigid(spx(6).Layout),
					layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &a.music.dismiss, icClose, colSub, 28) }),
				)
			})
		})
	}
}

// musicSheetKeys closes the picker with Escape.
func (a *App) musicSheetKeys(gtx C) {
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
		if !ok {
			return
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press && a.share.sheet == sheetMusic {
			a.share.sheet = sheetNone
		}
	}
}

// musicSheet is the app picker: the apps that make sound now, the quality and
// the start button.
func (a *App) musicSheet(gtx C, snap engine.Snapshot, s config.Settings, maxH int) D {
	mu := &a.music
	if mu.refresh.Clicked(gtx) {
		a.refreshMusicApps()
	}
	for i := range mu.qual {
		if mu.qual[i].Clicked(gtx) {
			a.be.SetMusicQuality(musicQualities[i].value)
		}
	}
	a.mu.Lock()
	apps, loaded, loading, listErr, sel := mu.apps, mu.loaded, mu.loading, mu.listErr, mu.sel
	starting, startErr := mu.starting, mu.startErr
	a.mu.Unlock()
	if len(mu.rows) < len(apps) {
		mu.rows = append(mu.rows, make([]widget.Clickable, len(apps)-len(mu.rows))...)
	}
	for i := range apps {
		if mu.rows[i].Clicked(gtx) {
			sel = apps[i].PID
			a.mu.Lock()
			mu.sel, mu.startErr = sel, ""
			a.mu.Unlock()
			startErr = ""
		}
	}
	selected := false
	for _, app := range apps {
		if app.PID == sel && sel != 0 {
			selected = true
		}
	}
	if mu.start.Clicked(gtx) && selected && !starting {
		a.startMusic(sel)
	}
	a.musicSheetKeys(gtx)

	fixed, minList := 330, 150
	listH := min(max(maxH-gtx.Dp(unit.Dp(fixed)), gtx.Dp(unit.Dp(minList))), gtx.Dp(300))
	empty := ""
	switch {
	case listErr != "":
		empty = "Could not list apps: " + listErr
	case !loaded || (loading && len(apps) == 0):
		empty = "Looking for apps that play sound…"
	case len(apps) == 0:
		empty = "No app is playing sound right now. Start your music in Spotify or in a browser tab, then press refresh."
	}
	qsel := 1
	var qb [len(musicQualities)]*widget.Clickable
	var ql [len(musicQualities)]string
	for i, q := range musicQualities {
		qb[i], ql[i] = &mu.qual[i], q.label
		if q.value == s.MusicQuality {
			qsel = i
		}
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			return a.sheetHeader(gtx, "Play music",
				layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &mu.refresh, icRefresh, colSub, 36) }))
		}),
		layout.Rigid(sp(4).Layout),
		layout.Rigid(func(gtx C) D {
			return a.sub(gtx, "Pick the app that plays your music. Everyone in the room hears only that app's sound.")
		}),
		layout.Rigid(sp(10).Layout),
		layout.Rigid(func(gtx C) D {
			gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = listH, listH
			if empty != "" {
				return layout.Center.Layout(gtx, func(gtx C) D {
					return layout.Inset{Left: 12, Right: 12}.Layout(gtx, func(gtx C) D {
						return a.label(gtx, empty, 13, colSub, center)
					})
				})
			}
			return a.appList(gtx, apps, sel)
		}),
		layout.Rigid(sp(10).Layout),
		layout.Rigid(func(gtx C) D { return a.sub(gtx, "Quality") }),
		layout.Rigid(sp(4).Layout),
		layout.Rigid(func(gtx C) D { return a.segmented(gtx, qb[:], ql[:], qsel, 34) }),
		layout.Rigid(sp(6).Layout),
		layout.Rigid(func(gtx C) D {
			return a.label(gtx, musicQualityLine(s.MusicQuality)+" The host uploads one copy per listener.", 12.5, colSub)
		}),
		layout.Rigid(func(gtx C) D {
			if startErr == "" {
				return D{}
			}
			return layout.Inset{Top: 10}.Layout(gtx, func(gtx C) D { return a.label(gtx, startErr, 13, colBad) })
		}),
		layout.Rigid(sp(12).Layout),
		layout.Rigid(func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			txt := "Start music"
			if starting {
				txt = "Starting…"
			}
			return a.buttonIcon(gtx, &mu.start, icMusic, txt, btnPrimary, 44, selected && !starting)
		}),
	)
}

// appList lays out the apps, one row each.
func (a *App) appList(gtx C, apps []engine.MusicApp, sel uint32) D {
	mu := &a.music
	mu.list.Axis = layout.Vertical
	return mu.list.Layout(gtx, len(apps), func(gtx C, i int) D {
		a.mu.Lock()
		ic := mu.icons[apps[i].PID]
		a.mu.Unlock()
		return layout.Inset{Bottom: 8}.Layout(gtx, func(gtx C) D {
			return a.appRow(gtx, &mu.rows[i], apps[i], ic, apps[i].PID == sel)
		})
	})
}

// appRow is one app: its icon, name and file, and whether it plays now.
func (a *App) appRow(gtx C, click *widget.Clickable, app engine.MusicApp, ic *image.RGBA, selected bool) D {
	return click.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		hover := click.Hovered()
		bg, border := colPanel, colLine
		switch {
		case selected:
			bg, border = mix(colPanel, colAccent, 0.16), colAccent
		case hover:
			bg, border = colPanel2, mix(colLine, colSub, 0.5)
		}
		return outlined(gtx, bg, border, 12, 10, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.appIcon(gtx, app, ic, 40) }),
				layout.Rigid(spx(12).Layout),
				layout.Flexed(1, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return a.label(gtx, ltr(app.Name), 14, colText, bold, oneLine) }),
						layout.Rigid(func(gtx C) D { return a.label(gtx, ltr(app.Exe), 11.5, colSub, oneLine) }),
					)
				}),
				layout.Rigid(spx(8).Layout),
				layout.Rigid(func(gtx C) D {
					if !app.Active {
						return a.label(gtx, "quiet", 11.5, colDim, oneLine)
					}
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return dot(gtx, 7, colGood) }),
						layout.Rigid(spx(5).Layout),
						layout.Rigid(func(gtx C) D { return a.label(gtx, "Playing now", 11.5, colGood, bold, oneLine) }),
					)
				}),
				layout.Rigid(func(gtx C) D {
					if !selected {
						return D{}
					}
					return layout.Inset{Left: 10}.Layout(gtx, func(gtx C) D { return a.checkDisc(gtx, 22) })
				}),
			)
		})
	})
}

// checkDisc is the round check mark of a selected card.
func (a *App) checkDisc(gtx C, dp float32) D {
	d := gtx.Dp(unit.Dp(dp))
	circle(gtx, d, colAccent)
	in := d * 7 / 10
	st := op.Offset(image.Pt((d-in)/2, (d-in)/2)).Push(gtx.Ops)
	a.icon(gtx, icCheck, unit.Dp(float32(in)/gtx.Metric.PxPerDp), rgb(0xffffff))
	st.Pop()
	return D{Size: image.Pt(d, d)}
}

// appIcon draws the program icon of an app on a dark tile, or its first letter
// while the icon is not there (or the program has no window to take it from).
func (a *App) appIcon(gtx C, app engine.MusicApp, ic *image.RGBA, dp float32) D {
	px := gtx.Dp(unit.Dp(dp))
	size := image.Pt(px, px)
	defer clip.UniformRRect(image.Rectangle{Max: size}, gtx.Dp(9)).Push(gtx.Ops).Pop()
	paint.Fill(gtx.Ops, thumbTile)
	if ic != nil {
		in := px * 3 / 4
		r := image.Rect((px-in)/2, (px-in)/2, (px+in)/2, (px+in)/2)
		b := ic.Bounds()
		if a.music.ops == nil {
			a.music.ops = map[uint32]opCache{}
		}
		c, ok := a.music.ops[app.PID]
		if !ok || c.src != ic {
			c = opCache{src: ic, op: paint.NewImageOp(ic)}
			a.music.ops[app.PID] = c
		}
		tr := op.Affine(f32Scale(float32(r.Dx())/float32(b.Dx()), float32(r.Dy())/float32(b.Dy()), r.Min)).Push(gtx.Ops)
		c.op.Add(gtx.Ops)
		cl := clip.Rect(image.Rect(0, 0, b.Dx(), b.Dy())).Push(gtx.Ops)
		paint.PaintOp{}.Add(gtx.Ops)
		cl.Pop()
		tr.Pop()
		return D{Size: size}
	}
	g := gtx
	g.Constraints = layout.Exact(size)
	layout.Center.Layout(g, func(gtx C) D {
		return a.label(gtx, strings.ToUpper(initial(app.Name)), 17, avatarColor(app.Name), bold, oneLine)
	})
	return D{Size: size}
}

// musicSettings is the body of the Music card of the General page: ducking, the
// quality of the music you play and, for the host, who may play music.
func (a *App) musicSettings(gtx C, snap engine.Snapshot, s config.Settings) D {
	st := &a.settings
	var qb [len(musicQualities)]*widget.Clickable
	var ql [len(musicQualities)]string
	qsel := 1
	for i, q := range musicQualities {
		qb[i], ql[i] = &st.musicQual[i], q.label
		if q.value == s.MusicQuality {
			qsel = i
		}
	}
	kids := []layout.FlexChild{
		layout.Rigid(a.toggleRow("Lower music while people talk", "The music gets quieter whenever someone speaks, and comes back when they stop.", &st.musicDuck)),
		layout.Rigid(sp(14).Layout),
		layout.Rigid(func(gtx C) D { return a.label(gtx, "Music quality", 14, colText) }),
		layout.Rigid(sp(6).Layout),
		layout.Rigid(func(gtx C) D { return a.segmented(gtx, qb[:], ql[:], qsel, 38) }),
		layout.Rigid(sp(6).Layout),
		layout.Rigid(func(gtx C) D {
			return a.sub(gtx, musicQualityLine(s.MusicQuality)+" This is what you send when you play music. The host uploads one copy per listener.")
		}),
	}
	if h := snap.Host; h != nil {
		var pb [len(sharePolicies)]*widget.Clickable
		var pl [len(sharePolicies)]string
		psel := 0
		for i, p := range sharePolicies {
			pb[i], pl[i] = &st.musicPolicy[i], p.label
			if p.value == h.MusicPolicy {
				psel = i
			}
		}
		kids = append(kids,
			layout.Rigid(sp(14).Layout),
			layout.Rigid(func(gtx C) D { return a.label(gtx, "Who can play music", 14, colText) }),
			layout.Rigid(sp(6).Layout),
			layout.Rigid(func(gtx C) D { return a.segmented(gtx, pb[:], pl[:], psel, 38) }),
			layout.Rigid(sp(6).Layout),
			layout.Rigid(func(gtx C) D {
				return a.sub(gtx, "You can stop anyone's music from the Music player card. People are responsible for what they play.")
			}),
		)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

// musicRow is the music action as a slim row at the top of the room list, for a
// header without room for its icon. It shows while no music plays (then the Music player
// card is there instead).
func (a *App) musicRow(snap engine.Snapshot) []W {
	m := snap.Music
	if m.Active {
		return nil
	}
	return []W{func(gtx C) D {
		mu := &a.music
		if mu.row.Clicked(gtx) {
			a.musicButtonClicked(snap)
		}
		enabled := m.Supported && m.MayPlay
		return layout.Inset{Bottom: 8}.Layout(gtx, func(gtx C) D {
			return mu.row.Layout(gtx, func(gtx C) D {
				pointer.CursorPointer.Add(gtx.Ops)
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				bg, fg := colPanel, colSub
				if mu.row.Hovered() {
					bg = colPanel2
				}
				if !enabled {
					fg = colDim
				}
				return panel(gtx, bg, 12, 0, func(gtx C) D {
					return layout.Inset{Left: 14, Right: 14, Top: 11, Bottom: 11}.Layout(gtx, func(gtx C) D {
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(func(gtx C) D { return a.icon(gtx, icMusic, 20, fg) }),
							layout.Rigid(spx(10).Layout),
							layout.Flexed(1, func(gtx C) D { return a.label(gtx, "Play music for the room", 14, fg, bold, oneLine) }),
							layout.Rigid(func(gtx C) D { return a.icon(gtx, icExpandMore, 20, colDim) }),
						)
					})
				})
			})
		})
	}}
}
