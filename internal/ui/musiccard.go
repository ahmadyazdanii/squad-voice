package ui

import (
	"bytes"
	"image"
	"image/jpeg"
	"math"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"

	"squadvoice/internal/engine"
	"squadvoice/internal/media"
)

// The Music player card: the room's music at the top of the member list.

type musicCardState struct {
	mute, stop       widget.Clickable
	prev, play, next widget.Clickable
	vol              widget.Float

	// The album art of the view, decoded once per ArtVersion.
	artVer  uint32
	art     paint.ImageOp
	artSize image.Point
	artOK   bool
}

// musicName is the name the room list shows for the music.
const musicName = "Music player"

// eqBars is the number of bars of the equalizer.
const eqBars = 4

// eqHeights returns the bar heights (0..1) of the equalizer at now. While the
// music plays they move like a level display; otherwise they rest low.
func eqHeights(now time.Time, playing bool) [eqBars]float32 {
	var h [eqBars]float32
	t := float64(now.UnixNano()%int64(time.Hour)) / float64(time.Second)
	speed := [eqBars]float64{5.1, 6.7, 4.3, 7.9}
	phase := [eqBars]float64{0, 1.7, 3.1, 4.6}
	for i := range h {
		if !playing {
			h[i] = 0.22
			continue
		}
		v := 0.5 + 0.5*math.Sin(t*speed[i]+phase[i])
		w := 0.5 + 0.5*math.Sin(t*speed[i]*0.37+phase[i]*2.1)
		h[i] = float32(0.2 + 0.8*v*(0.55+0.45*w))
	}
	return h
}

// equalizer draws the bars in a box of w x h dp.
func (a *App) equalizer(gtx C, w, h unit.Dp, playing bool, col, rest colorNRGBA) D {
	pw, ph := gtx.Dp(w), gtx.Dp(h)
	bars := eqHeights(gtx.Now, playing)
	gap := gtx.Dp(2)
	bw := (pw - gap*(eqBars-1)) / eqBars
	c := col
	if !playing {
		c = rest
	}
	for i, v := range bars {
		bh := max(int(v*float32(ph)), gtx.Dp(3))
		x := i * (bw + gap)
		paint.FillShape(gtx.Ops, c, clip.UniformRRect(image.Rect(x, ph-bh, x+bw, ph), bw/2).Op(gtx.Ops))
	}
	return D{Size: image.Pt(pw, ph)}
}

// musicSubtitle is the line under the name: who plays what.
func musicSubtitle(m engine.MusicView) string {
	app := m.App
	if app == "" {
		app = "an app"
	}
	if m.Self {
		return "Playing from your " + app
	}
	who := m.PlayerName
	if who == "" {
		who = "someone"
	}
	return "Playing from " + who + "'s " + app
}

// trackLine is "Title — Artist", either part may be missing.
func trackLine(m engine.MusicView) string {
	switch {
	case m.Title != "" && m.Artist != "":
		return m.Title + " — " + m.Artist
	case m.Title != "":
		return m.Title
	}
	return m.Artist
}

// musicStatus is the chip of the card: what the music does now.
func musicStatus(m engine.MusicView) (txt string, fg, bg colorNRGBA) {
	switch {
	case m.Playing:
		return "PLAYING", colGood, mix(colPanel, colGood, 0.18)
	case m.Self && m.Paused:
		return "PAUSED", colWarn, mix(colPanel, colWarn, 0.2)
	}
	return "SILENT", colSub, colPanel2
}

// artImage decodes the album art of the view when it changed.
func (c *musicCardState) artImage(m engine.MusicView) {
	if m.ArtVersion == c.artVer && (c.artOK == (len(m.Art) > 0)) {
		return
	}
	c.artVer, c.artOK = m.ArtVersion, false
	if len(m.Art) == 0 {
		return
	}
	img, err := jpeg.Decode(bytes.NewReader(m.Art))
	if err != nil {
		return
	}
	b := img.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 || b.Dx() > 512 || b.Dy() > 512 {
		return
	}
	c.art, c.artSize, c.artOK = paint.NewImageOp(img), b.Size(), true
}

