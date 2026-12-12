package ui

import (
	"fmt"
	"image"
	"image/color"

	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"

	"squadvoice/internal/engine"
)

// The Data usage card of the General page.

// formatRate shows a rate in kbit/s, or in Mbit/s from 1000.
func formatRate(kbps float64) string {
	if kbps >= 999.5 {
		return fmt.Sprintf("%.1f Mbit/s", kbps/1000)
	}
	return fmt.Sprintf("%.0f kbit/s", max(kbps, 0))
}

// formatBytesShort is formatBytes, shortened to fit a table cell.
func formatBytesShort(n uint64) string {
	if n < 50_000 {
		return "< 0.1 MB"
	}
	return formatBytes(n)
}

// dataRow is one line of the table: the rate and the session bytes of a
// category in each direction.
type dataRow struct {
	name             string
	upKbps, downKbps float64
	upB, downB       uint64
	emphasis, dimmed bool
}

// dataRows is the table of a data view: voice, screen share, music, total. The
// screen share and music rows are dimmed, and show dashes, until some video or
// music was sent or received.
func dataRows(d engine.DataView) []dataRow {
	return []dataRow{
		{name: "Voice", upKbps: d.VoiceUpKbps, downKbps: d.VoiceDownKbps, upB: d.VoiceUpBytes, downB: d.VoiceDownBytes},
		{name: "Screen share", upKbps: d.VideoUpKbps, downKbps: d.VideoDownKbps, upB: d.VideoUpBytes, downB: d.VideoDownBytes,
			dimmed: d.VideoUpBytes == 0 && d.VideoDownBytes == 0},
		{name: "Music", upKbps: d.MusicUpKbps, downKbps: d.MusicDownKbps, upB: d.MusicUpBytes, downB: d.MusicDownBytes,
			dimmed: d.MusicUpBytes == 0 && d.MusicDownBytes == 0},
		{name: "Total", upKbps: d.UpKbps, downKbps: d.DownKbps, upB: d.UpBytes, downB: d.DownBytes, emphasis: true},
	}
}

func (r dataRow) empty() bool { return r.dimmed }

func hline(gtx C, col color.NRGBA) D {
	w := gtx.Constraints.Max.X
	paint.FillShape(gtx.Ops, col, clip.Rect{Max: image.Pt(w, max(1, gtx.Dp(1)/2))}.Op())
	return D{Size: image.Pt(w, 1)}
}

// dataUsage is the card body: a small table in a room, a hint outside one.
func (a *App) dataUsage(gtx C, snap engine.Snapshot) D {
	if roomEnded(snap.Phase) {
		return a.sub(gtx, "Join or host a room to see how much data SquadVoice uses.")
	}
	const nowW, sessW = 100, 82
	cell := func(w float32, up, down string, col color.NRGBA, opts ...labelOpt) W {
		opts = append([]labelOpt{oneLine, endAlign}, opts...)
		return func(gtx C) D {
			px := gtx.Dp(unit.Dp(w))
			gtx.Constraints.Min.X, gtx.Constraints.Max.X = px, px
			if down == "" {
				return a.label(gtx, up, 12.5, col, opts...)
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.label(gtx, up, 12.5, col, opts...) }),
				layout.Rigid(func(gtx C) D { return a.label(gtx, down, 12.5, col, opts...) }),
			)
		}
	}
	head := func(gtx C) D {
		return layout.Flex{Alignment: layout.End}.Layout(gtx,
			layout.Flexed(1, func(gtx C) D { return D{Size: image.Pt(gtx.Constraints.Min.X, 0)} }),
			layout.Rigid(cell(nowW, "Now", "", colDim)),
			layout.Rigid(cell(sessW, "This session", "", colDim)),
		)
	}
	kids := []layout.FlexChild{layout.Rigid(head), layout.Rigid(sp(4).Layout)}
	for i, r := range dataRows(snap.Data) {
		r := r
		lab, val := colSub, colText
		var opts []labelOpt
		if r.emphasis {
			lab, opts = colText, []labelOpt{bold}
		}
		if r.dimmed {
			lab, val = colDim, colDim
		}
		nowUp, nowDown := "↑ "+formatRate(r.upKbps), "↓ "+formatRate(r.downKbps)
		sessUp, sessDown := "↑ "+formatBytesShort(r.upB), "↓ "+formatBytesShort(r.downB)
		if r.empty() {
			nowUp, nowDown, sessUp, sessDown = "—", "", "—", ""
		}
		if r.emphasis {
			kids = append(kids, layout.Rigid(sp(4).Layout))
		}
		kids = append(kids, layout.Rigid(func(gtx C) D {
			if i == 0 {
				return D{}
			}
			return hline(gtx, colLine)
		}), layout.Rigid(func(gtx C) D {
			return layout.Inset{Top: 7, Bottom: 7}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, func(gtx C) D { return a.label(gtx, r.name, 13.5, lab, append([]labelOpt{oneLine}, opts...)...) }),
					layout.Rigid(cell(nowW, nowUp, nowDown, val, opts...)),
					layout.Rigid(cell(sessW, sessUp, sessDown, val, opts...)),
				)
			})
		}))
	}
	kids = append(kids, layout.Rigid(func(gtx C) D {
		if !snap.Hosting {
			return D{}
		}
		return layout.Inset{Top: 4}.Layout(gtx, func(gtx C) D {
			return a.label(gtx, "As the host you also relay everyone's voice, screen and music to the others.", 12, colDim)
		})
	}))
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}
