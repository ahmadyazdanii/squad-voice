package ui

import (
	"image"
	"image/color"
	"io"
	"math"
	"strings"

	"gioui.org/io/clipboard"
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

type invRow struct{ copy, revoke widget.Clickable }

type roomState struct {
	wait    waitingState
	users   map[uint8]*userRow
	sheet   userSheetUI // the sheet of one person (usersheet.go)
	invs    map[[8]byte]*invRow
	members map[[32]byte]*widget.Clickable
	list    layout.List

	// The host panel page (hostpanel.go).
	hostOpen               bool
	crown, hostBack        widget.Clickable
	roomSet                widget.Clickable // "Room settings" of the host panel
	waiting                widget.Clickable
	hostList               layout.List
	invite                 widget.Clickable
	lock                   widget.Bool
	showAddr               bool
	showAddrBtn            widget.Clickable
	mute, deaf, set, leave widget.Clickable
}

func (a *App) writeClipboard(gtx C, text string) {
	gtx.Execute(clipboard.WriteCmd{Type: "application/text", Data: io.NopCloser(strings.NewReader(text))})
}

// layoutRoom is the room screen: the header (or the host panel's), the member
// list (or the host panel), the music strip and the voice bar.
func (a *App) layoutRoom(gtx C, snap engine.Snapshot, s config.Settings) D {
	r := &a.room
	if r.mute.Clicked(gtx) {
		a.be.SetMuted(!snap.Muted)
	}
	if r.deaf.Clicked(gtx) {
		a.be.SetDeafened(!snap.Deafened)
	}
	if r.set.Clicked(gtx) {
		a.openSettings()
	}
	if r.leave.Clicked(gtx) {
		if snap.Hosting && snap.HostMode == engine.HostRelay && !s.RelayLeaveHintShown {
			// Said once: the owner may think leaving closes the room.
			a.cfg.Update(func(c *config.Settings) { c.RelayLeaveHintShown = true })
			a.rl.leftNote = "The room stays open on the relay for remembered friends."
		}
		go func() { a.be.Leave(); a.invalidate() }()
	}
	if r.crown.Clicked(gtx) && snap.Hosting {
		r.hostOpen = true
	}
	if r.hostBack.Clicked(gtx) {
		r.hostOpen = false
	}
	if !snap.Hosting {
		r.hostOpen = false
	}
	page := r.hostOpen
	if page {
		a.hostPanelKeys(gtx)
	}

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			if page {
				return a.hostPageHeader(gtx)
			}
			return a.roomHeader(gtx, snap)
		}),
		layout.Flexed(1, func(gtx C) D {
			if page {
				return a.scrollWith(gtx, &r.hostList, a.hostPanel(gtx, snap, s))
			}
			var items []W
			items = append(items, a.roomNotices(snap)...)
			items = append(items, a.requestCards(gtx, snap)...)
			items = append(items, a.rosterRows(gtx, snap)...)
			return a.scrollWith(gtx, &r.list, items)
		}),
		layout.Rigid(func(gtx C) D { return a.musicStrip(gtx, snap) }),
		layout.Rigid(func(gtx C) D { return a.bottomBar(gtx, snap, s) }),
	)
}

func (a *App) scrollWith(gtx C, l *layout.List, items []W) D {
	items = append(items, func(gtx C) D { return layout.Spacer{Height: 12}.Layout(gtx) })
	d := a.scroll(gtx, l, items)
	a.toastView(gtx)
	return d
}

// toastView draws the current toast, if any, at the bottom.
func (a *App) toastView(gtx C) {
	if t := a.currentToast(); t != "" {
		// A toast floats above the bottom bar.
		layout.S.Layout(gtx, func(gtx C) D {
			return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D {
				return panel(gtx, rgb(0x2b3a52), 10, 0, func(gtx C) D {
					return layout.Inset{Left: 14, Right: 14, Top: 9, Bottom: 9}.Layout(gtx, func(gtx C) D {
						return a.label(gtx, t, 13.5, colText, bold)
					})
				})
			})
		})
	}
}

// selfStatus is the one-line description of your own transmit state.
func (a *App) selfStatus(snap engine.Snapshot, s config.Settings) (string, colorNRGBA) {
	switch {
	case snap.Deafened:
		return "You are deafened and muted", colBad
	case snap.Self.ServerMuted:
		return "The host muted you", colWarn
	case snap.Muted:
		return "You are muted", colWarn
	case snap.Talking:
		return "Talking", colGood
	case s.GateMode == config.GatePTT:
		return "Hold " + s.Hotkeys.PTT.String() + " to talk", colSub
	}
	return "Voice activation: speak to talk", colSub
}

var (
	_ = image.Pt
	_ = unit.Dp(0)
)

// Sizes of the voice circle, in dp. The cell is as high as the widest halo so
// nothing is clipped or overlaps the buttons beside it.
const (
	circleCell  = 128
	circleBtn   = 72
	sideBtn     = 56
	haloInner   = 4  // gap between the button and the inner halo at rest
	haloInnerGr = 12 // extra radius at full level
	haloOuter   = 8
	haloOuterGr = 20
)

