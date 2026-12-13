package ui

import (
	"image"
	"image/color"
	"math"
	"strings"
	"sync"
	"time"

	"gioui.org/app"
	"gioui.org/f32"
	"gioui.org/gesture"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/io/system"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"

	"squadvoice/internal/engine"
	"squadvoice/internal/share"
)

// Viewer windows: one separate Gio window per watched sharer. Each runs its
// own event loop goroutine with its own theme (a text shaper must not be
// shared between goroutines).

// viewerSet tracks the open viewer windows.
type viewerSet struct {
	mu      sync.Mutex
	wins    map[uint8]*viewerWin
	pending map[uint8]bool
}

func (s *viewerSet) has(uid uint8) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.wins[uid] != nil || s.pending[uid]
}

func (s *viewerSet) get(uid uint8) *viewerWin {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.wins[uid]
}

func (s *viewerSet) invalidateAll() {
	s.mu.Lock()
	ws := make([]*viewerWin, 0, len(s.wins))
	for _, v := range s.wins {
		ws = append(ws, v)
	}
	s.mu.Unlock()
	for _, v := range ws {
		v.invalidate()
	}
}

// closeAll closes every viewer window (leaving the room).
func (s *viewerSet) closeAll() {
	s.mu.Lock()
	ws := make([]*viewerWin, 0, len(s.wins))
	for _, v := range s.wins {
		ws = append(ws, v)
	}
	s.mu.Unlock()
	for _, v := range ws {
		v.close()
	}
}

// openViewer starts watching uid and opens its window (or brings the open one
// forward).
func (a *App) openViewer(uid uint8, name string) {
	vs := &a.viewers
	vs.mu.Lock()
	if v := vs.wins[uid]; v != nil {
		vs.mu.Unlock()
		v.raise()
		return
	}
	if vs.pending[uid] {
		vs.mu.Unlock()
		return
	}
	if vs.pending == nil {
		vs.pending = map[uint8]bool{}
	}
	vs.pending[uid] = true
	vs.mu.Unlock()
	go func() {
		err := a.be.Watch(uid, true)
		vs.mu.Lock()
		delete(vs.pending, uid)
		if err != nil {
			vs.mu.Unlock()
			a.report(err)
			return
		}
		v := newViewerWin(a, uid, name)
		if vs.wins == nil {
			vs.wins = map[uint8]*viewerWin{}
		}
		vs.wins[uid] = v
		vs.mu.Unlock()
		a.invalidate()
		v.run()
	}()
}

// resumeHub carries out what the engine asks after an update restart: the
// shares the user watched before open again (the engine already watches them,
// so this only adds the windows), and the short messages are shown.
func (a *App) resumeHub() {
	for _, ev := range a.be.TakeResumeEvents() {
		switch ev.Kind {
		case engine.ResumeViewer:
			a.openViewer(ev.UID, ev.Name)
		case engine.ResumeToast:
			// Several can follow each other (share, music): keep them together.
			msg := ev.Text
			if cur := a.currentToast(); cur != "" && strings.HasSuffix(cur, "resumed") {
				msg = cur + ". " + msg
			}
			a.showToast(msg)
		}
	}
}

// closeViewer closes the window of uid and stops watching.
func (a *App) closeViewer(uid uint8) {
	if v := a.viewers.get(uid); v != nil {
		v.close()
		return
	}
	go func() { _ = a.be.Watch(uid, false) }()
}

// toggleWatch is the click on a roster chip.
func (a *App) toggleWatch(uid uint8, name string, watching bool) {
	if watching || a.viewers.has(uid) {
		a.closeViewer(uid)
		return
	}
	a.openViewer(uid, name)
}

// viewerWin is one viewer window.
type viewerWin struct {
	app  *App // for the backend
	ui   *App // drawing helpers with this window's own theme
	be   Backend
	uid  uint8
	name string

	w *app.Window

	// Used on the window's goroutine only.
	fullscreen bool
	size       image.Point
	gen        uint64
	img        paint.ImageOp
	pic        image.Point
	hasPic     bool
	hide       autoHide
	end        endClock
	click      gesture.Click
	fsBtn      widget.Clickable
	closeBtn   widget.Clickable
	// Sound of the share: the speaker button (mute) and the volume slider (0-200%).
	muteBtn widget.Clickable
	vol     widget.Float
}