// musicCard is the card of the room list for the music that plays. It returns
// nothing while there is no music.
func (a *App) musicCard(snap engine.Snapshot) []W {
	m := snap.Music
	if !m.Active {
		return nil
	}
	return []W{func(gtx C) D {
		return layout.Inset{Bottom: 8}.Layout(gtx, func(gtx C) D { return a.musicCardBody(gtx, snap) })
	}}
}

func (a *App) musicCardBody(gtx C, snap engine.Snapshot) D {
	m := snap.Music
	c := &a.music.card
	c.artImage(m)
	if c.stop.Clicked(gtx) {
		if m.Self {
			a.be.StopMusic()
		} else {
			a.report(a.be.StopUserMusic(m.PlayerID))
		}
	}
	if c.mute.Clicked(gtx) {
		a.be.SetMusicMuted(!m.Muted)
	}
	if c.prev.Clicked(gtx) {
		a.be.MusicControl(media.Previous)
	}
	if c.play.Clicked(gtx) {
		a.be.MusicControl(media.PlayPause)
	}
	if c.next.Clicked(gtx) {
		a.be.MusicControl(media.Next)
	}
	if c.vol.Update(gtx) {
		pct := int(math.Round(float64(c.vol.Value) * 200))
		if pct >= 96 && pct <= 104 {
			pct = 100
		}
		a.be.SetMusicVolume(pct)
		c.vol.Value = float32(pct) / 200
	} else if !c.vol.Dragging() {
		c.vol.Value = float32(m.Percent) / 200
	}
	canStop := m.Self || snap.Hosting
	accent := mix(colPanel, colAccent, 0.09)
	return outlined(gtx, accent, mix(colLine, colAccent, 0.4), 12, 12, func(gtx C) D {
		kids := []layout.FlexChild{
			layout.Rigid(func(gtx C) D { return a.musicHeader(gtx, m) }),
		}
		if line := trackLine(m); line != "" {
			kids = append(kids, layout.Rigid(sp(10).Layout), layout.Rigid(func(gtx C) D { return a.musicTrack(gtx, m, line) }))
		}
		kids = append(kids, layout.Rigid(sp(10).Layout), layout.Rigid(func(gtx C) D { return a.musicControls(gtx, snap, canStop) }))
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}

// musicHeader: the Music player's avatar, its name with the state, and the equalizer.
func (a *App) musicHeader(gtx C, m engine.MusicView) D {
	txt, fg, bg := musicStatus(m)
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return a.musicAvatar(gtx, 42) }),
		layout.Rigid(spx(12).Layout),
		layout.Flexed(1, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return a.label(gtx, musicName, 15, colText, bold, oneLine) }),
						layout.Rigid(spx(6).Layout),
						layout.Rigid(func(gtx C) D { return a.chip(gtx, txt, fg, bg) }),
					)
				}),
				layout.Rigid(func(gtx C) D { return a.label(gtx, ltr(musicSubtitle(m)), 12.5, colSub, oneLine) }),
			)
		}),
		layout.Rigid(spx(8).Layout),
		layout.Rigid(func(gtx C) D { return a.equalizer(gtx, 22, 20, m.Playing, colAccent, colDim) }),
	)
}

// musicAvatar is the Music player's round avatar: a music note on the accent color.
func (a *App) musicAvatar(gtx C, dp float32) D {
	px := gtx.Dp(unit.Dp(dp))
	circle(gtx, px, mix(colPanel2, colAccent, 0.55))
	in := px * 11 / 20
	st := op.Offset(image.Pt((px-in)/2, (px-in)/2)).Push(gtx.Ops)
	a.icon(gtx, icMusic, unit.Dp(float32(in)/gtx.Metric.PxPerDp), rgb(0xffffff))
	st.Pop()
	return D{Size: image.Pt(px, px)}
}

