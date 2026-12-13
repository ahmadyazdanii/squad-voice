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

// The music strip: one row above the voice bar while music plays. A listener
// has a speaker button that opens the volume row above the strip; the player has
// the transport buttons.

type musicStripState struct {
	toggle, mute, stop widget.Clickable
	prev, play, next   widget.Clickable
	vol                widget.Float
	expanded           bool // the volume row is open (listeners only)

	// The album art of the view, decoded once per ArtVersion.
	artVer  uint32
	art     paint.ImageOp
	artSize image.Point
	artOK   bool
}

// musicName is the title shown while the player gives no track.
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

// musicOwner is who plays what, for the second line: "Sara's Spotify" or, for
// the player, "your Spotify".
func musicOwner(m engine.MusicView) string {
	app := m.App
	if app == "" {
		app = "an app"
	}
	if m.Self {
		return "your " + app
	}
	who := m.PlayerName
	if who == "" {
		who = "someone"
	}
	return who + "'s " + app
}

// musicLines are the two lines of the strip: the title (or the artist when
// there is no title, or the generic name), and "Artist · Sara's Spotify".
func musicLines(m engine.MusicView) (title, sub string) {
	title = m.Title
	sub = musicOwner(m)
	switch {
	case title == "" && m.Artist != "":
		title = m.Artist
	case title == "":
		title = musicName
	case m.Artist != "":
		sub = m.Artist + " · " + sub
	}
	return title, sub
}

// artImage decodes the album art of the view when it changed.
func (c *musicStripState) artImage(m engine.MusicView) {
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

// musicStripShown reports whether the strip is on screen: while music plays.
func musicStripShown(snap engine.Snapshot) bool { return snap.Music.Active }

// musicStripInput handles the buttons and the slider of the strip.
func (a *App) musicStripInput(gtx C, snap engine.Snapshot) {
	m := snap.Music
	c := &a.music.strip
	if c.toggle.Clicked(gtx) && !m.Self {
		c.expanded = !c.expanded
	}
	if c.stop.Clicked(gtx) {
		if m.Self {
			a.be.StopMusic()
		} else if snap.Hosting {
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
}

// musicStrip is the strip above the voice bar. It is empty (no height) while no
// music plays.
func (a *App) musicStrip(gtx C, snap engine.Snapshot) D {
	m := snap.Music
	c := &a.music.strip
	if !musicStripShown(snap) {
		c.expanded = false
		return D{}
	}
	c.artImage(m)
	a.musicStripInput(gtx, snap)
	expanded := c.expanded && !m.Self
	narrow := gtx.Constraints.Max.X < gtx.Dp(400)

	bg, line := mix(colPanel, colPanel2, 0.45), colLine
	if m.Self {
		bg, line = mix(colPanel, colAccent, 0.09), mix(colLine, colAccent, 0.7)
	}
	rec := op.Record(gtx.Ops)
	dims := layout.Inset{Left: pagePad, Right: pagePad, Top: 10, Bottom: 10}.Layout(gtx, func(gtx C) D {
		var kids []layout.FlexChild
		if expanded {
			kids = append(kids,
				layout.Rigid(func(gtx C) D { return a.stripVolume(gtx, snap) }),
				layout.Rigid(sp(8).Layout))
		}
		kids = append(kids, layout.Rigid(func(gtx C) D { return a.stripMain(gtx, snap, expanded, narrow) }))
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
	call := rec.Stop()
	rrect(gtx, dims.Size, 0, bg)
	rrect2(gtx, image.Rect(0, 0, dims.Size.X, max(1, gtx.Dp(1))), 0, line)
	call.Add(gtx.Ops)
	return dims
}

// stripMain is the row of the strip: cover, the two lines, and the buttons.
func (a *App) stripMain(gtx C, snap engine.Snapshot, expanded, narrow bool) D {
	m := snap.Music
	title, sub := musicLines(m)
	cover, gap := unit.Dp(44), float32(11)
	if narrow {
		cover, gap = 38, 9
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return a.musicCover(gtx, cover) }),
		layout.Rigid(spx(gap).Layout),
		layout.Flexed(1, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					return textThen(gtx,
						func(gtx C) D { return a.label(gtx, ltr(title), 14, colText, bold, oneLine) },
						func(gtx C) D {
							return layout.Inset{Left: 7}.Layout(gtx, func(gtx C) D { return a.equalizer(gtx, 13, 11, m.Playing, colAccent, colDim) })
						}, gtx.Dp(7+13))
				}),
				layout.Rigid(func(gtx C) D { return a.label(gtx, ltr(sub), 12, colSub, oneLine) }),
			)
		}),
		layout.Rigid(spx(6).Layout),
		layout.Rigid(func(gtx C) D {
			if m.Self {
				return a.transport(gtx, m, narrow)
			}
			ic, fg := icVolumeUp, colText
			if m.Muted {
				ic, fg = icVolumeOff, colWarn
			}
			bg := colPanel2
			if expanded {
				bg = mix(colPanel2, colAccent, 0.4)
			}
			return a.roundButton(gtx, &a.music.strip.toggle, ic, bg, fg, 38, false)
		}),
	)
}

