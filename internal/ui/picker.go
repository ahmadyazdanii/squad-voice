package ui

import (
	"image"
	"image/color"
	"sync"

	"gioui.org/f32"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"

	"squadvoice/internal/engine"
)

// The source picker's grid of cards with previews.

const (
	thumbMaxW, thumbMaxH = 320, 180
	iconPx               = 64
	thumbWorkers         = 4
)

// thumb is the preview of one source: a picture, or failing that the icon of
// its program. Both are RGBA pictures held in memory only while the picker is
// open. Entries are never changed after they are stored.
type thumb struct {
	img, icon *image.RGBA
}

// opCache keeps the GPU-side image of a picture between frames.
type opCache struct {
	src *image.RGBA
	op  paint.ImageOp
}

// loadThumbs makes the previews of list in the background: displays first
// (quick), then windows, with a few workers. A window whose capture fails,
// times out or is blank gets its program icon instead. Results of an older
// generation (the list was refreshed or the picker closed) are dropped.
func (a *App) loadThumbs(list []engine.ShareSource, gen uint64) {
	order := make([]engine.ShareSource, 0, len(list))
	for _, s := range list {
		if !s.Window {
			order = append(order, s)
		}
	}
	for _, s := range list {
		if s.Window {
			order = append(order, s)
		}
	}
	jobs := make(chan engine.ShareSource)
	var wg sync.WaitGroup
	for i := 0; i < thumbWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for s := range jobs {
				if !a.thumbCurrent(gen) {
					continue
				}
				t := &thumb{}
				if img, err := a.be.ShareThumbnail(s.ID, thumbMaxW, thumbMaxH); err == nil && img != nil {
					t.img = img
				} else if s.Window {
					if ic, err := a.be.ShareIcon(s.ID, iconPx); err == nil {
						t.icon = ic
					}
				}
				a.mu.Lock()
				if a.share.thumbGen == gen && a.share.thumbs != nil {
					a.share.thumbs[s.ID] = t
				}
				a.mu.Unlock()
				a.invalidate()
			}
		}()
	}
	go func() {
		for _, s := range order {
			jobs <- s
		}
		close(jobs)
		wg.Wait()
	}()
}

func (a *App) thumbCurrent(gen uint64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.share.thumbGen == gen && a.share.thumbs != nil
}

// pruneThumbs drops all previews once the picker is not on screen.
func (a *App) pruneThumbs() {
	sh := &a.share
	if sh.sheet == sheetPicker {
		return
	}
	a.mu.Lock()
	if sh.thumbs != nil {
		sh.thumbs, sh.thumbGen = nil, sh.thumbGen+1
	}
	a.mu.Unlock()
	sh.ops = nil
}

// imageOp returns the GPU image of a picture, kept for the next frames.
func (sh *shareUI) imageOp(id string, img *image.RGBA) paint.ImageOp {
	if c, ok := sh.ops[id]; ok && c.src == img {
		return c.op
	}
	if sh.ops == nil {
		sh.ops = map[string]opCache{}
	}
	c := opCache{src: img, op: paint.NewImageOp(img)}
	sh.ops[id] = c
	return c.op
}

// sourceGrid lays out the cards, two to a row.
func (a *App) sourceGrid(gtx C, list []engine.ShareSource, sel string) D {
	sh := &a.share
	a.mu.Lock()
	th := sh.thumbs
	a.mu.Unlock()
	sh.list.Axis = layout.Vertical
	rows := (len(list) + 1) / 2
	return sh.list.Layout(gtx, rows, func(gtx C, r int) D {
		card := func(i int) layout.FlexChild {
			if i >= len(list) {
				return layout.Flexed(1, func(gtx C) D { return D{Size: image.Pt(gtx.Constraints.Max.X, 0)} })
			}
			return layout.Flexed(1, func(gtx C) D {
				a.mu.Lock()
				t := th[list[i].ID]
				a.mu.Unlock()
				return a.sourceCard(gtx, &sh.rows[i], list[i], t, list[i].ID == sel)
			})
		}
		return layout.Inset{Bottom: 8}.Layout(gtx, func(gtx C) D {
			return layout.Flex{}.Layout(gtx, card(2*r), layout.Rigid(spx(8).Layout), card(2*r+1))
		})
	})
}