// musicTrack: the album art (when there is one) and the track line.
func (a *App) musicTrack(gtx C, m engine.MusicView, line string) D {
	c := &a.music.card
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			if !c.artOK {
				return D{}
			}
			px := gtx.Dp(54)
			size := image.Pt(px, px)
			defer clip.UniformRRect(image.Rectangle{Max: size}, gtx.Dp(8)).Push(gtx.Ops).Pop()
			tr := op.Affine(f32Scale(float32(px)/float32(c.artSize.X), float32(px)/float32(c.artSize.Y), image.Point{})).Push(gtx.Ops)
			c.art.Add(gtx.Ops)
			paint.PaintOp{}.Add(gtx.Ops)
			tr.Pop()
			return layout.Dimensions{Size: size}
		}),
		layout.Rigid(func(gtx C) D {
			if !c.artOK {
				return D{}
			}
			return spx(12).Layout(gtx)
		}),
		layout.Flexed(1, func(gtx C) D {
			title := m.Title
			if title == "" {
				title = m.Artist
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.label(gtx, ltr(title), 14, colText, bold, oneLine) }),
				layout.Rigid(func(gtx C) D {
					if m.Title == "" || m.Artist == "" {
						return D{}
					}
					return a.label(gtx, ltr(m.Artist), 12.5, colSub, oneLine)
				}),
			)
		}),
	)
}

// musicControls: the listener's volume and mute; for the player the transport
// buttons; for the player and the host the stop button.
func (a *App) musicControls(gtx C, snap engine.Snapshot, canStop bool) D {
	m := snap.Music
	c := &a.music.card
	stopTxt := "Stop music"
	stopKind := btnSecondary
	if m.Self {
		stopKind = btnDanger
	}
	stop := func(gtx C) D { return a.buttonIcon(gtx, &c.stop, icStop, stopTxt, stopKind, 38, true) }
	if m.Self {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return a.transport(gtx, m) }),
			layout.Flexed(1, func(gtx C) D { return D{Size: image.Pt(gtx.Constraints.Min.X, 0)} }),
			layout.Rigid(stop),
		)
	}
	vol := func(gtx C) D {
		ic, col := icVolumeUp, colSub
		if m.Muted {
			ic, col = icVolumeOff, colWarn
		}
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &c.mute, ic, col, 36) }),
			layout.Rigid(spx(4).Layout),
			layout.Flexed(1, func(gtx C) D { return a.slider(gtx, &c.vol, colAccent) }),
			layout.Rigid(spx(10).Layout),
			layout.Rigid(func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Dp(44)
				txt := strconvI(m.Percent) + "%"
				if m.Muted {
					txt = "Muted"
				}
				return a.label(gtx, txt, 13, colText, oneLine)
			}),
		)
	}
	if !canStop {
		return vol(gtx)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(vol),
		layout.Rigid(sp(8).Layout),
		layout.Rigid(func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			return stop(gtx)
		}),
	)
}

// transport is the player's previous, play or pause, and next buttons. They
// need a media session of the app; without one they are dimmed.
func (a *App) transport(gtx C, m engine.MusicView) D {
	c := &a.music.card
	btn := func(click *widget.Clickable, ic iconID, big bool) W {
		return func(gtx C) D {
			bg, fg := colPanel2, colText
			size := unit.Dp(38)
			if big {
				bg, fg, size = colAccent, rgb(0xffffff), 44
			}
			if !m.CanControl {
				bg, fg = mix(colPanel, colPanel2, 0.6), colDim
				if big {
					bg = mix(colPanel, colAccent, 0.3)
				}
				return a.roundIcon(gtx, ic, bg, fg, size)
			}
			return a.roundButton(gtx, click, ic, bg, fg, size, false)
		}
	}
	pp := icPause
	if m.Paused {
		pp = icPlay
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(btn(&c.prev, icSkipPrev, false)),
		layout.Rigid(spx(8).Layout),
		layout.Rigid(btn(&c.play, pp, true)),
		layout.Rigid(spx(8).Layout),
		layout.Rigid(btn(&c.next, icSkipNext, false)),
	)
}

// roundIcon is a round button face that does not react (a dimmed control).
func (a *App) roundIcon(gtx C, ic iconID, bg, fg colorNRGBA, size unit.Dp) D {
	px := gtx.Dp(size)
	circle(gtx, px, bg)
	in := px * 11 / 25
	st := op.Offset(image.Pt((px-in)/2, (px-in)/2)).Push(gtx.Ops)
	a.icon(gtx, ic, unit.Dp(float32(in)/gtx.Metric.PxPerDp), fg)
	st.Pop()
	return D{Size: image.Pt(px, px)}
}