func (a *App) bottomBar(gtx C, snap engine.Snapshot, s config.Settings) D {
	r := &a.room
	statusTxt, statusCol := a.selfStatus(snap, s)
	m := op.Record(gtx.Ops)
	dims := layout.Inset{Left: pagePad, Right: pagePad, Top: 4, Bottom: 12}.Layout(gtx, func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D {
				gtx.Constraints.Min.Y = gtx.Dp(circleCell)
				gtx.Constraints.Max.Y = gtx.Dp(circleCell)
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, func(gtx C) D {
						return a.sideButton(gtx, &r.deaf, "Deafen", func(gtx C) D {
							bg := colPanel2
							if snap.Deafened {
								bg = colBad
							}
							return a.roundButton(gtx, &r.deaf, icHeadset, bg, colText, sideBtn, snap.Deafened)
						})
					}),
					layout.Flexed(1, func(gtx C) D { return a.voiceCircle(gtx, snap) }),
					layout.Flexed(1, func(gtx C) D {
						return a.sideButton(gtx, &r.leave, "Leave", func(gtx C) D {
							return a.roundButton(gtx, &r.leave, icCallEnd, rgb(0xc43b4f), rgb(0xffffff), sideBtn, false)
						})
					}),
				)
			}),
			layout.Rigid(sp(3).Layout),
			layout.Rigid(func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return a.label(gtx, statusTxt, 12.5, statusCol, bold, center, oneLine)
			}),
		)
	})
	call := m.Stop()
	rrect(gtx, dims.Size, 0, colPanel)
	call.Add(gtx.Ops)
	return dims
}

// sideButton centres a round button with a caption in its column.
func (a *App) sideButton(gtx C, _ *widget.Clickable, caption string, w W) D {
	gtx.Constraints.Min = gtx.Constraints.Max
	return layout.Center.Layout(gtx, func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(w),
			layout.Rigid(sp(4).Layout),
			layout.Rigid(func(gtx C) D { return a.label(gtx, caption, 11.5, colSub, oneLine) }),
		)
	})
}

// voiceState picks the circle's look from the self state.
type voiceState int

const (
	voiceIdle voiceState = iota // listening, below the gate
	voiceTalking
	voiceMuted
	voiceServerMuted
)

func selfVoiceState(snap engine.Snapshot) voiceState {
	switch {
	case snap.Muted:
		return voiceMuted
	case snap.Self.ServerMuted:
		return voiceServerMuted
	case snap.Talking:
		return voiceTalking
	}
	return voiceIdle
}

// voiceCircle is the mute button with two translucent halos that beat with the
// microphone level.
func (a *App) voiceCircle(gtx C, snap engine.Snapshot) D {
	r := &a.room
	st := selfVoiceState(snap)
	size := image.Pt(gtx.Constraints.Max.X, gtx.Dp(circleCell))
	gtx.Constraints = layout.Exact(size)

	target := 0.0
	if (st == voiceIdle || st == voiceTalking) && snap.AudioRunning {
		target = pulseTarget(snap.MicLevelDB)
	}
	if st == voiceMuted || st == voiceServerMuted {
		a.pulse.reset()
		a.pulseMov.Store(false)
	} else {
		a.pulseMov.Store(a.pulse.step(gtx.Now, target))
	}
	inner, outer := math.Min(1, a.pulse.inner), math.Min(1, a.pulse.outer)

	var bg, fg, halo color.NRGBA
	icon := icMic
	switch st {
	case voiceTalking:
		bg, fg, halo = colGood, rgb(0x07140e), colGood
	case voiceMuted:
		bg, fg, icon = colBad, rgb(0xffffff), icMicOff
	case voiceServerMuted:
		bg, fg, icon = colWarn, rgb(0x1a1204), icMicOff
	default:
		bg, fg, halo = mix(colPanel2, colAccent, 0.3), colText, colAccent
	}
	cx, cy := float32(size.X)/2, float32(size.Y)/2
	r0 := float32(gtx.Dp(circleBtn)) / 2
	if halo.A != 0 {
		rOut := r0 + float32(gtx.Dp(haloOuter)) + float32(gtx.Dp(haloOuterGr))*float32(outer)
		rIn := r0 + float32(gtx.Dp(haloInner)) + float32(gtx.Dp(haloInnerGr))*float32(inner)
		haloDisc(gtx, cx, cy, rOut, withAlpha(halo, uint8(20+22*outer)), withAlpha(halo, uint8(40+50*outer)))
		haloDisc(gtx, cx, cy, rIn, withAlpha(halo, uint8(36+40*inner)), withAlpha(halo, uint8(70+110*inner)))
	}
	scale := float32(1)
	if halo.A != 0 {
		scale += 0.08 * float32(inner)
	}
	rb := r0 * scale
	hit := int(2 * r0)
	hitOff := op.Offset(image.Pt(int(cx-r0), int(cy-r0))).Push(gtx.Ops)
	hg := gtx
	hg.Constraints = layout.Exact(image.Pt(hit, hit))
	r.mute.Layout(hg, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		return D{Size: image.Pt(hit, hit)}
	})
	hitOff.Pop()
	// Button face, drawn centred and scaled.
	d := int(2 * rb)
	st2 := op.Offset(image.Pt(int(cx)-d/2, int(cy)-d/2)).Push(gtx.Ops)
	circle(gtx, d, bg)
	in := d / 2
	off := (d - in) / 2
	st3 := op.Offset(image.Pt(off, off)).Push(gtx.Ops)
	a.icon(gtx, icon, unit.Dp(float32(in)/gtx.Metric.PxPerDp), fg)
	st3.Pop()
	st2.Pop()
	return D{Size: size}
}

// haloDisc draws a translucent disc with a thin brighter rim.
func haloDisc(gtx C, cx, cy, r float32, fill, rim color.NRGBA) {
	min := image.Pt(int(cx-r), int(cy-r))
	max := image.Pt(int(cx+r), int(cy+r))
	e := clip.Ellipse{Min: min, Max: max}
	paint.FillShape(gtx.Ops, fill, e.Op(gtx.Ops))
	w := float32(gtx.Dp(1.5))
	paint.FillShape(gtx.Ops, rim, clip.Stroke{Path: e.Path(gtx.Ops), Width: w}.Op())
}