func newViewerWin(a *App, uid uint8, name string) *viewerWin {
	v := &viewerWin{app: a, be: a.be, uid: uid, name: name}
	v.ui = &App{th: newTheme()}
	v.hide.touch(time.Now())
	return v
}

func (v *viewerWin) title() string { return v.name + " — screen" }

// run is the window's event loop. It returns when the window is destroyed.
func (v *viewerWin) run() {
	w := new(app.Window)
	w.Option(app.Title(v.title()), app.Size(unit.Dp(960), unit.Dp(600)), app.MinSize(unit.Dp(320), unit.Dp(200)))
	v.w = w
	defer func() {
		vs := &v.app.viewers
		vs.mu.Lock()
		if vs.wins[v.uid] == v {
			delete(vs.wins, v.uid)
		}
		vs.mu.Unlock()
		_ = v.be.Watch(v.uid, false)
		v.app.invalidate()
	}()
	var ops op.Ops
	var hwnd uintptr
	for {
		switch e := w.Event().(type) {
		case app.DestroyEvent:
			v.app.capt.forget(hwnd)
			return
		case app.ConfigEvent:
			v.fullscreen = e.Config.Mode == app.Fullscreen
		case app.FrameEvent:
			gtx := app.NewContext(&ops, e)
			v.layout(gtx)
			e.Frame(gtx.Ops)
		default:
			if h, ok := viewHandle(e); ok && h != 0 {
				hwnd = h
				go v.app.captureWindow(h)
			}
		}
	}
}

func (v *viewerWin) invalidate() {
	if w := v.w; w != nil {
		w.Invalidate()
	}
}

func (v *viewerWin) close() {
	if w := v.w; w != nil {
		w.Perform(system.ActionClose)
	}
}

func (v *viewerWin) raise() {
	if w := v.w; w != nil {
		w.Perform(system.ActionRaise)
	}
}

func (v *viewerWin) setFullscreen(on bool) {
	if v.w == nil {
		v.fullscreen = on
		return
	}
	if on {
		v.w.Option(app.Fullscreen.Option())
	} else {
		v.w.Option(app.Windowed.Option())
	}
	v.fullscreen = on
}

// input handles keys, double clicks, the overlay buttons and mouse activity.
func (v *viewerWin) input(gtx C, av engine.ShareAudioView) {
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameF11}, key.Filter{Name: key.NameEscape},
			pointer.Filter{Target: v, Kinds: pointer.Move | pointer.Press | pointer.Drag | pointer.Enter | pointer.Scroll,
				ScrollY: pointer.ScrollRange{Min: -1 << 20, Max: 1 << 20}})
		if !ok {
			break
		}
		switch e := ev.(type) {
		case key.Event:
			if e.State != key.Press {
				break
			}
			if e.Name == key.NameF11 {
				v.setFullscreen(!v.fullscreen)
			} else if e.Name == key.NameEscape && v.fullscreen {
				v.setFullscreen(false)
			}
			v.hide.touch(gtx.Now)
		case pointer.Event:
			v.hide.touch(gtx.Now)
		}
	}
	for {
		e, ok := v.click.Update(gtx.Source)
		if !ok {
			break
		}
		if e.Kind == gesture.KindClick && e.NumClicks >= 2 {
			v.setFullscreen(!v.fullscreen)
		}
	}
	if v.fsBtn.Clicked(gtx) {
		v.setFullscreen(!v.fullscreen)
	}
	if v.closeBtn.Clicked(gtx) {
		v.close()
	}
	v.audioInput(gtx, av)
}

var black = color.NRGBA{A: 0xff}