// stripVolume is the row that opens above the strip for a listener: the mute
// button, the volume, its percentage, and for the host the stop button.
func (a *App) stripVolume(gtx C, snap engine.Snapshot) D {
	m := snap.Music
	c := &a.music.strip
	ic, col := icVolumeUp, colSub
	if m.Muted {
		ic, col = icVolumeOff, colWarn
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &c.mute, ic, col, 36) }),
		layout.Rigid(spx(4).Layout),
		layout.Flexed(1, func(gtx C) D { return a.slider(gtx, &c.vol, colAccent) }),
		layout.Rigid(spx(8).Layout),
		layout.Rigid(func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Dp(44)
			txt := strconvI(m.Percent) + "%"
			if m.Muted {
				txt = "Muted"
			}
			return a.label(gtx, txt, 13, colText, oneLine, endAlign)
		}),
		layout.Rigid(func(gtx C) D {
			if !snap.Hosting {
				return D{}
			}
			return layout.Inset{Left: 8}.Layout(gtx, func(gtx C) D {
				return a.roundButton(gtx, &c.stop, icStop, colPanel2, colBad, 32, false)
			})
		}),
	)
}

// musicCover is the album art as a rounded square, or a tile with a note.
func (a *App) musicCover(gtx C, dp unit.Dp) D {
	c := &a.music.strip
	px := gtx.Dp(dp)
	size := image.Pt(px, px)
	defer clip.UniformRRect(image.Rectangle{Max: size}, gtx.Dp(9)).Push(gtx.Ops).Pop()
	if c.artOK {
		tr := op.Affine(f32Scale(float32(px)/float32(c.artSize.X), float32(px)/float32(c.artSize.Y), image.Point{})).Push(gtx.Ops)
		c.art.Add(gtx.Ops)
		paint.PaintOp{}.Add(gtx.Ops)
		tr.Pop()
		return D{Size: size}
	}
	paint.Fill(gtx.Ops, mix(colPanel2, colAccent, 0.5))
	in := px * 11 / 20
	st := op.Offset(image.Pt((px-in)/2, (px-in)/2)).Push(gtx.Ops)
	a.icon(gtx, icMusic, unit.Dp(float32(in)/gtx.Metric.PxPerDp), rgb(0xffffff))
	st.Pop()
	return D{Size: size}
}

// transport is the player's previous, play or pause, next and stop buttons. They
// need a media session of the app; without one the first three are dimmed.
func (a *App) transport(gtx C, m engine.MusicView, narrow bool) D {
	c := &a.music.strip
	small, big := unit.Dp(32), unit.Dp(38)
	if narrow {
		small, big = 28, 34
	}
	btn := func(click *widget.Clickable, ic iconID, isBig bool) W {
		return func(gtx C) D {
			bg, fg, size := colPanel2, colText, small
			if isBig {
				bg, fg, size = colAccent, rgb(0xffffff), big
			}
			if !m.CanControl {
				bg, fg = mix(colPanel, colPanel2, 0.6), colDim
				if isBig {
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
		layout.Rigid(spx(3).Layout),
		layout.Rigid(btn(&c.play, pp, true)),
		layout.Rigid(spx(3).Layout),
		layout.Rigid(btn(&c.next, icSkipNext, false)),
		layout.Rigid(spx(6).Layout),
		layout.Rigid(func(gtx C) D { return a.roundButton(gtx, &c.stop, icStop, colPanel2, colBad, small, false) }),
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
