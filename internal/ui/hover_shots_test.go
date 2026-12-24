package ui

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/gpu/headless"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

// TestHoverScreenshots renders the home screen with the mouse on its quiet
// buttons, which the other pictures do not show.
func TestHoverScreenshots(t *testing.T) {
	dir := os.Getenv("SQUADVOICE_SHOTS")
	if dir == "" {
		t.Skip("set SQUADVOICE_SHOTS=<dir> to render screenshots")
	}
	const w, h, scale = 420, 800, 1.5
	win, err := headless.NewWindow(w*scale, h*scale)
	if err != nil {
		t.Skipf("no headless GPU: %v", err)
	}
	defer win.Release()
	size := image.Pt(w*scale, h*scale)
	for _, target := range []struct {
		name string
		n    int
	}{{"addrelay", 0}, {"newroom", 0}, {"action", 1}, {"trail", 2}, {"gear", 0}} {
		a := roomsApp(nil, nil)
		f := &frames{w: w, h: h}
		f.frame(a)
		f.frame(a)
		at := middle(placedOn(f).marks[target.name][target.n]).Div(2)

		var r input.Router
		var ops op.Ops
		for range 4 {
			ops.Reset()
			gtx := layout.Context{
				Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: scale, PxPerSp: scale},
				Constraints: layout.Exact(size), Source: r.Source(),
			}
			a.Layout(gtx)
			r.Frame(&ops)
			r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(float32(at.X)*scale, float32(at.Y)*scale)})
		}
		if err := win.Frame(&ops); err != nil {
			t.Fatal(err)
		}
		img := image.NewRGBA(image.Rectangle{Max: size})
		if err := win.Screenshot(img); err != nil {
			t.Fatal(err)
		}
		out, err := os.Create(filepath.Join(dir, "hover-"+target.name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(out, img); err != nil {
			t.Fatal(err)
		}
		out.Close()
	}
}