// layout draws one frame of the viewer window.
func (v *viewerWin) layout(gtx C) D {
	size := gtx.Constraints.Max
	gtx.Constraints.Min = image.Point{} // overlays take their natural size
	av := v.be.ShareAudio(v.uid)
	v.input(gtx, av)
	if size != v.size && size.X > 0 && size.Y > 0 {
		v.size = size
		v.be.SetViewerSize(v.uid, size.X, size.Y)
	}

	// One VideoFrame call per redraw; a new picture is uploaded only when the
	// generation changed.
	img, st, gen := v.be.VideoFrame(v.uid)
	if img != nil && (gen != v.gen || !v.hasPic) {
		v.img = paint.NewImageOp(img)
		v.pic = img.Bounds().Size()
		v.hasPic = true
	}
	v.gen = gen

	paint.FillShape(gtx.Ops, black, clip.Rect{Max: size}.Op())
	if v.hasPic {
		v.drawPicture(gtx, size)
	}

	txt, dimPic := viewerText(st.State)
	if dimPic && v.hasPic {
		paint.FillShape(gtx.Ops, color.NRGBA{A: 0x99}, clip.Rect{Max: size}.Op())
	}
	full := gtx
	full.Constraints.Min = size
	if txt != "" {
		layout.Center.Layout(full, func(gtx C) D {
			return v.ui.label(gtx, txt, 20, rgb(0xf2f4f7), bold, center)
		})
	}
	if st.State == share.ViewerPoor {
		layout.S.Layout(full, func(gtx C) D {
			gtx.Constraints.Min.X = 0
			return layout.Inset{Bottom: 18}.Layout(gtx, func(gtx C) D {
				return panel(gtx, color.NRGBA{R: 0x1a, G: 0x12, B: 0x04, A: 0xd8}, 10, 0, func(gtx C) D {
					return layout.Inset{Left: 12, Right: 12, Top: 6, Bottom: 6}.Layout(gtx, func(gtx C) D {
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(func(gtx C) D { return v.ui.icon(gtx, icWarning, 16, colWarn) }),
							layout.Rigid(spx(6).Layout),
							layout.Rigid(func(gtx C) D { return v.ui.label(gtx, "Poor connection", 13, colWarn, bold, oneLine) }),
						)
					})
				})
			})
		})
	}

	// The share ended: tell the engine once, close after 3 s.
	first, closeNow := v.end.update(st.State == share.ViewerEnded, gtx.Now)
	if first {
		go func() { _ = v.be.Watch(v.uid, false) }()
	}
	if closeNow {
		v.close()
	} else if rem := v.end.remaining(gtx.Now); rem > 0 {
		gtx.Execute(op.InvalidateCmd{At: gtx.Now.Add(rem + 20*time.Millisecond)})
	}

	// Click area for double-clicks (below the overlay).
	{
		a := clip.Rect{Max: size}.Push(gtx.Ops)
		v.click.Add(gtx.Ops)
		a.Pop()
	}
	if v.hide.visible(gtx.Now) {
		v.topBar(gtx, st, av)
		gtx.Execute(op.InvalidateCmd{At: gtx.Now.Add(v.hide.remaining(gtx.Now) + 20*time.Millisecond)})
	}

	// Mouse activity over the whole window; events also reach what is below.
	pass := pointer.PassOp{}.Push(gtx.Ops)
	area := clip.Rect{Max: size}.Push(gtx.Ops)
	event.Op(gtx.Ops, v)
	area.Pop()
	pass.Pop()
	return D{Size: size}
}

// drawPicture draws the current picture letterboxed in the window.
func (v *viewerWin) drawPicture(gtx C, size image.Point) {
	r := letterbox(size, v.pic)
	if r.Empty() {
		return
	}
	sx := float32(r.Dx()) / float32(v.pic.X)
	sy := float32(r.Dy()) / float32(v.pic.Y)
	tr := op.Affine(f32.Affine2D{}.Scale(f32.Pt(0, 0), f32.Pt(sx, sy)).Offset(f32.Pt(float32(r.Min.X), float32(r.Min.Y)))).Push(gtx.Ops)
	cl := clip.Rect{Max: v.pic}.Push(gtx.Ops)
	v.img.Add(gtx.Ops)
	paint.PaintOp{}.Add(gtx.Ops)
	cl.Pop()
	tr.Pop()
}