var thumbTile = rgb(0x0b0d10)

// sourceCard is one window or screen: preview on top, name, and a muted line.
// th is nil while the preview is still being made.
func (a *App) sourceCard(gtx C, click *widget.Clickable, src engine.ShareSource, th *thumb, selected bool) D {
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
		return outlined(gtx, bg, border, 12, 7, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.thumbView(gtx, src, th, selected) }),
				layout.Rigid(sp(7).Layout),
				layout.Rigid(func(gtx C) D {
					return layout.Inset{Left: 3, Right: 3}.Layout(gtx, func(gtx C) D {
						return a.label(gtx, ltr(sourceTitle(src)), 13, colText, bold, oneLine)
					})
				}),
				layout.Rigid(func(gtx C) D {
					d := sourceDetail(src)
					return layout.Inset{Left: 3, Right: 3, Bottom: 2}.Layout(gtx, func(gtx C) D {
						return a.label(gtx, ltr(d), 11.5, colSub, oneLine)
					})
				}),
			)
		})
	})
}

// thumbView draws the 16:9 preview tile: the picture letterboxed on a dark
// tile with rounded corners, or the program icon, or a plain glyph.
func (a *App) thumbView(gtx C, src engine.ShareSource, th *thumb, selected bool) D {
	sh := &a.share
	w := gtx.Constraints.Max.X
	size := image.Pt(w, w*9/16)
	defer clip.UniformRRect(image.Rectangle{Max: size}, gtx.Dp(8)).Push(gtx.Ops).Pop()
	paint.Fill(gtx.Ops, thumbTile)
	glyph := func(ic iconID, dp float32, col color.NRGBA) {
		px := gtx.Dp(unit.Dp(dp))
		st := op.Offset(image.Pt((size.X-px)/2, (size.Y-px)/2)).Push(gtx.Ops)
		a.icon(gtx, ic, unit.Dp(dp), col)
		st.Pop()
	}
	blit := func(img *image.RGBA, r image.Rectangle, kind string) {
		b := img.Bounds()
		sx, sy := float32(r.Dx())/float32(b.Dx()), float32(r.Dy())/float32(b.Dy())
		c := clip.Rect(r).Push(gtx.Ops)
		tr := op.Affine(f32.Affine2D{}.Scale(f32.Pt(0, 0), f32.Pt(sx, sy)).Offset(f32.Pt(float32(r.Min.X), float32(r.Min.Y)))).Push(gtx.Ops)
		sh.imageOp(src.ID+kind, img).Add(gtx.Ops)
		paint.PaintOp{}.Add(gtx.Ops)
		tr.Pop()
		c.Pop()
	}
	fallback := icScreen
	if src.Window {
		fallback = icFullscreen
	}
	switch {
	case th == nil:
		glyph(icScreen, 26, mix(thumbTile, colLine, 0.8)) // still being made
	case th.img != nil:
		b := th.img.Bounds()
		blit(th.img, letterbox(size, image.Pt(b.Dx(), b.Dy())), "img")
	case th.icon != nil:
		px := gtx.Dp(44)
		r := image.Rect((size.X-px)/2, (size.Y-px)/2, (size.X+px)/2, (size.Y+px)/2)
		blit(th.icon, r, "icon")
	default:
		glyph(fallback, 28, colDim)
	}
	if selected {
		d := gtx.Dp(20)
		st := op.Offset(image.Pt(size.X-d-gtx.Dp(6), gtx.Dp(6))).Push(gtx.Ops)
		circle(gtx, d, colAccent)
		in := gtx.Dp(14)
		st2 := op.Offset(image.Pt((d-in)/2, (d-in)/2)).Push(gtx.Ops)
		a.icon(gtx, icCheck, unit.Dp(float32(in)/gtx.Metric.PxPerDp), rgb(0xffffff))
		st2.Pop()
		st.Pop()
	}
	return D{Size: size}
}
