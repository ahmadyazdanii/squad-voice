package ui

import (
	"image"
	"image/color"
	"os"
	"path/filepath"
	"sync"

	"gioui.org/font"
	"gioui.org/font/gofont"
	"gioui.org/font/opentype"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"golang.org/x/exp/shiny/materialdesign/icons"
)

type (
	C = layout.Context
	D = layout.Dimensions
	W = layout.Widget
)

// Palette.
var (
	colBg     = rgb(0x111317)
	colPanel  = rgb(0x1a1d23)
	colPanel2 = rgb(0x242831)
	colLine   = rgb(0x2f343e)
	colText   = rgb(0xe8eaed)
	colSub    = rgb(0x9aa3b2)
	colDim    = rgb(0x6b7380)
	colAccent = rgb(0x4c8dff)
	colGood   = rgb(0x3dd68c)
	colWarn   = rgb(0xf2b84b)
	colBad    = rgb(0xf0647a)
	colScrim  = color.NRGBA{A: 0xb0}
)

func rgb(c uint32) color.NRGBA {
	return color.NRGBA{R: uint8(c >> 16), G: uint8(c >> 8), B: uint8(c), A: 0xff}
}

func withAlpha(c color.NRGBA, a uint8) color.NRGBA {
	c.A = a
	return c
}

var (
	facesOnce sync.Once
	sysFaces  []font.FontFace
)

// systemFaces parses the Windows fonts once. The parsed faces are read-only
// and shared by every window; each window builds its own text shaper from
// them, because a shaper must not be used from two goroutines.
func systemFaces() []font.FontFace {
	facesOnce.Do(func() {
		dir := filepath.Join(os.Getenv("SystemRoot"), "Fonts")
		if os.Getenv("SystemRoot") == "" {
			dir = `C:\Windows\Fonts`
		}
		for _, f := range []string{"segoeui.ttf", "segoeuib.ttf", "tahoma.ttf", "tahomabd.ttf", "seguisym.ttf"} {
			data, err := os.ReadFile(filepath.Join(dir, f))
			if err != nil {
				continue
			}
			if fs, err := opentype.ParseCollection(data); err == nil {
				sysFaces = append(sysFaces, fs...)
			}
		}
	})
	return sysFaces
}

// newTheme builds the Material theme with a dark palette and a font
// collection that covers Latin and Arabic-script (Persian) text. Fonts come
// from the Windows font folder; the bundled Go fonts are the fallback.
func newTheme() *material.Theme {
	th := material.NewTheme()
	th.Palette = material.Palette{Bg: colBg, Fg: colText, ContrastBg: colAccent, ContrastFg: rgb(0xffffff)}
	th.TextSize = 15
	faces := append([]font.FontFace(nil), systemFaces()...)
	if len(faces) > 0 {
		th.Face = faces[0].Font.Typeface
	}
	faces = append(faces, gofont.Collection()...)
	th.Shaper = text.NewShaper(text.NoSystemFonts(), text.WithCollection(faces))
	return th
}

// rrect fills a rounded rectangle of the given size.
func rrect(gtx C, size image.Point, radius int, col color.NRGBA) {
	paint.FillShape(gtx.Ops, col, clip.UniformRRect(image.Rectangle{Max: size}, radius).Op(gtx.Ops))
}

func circle(gtx C, d int, col color.NRGBA) {
	paint.FillShape(gtx.Ops, col, clip.Ellipse{Max: image.Pt(d, d)}.Op(gtx.Ops))
}

// panel lays out w on a rounded background.
func panel(gtx C, bg color.NRGBA, radius, pad unit.Dp, w W) D {
	m := op.Record(gtx.Ops)
	dims := layout.UniformInset(pad).Layout(gtx, w)
	call := m.Stop()
	rrect(gtx, dims.Size, gtx.Dp(radius), bg)
	call.Add(gtx.Ops)
	return dims
}

// outlined is panel with a 1 dp border.
func outlined(gtx C, bg, border color.NRGBA, radius, pad unit.Dp, w W) D {
	m := op.Record(gtx.Ops)
	dims := layout.UniformInset(pad).Layout(gtx, w)
	call := m.Stop()
	r := gtx.Dp(radius)
	rrect(gtx, dims.Size, r, border)
	in := image.Rectangle{Min: image.Pt(1, 1), Max: dims.Size.Sub(image.Pt(1, 1))}
	paint.FillShape(gtx.Ops, bg, clip.UniformRRect(in, max(r-1, 0)).Op(gtx.Ops))
	call.Add(gtx.Ops)
	return dims
}

type labelOpt func(*material.LabelStyle)

func bold(l *material.LabelStyle)     { l.Font.Weight = font.Bold }
func oneLine(l *material.LabelStyle)  { l.MaxLines = 1 }
func center(l *material.LabelStyle)   { l.Alignment = text.Middle }
func endAlign(l *material.LabelStyle) { l.Alignment = text.End }

// mono sets the monospaced face (Go Mono, bundled), for codes people read aloud.
func mono(l *material.LabelStyle) { l.Font.Typeface = "Go Mono" }

func (a *App) label(gtx C, txt string, size unit.Sp, col color.NRGBA, opts ...labelOpt) D {
	l := material.Label(a.th, size, txt)
	l.Color = col
	for _, o := range opts {
		o(&l)
	}
	return l.Layout(gtx)
}