// audioInput handles the speaker button and the volume slider: the volume and the
// mute are kept for this sharer by the engine and only touch this share.
func (v *viewerWin) audioInput(gtx C, av engine.ShareAudioView) {
	if v.muteBtn.Clicked(gtx) {
		v.be.SetShareMuted(v.uid, !av.Muted)
	}
	if v.vol.Update(gtx) {
		pct := int(math.Round(float64(v.vol.Value) * 200))
		if pct >= 96 && pct <= 104 {
			pct = 100
		}
		v.be.SetShareVolume(v.uid, pct)
		v.vol.Value = float32(pct) / 200
		// Moving the slider of a muted sound unmutes it, like a mixer does.
		if av.Muted && pct > 0 {
			v.be.SetShareMuted(v.uid, false)
		}
	} else if !v.vol.Dragging() {
		v.vol.Value = float32(av.Percent) / 200
	}
}

// Sizes of the sound controls of the top bar, in dp.
const (
	soundSliderDp  = 96
	soundLabelDp   = 44
	soundWideBarDp = 560 // the percentage is shown from this window width on
)

// soundControls is the speaker button (mute) and the volume slider of the top
// bar; there is nothing when the share has no sound. barW is the bar width in
// pixels.
func (v *viewerWin) soundControls(gtx C, av engine.ShareAudioView, barW int) D {
	if !av.Present {
		return D{}
	}
	ic, col := icVolumeUp, colText
	if av.Muted || av.Percent == 0 {
		ic, col = icVolumeOff, colWarn
	}
	wide := barW >= gtx.Dp(soundWideBarDp)
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return v.ui.iconButton(gtx, &v.muteBtn, ic, col, 38) }),
		layout.Rigid(func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Dp(soundSliderDp)
			gtx.Constraints.Max.X = gtx.Dp(soundSliderDp)
			if av.Muted {
				return v.ui.slider(gtx, &v.vol, colDim)
			}
			return v.ui.slider(gtx, &v.vol, colAccent)
		}),
		layout.Rigid(func(gtx C) D {
			if !wide {
				return layout.Spacer{Width: 8}.Layout(gtx)
			}
			return layout.Inset{Left: 8, Right: 8}.Layout(gtx, func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Dp(soundLabelDp - 16)
				return v.ui.label(gtx, strconvI(int(math.Round(float64(v.vol.Value)*200)))+"%", 13, colText, oneLine)
			})
		}),
	)
}

// topBar is the overlay shown while the mouse moves: name, picture
// information, fullscreen and close.
func (v *viewerWin) topBar(gtx C, st share.ViewerStats, av engine.ShareAudioView) {
	ic := icFullscreen
	if v.fullscreen {
		ic = icFullscreenExit
	}
	info := statLine(st.W, st.H, st.FPS, st.Kbps)
	size := gtx.Constraints.Max.X
	m := op.Record(gtx.Ops)
	dims := layout.Inset{Left: 14, Right: 6, Top: 4, Bottom: 4}.Layout(gtx, func(gtx C) D {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return v.ui.icon(gtx, icScreen, 18, colSub) }),
			layout.Rigid(spx(8).Layout),
			layout.Flexed(1, func(gtx C) D {
				return layout.Flex{Alignment: layout.Baseline}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return v.ui.label(gtx, ltr(v.name), 14, rgb(0xf2f4f7), bold, oneLine) }),
					layout.Rigid(func(gtx C) D {
						if info == "" {
							return D{}
						}
						return layout.Inset{Left: 12}.Layout(gtx, func(gtx C) D { return v.ui.label(gtx, info, 12.5, colSub, oneLine) })
					}),
				)
			}),
			layout.Rigid(func(gtx C) D { return v.soundControls(gtx, av, size) }),
			layout.Rigid(func(gtx C) D { return v.ui.iconButton(gtx, &v.fsBtn, ic, colText, 38) }),
			layout.Rigid(func(gtx C) D { return v.ui.iconButton(gtx, &v.closeBtn, icClose, colText, 38) }),
		)
	})
	call := m.Stop()
	paint.FillShape(gtx.Ops, color.NRGBA{R: 0x08, G: 0x0a, B: 0x0d, A: 0xcc}, clip.Rect{Max: dims.Size}.Op())
	call.Add(gtx.Ops)
}