func (a *App) h1(gtx C, txt string) D   { return a.label(gtx, txt, 22, colText, bold) }
func (a *App) body(gtx C, txt string) D { return a.label(gtx, txt, 14, colText) }
func (a *App) sub(gtx C, txt string) D  { return a.label(gtx, txt, 12.5, colSub) }

func sp(dp float32) layout.Spacer  { return layout.Spacer{Height: unit.Dp(dp)} }
func spx(dp float32) layout.Spacer { return layout.Spacer{Width: unit.Dp(dp)} }

// iconID names an icon in the shiny material set.
type iconID int

const (
	icMic iconID = iota
	icMicOff
	icHeadset
	icSettings
	icCallEnd
	icCopy
	icPaste
	icClose
	icDelete
	icLock
	icLockOpen
	icBack
	icExpandMore
	icExpandLess
	icStar
	icVolumeOff
	icVolumeUp
	icWarning
	icError
	icCheck
	icAdd
	icRemove
	icPerson
	icShield
	icBlock
	icLink
	icInfo
	icScreen
	icEye
	icFullscreen
	icFullscreenExit
	icPause
	icPlay
	icRefresh
	icTune
	icKeyboard
	icRouter
	icMusic
	icSkipNext
	icSkipPrev
	icStop
	icCrown // drawn by hand, see icons.go
	icMore  // three dots, drawn by hand
	icChevronRight
	icSearch
	icChart
	icEdit
	icComputer
)

var iconData = map[iconID][]byte{
	icMic: icons.AVMic, icMicOff: icons.AVMicOff, icHeadset: icons.HardwareHeadset,
	icSettings: icons.ActionSettings, icCallEnd: icons.CommunicationCallEnd,
	icCopy: icons.ContentContentCopy, icPaste: icons.ContentContentPaste,
	icClose: icons.NavigationClose, icDelete: icons.ActionDelete, icLock: icons.ActionLock,
	icLockOpen: icons.ActionLockOpen, icBack: icons.NavigationArrowBack,
	icExpandMore: icons.NavigationExpandMore, icExpandLess: icons.NavigationExpandLess,
	icStar: icons.ActionGrade, icVolumeOff: icons.AVVolumeOff, icVolumeUp: icons.AVVolumeUp,
	icWarning: icons.AlertWarning, icError: icons.AlertError, icCheck: icons.ActionDone,
	icAdd: icons.ContentAdd, icRemove: icons.ContentRemove, icPerson: icons.SocialPerson,
	icShield: icons.ActionVerifiedUser, icBlock: icons.ContentBlock, icLink: icons.ContentLink,
	icInfo: icons.ActionInfo, icScreen: icons.CommunicationScreenShare, icEye: icons.ActionVisibility,
	icFullscreen: icons.NavigationFullscreen, icFullscreenExit: icons.NavigationFullscreenExit,
	icPause: icons.AVPause, icPlay: icons.AVPlayArrow, icRefresh: icons.NavigationRefresh,
	icTune: icons.ImageTune, icKeyboard: icons.HardwareKeyboard, icRouter: icons.HardwareRouter,
	icMusic: icons.ImageMusicNote, icSkipNext: icons.AVSkipNext, icSkipPrev: icons.AVSkipPrevious, icStop: icons.AVStop,
	icChevronRight: icons.NavigationChevronRight, icSearch: icons.ActionSearch, icChart: icons.EditorShowChart,
	icEdit: icons.ImageEdit, icComputer: icons.HardwareComputer,
}

type iconKey struct {
	id   iconID
	size int
	col  color.NRGBA
}

// icon draws an icon at size dp. widget.Icon caches its raster per size and
// color, so one instance is kept per combination.
func (a *App) icon(gtx C, id iconID, size unit.Dp, col color.NRGBA) D {
	px := gtx.Dp(size)
	if draw := handIcons[id]; draw != nil {
		draw(gtx, float32(px)/24, col)
		return D{Size: image.Pt(px, px)}
	}
	k := iconKey{id, px, col}
	ic := a.icons[k]
	if ic == nil {
		ic, _ = widget.NewIcon(iconData[id])
		if a.icons == nil {
			a.icons = map[iconKey]*widget.Icon{}
		}
		a.icons[k] = ic
	}
	gtx.Constraints = layout.Exact(image.Pt(px, px))
	return ic.Layout(gtx, col)
}

// slash draws a diagonal strike through a square of the given pixel size.
func slash(gtx C, px int, col color.NRGBA, width float32) {
	var p clip.Path
	p.Begin(gtx.Ops)
	f := float32(px)
	p.MoveTo(f32pt(f*0.2, f*0.2))
	p.LineTo(f32pt(f*0.82, f*0.82))
	paint.FillShape(gtx.Ops, col, clip.Stroke{Path: p.End(), Width: width}.Op())
}

// fill paints the whole constraint area.
func fill(gtx C, col color.NRGBA) {
	paint.FillShape(gtx.Ops, col, clip.Rect{Max: gtx.Constraints.Max}.Op())
}

// ltr forces a left-to-right paragraph so that a name in Arabic script is
// shown from the left edge like the rest of the layout, instead of flipping to
// the right. The mark itself is invisible.
func ltr(s string) string { return "\u200e" + s }
