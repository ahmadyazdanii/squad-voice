package tray

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func iconName(ic Icon) string {
	n := ic.Kind.String()
	if ic.Sharing {
		n += "+sharing"
	}
	return n
}

func TestComposeAllStates(t *testing.T) {
	for _, size := range IconSizes {
		base, err := baseIcon(size)
		if err != nil {
			t.Fatalf("base %d: %v", size, err)
		}
		for _, ic := range AllIcons() {
			im, err := ComposeIcon(ic, size)
			if err != nil {
				t.Fatalf("%s %d: %v", iconName(ic), size, err)
			}
			if im.Bounds().Dx() != size || im.Bounds().Dy() != size {
				t.Fatalf("%s: size %v", iconName(ic), im.Bounds())
			}
			opaque := 0
			for i := 3; i < len(im.Pix); i += 4 {
				if im.Pix[i] != 0 {
					opaque++
				}
			}
			if opaque < size*size/3 {
				t.Errorf("%s %d: only %d visible pixels", iconName(ic), size, opaque)
			}
			if ic.Kind == IconHome {
				continue
			}
			// The badge corner (bottom right quarter) must differ from the base.
			diff := 0
			for y := size / 2; y < size; y++ {
				for x := size / 2; x < size; x++ {
					if im.NRGBAAt(x, y) != base.NRGBAAt(x, y) {
						diff++
					}
				}
			}
			if ic.Kind == IconTalking && !ic.Sharing {
				// talking also draws a ring; the corner still has the dot
			}
			if diff < size/2 {
				t.Errorf("%s %d: badge corner differs in only %d pixels", iconName(ic), size, diff)
			}
			if ic.Sharing {
				d := 0
				for y := 0; y < size/3; y++ {
					for x := 0; x < size/3; x++ {
						if im.NRGBAAt(x, y) != base.NRGBAAt(x, y) {
							d++
						}
					}
				}
				if d < 4 {
					t.Errorf("%s %d: no sharing dot at the top left", iconName(ic), size)
				}
			}
		}
	}
}

// Every state must look different from every other one at every size.
func TestIconsDistinct(t *testing.T) {
	for _, size := range IconSizes {
		seen := map[string]string{}
		for _, ic := range AllIcons() {
			im, err := ComposeIcon(ic, size)
			if err != nil {
				t.Fatal(err)
			}
			k := string(im.Pix)
			if o, dup := seen[k]; dup {
				t.Errorf("%d px: %s and %s are identical", size, iconName(ic), o)
			}
			seen[k] = iconName(ic)
		}
	}
}

func TestPickIconSize(t *testing.T) {
	cases := map[int]int{0: 16, 15: 16, 16: 16, 18: 20, 19: 20, 20: 20, 22: 24, 24: 24, 28: 32, 32: 32, 40: 32, 64: 32}
	for in, want := range cases {
		if got := pickIconSize(in); got != want {
			t.Errorf("pickIconSize(%d) = %d, want %d", in, got, want)
		}
	}
}

// SQUADVOICE_TRAY_PREVIEW=<dir> writes PNG previews of every state.
func TestWritePreviews(t *testing.T) {
	dir := os.Getenv("SQUADVOICE_TRAY_PREVIEW")
	if dir == "" {
		t.Skip("SQUADVOICE_TRAY_PREVIEW not set")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	save := func(name string, im image.Image) {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, im); err != nil {
			t.Fatal(err)
		}
	}
	for _, ic := range AllIcons() {
		for _, size := range []int{16, 24, 32} {
			im, err := ComposeIcon(ic, size)
			if err != nil {
				t.Fatal(err)
			}
			save(fmt.Sprintf("%s_%d.png", iconName(ic), size), im)
		}
	}
	// Contact sheets: every state, sizes 16/24/32 side by side, magnified 8x
	// (nearest neighbour) and also at actual size, on dark and light taskbars.
	for _, bg := range []struct {
		name string
		c    color.NRGBA
	}{{"dark", color.NRGBA{0x20, 0x20, 0x20, 255}}, {"light", color.NRGBA{0xF3, 0xF3, 0xF3, 255}}} {
		for _, zoom := range []int{1, 8} {
			icons := AllIcons()
			cell := 36 * zoom
			sheet := image.NewNRGBA(image.Rect(0, 0, cell*len(icons), cell*3))
			draw.Draw(sheet, sheet.Bounds(), image.NewUniform(bg.c), image.Point{}, draw.Src)
			for i, ic := range icons {
				for j, size := range []int{16, 24, 32} {
					im, _ := ComposeIcon(ic, size)
					ox, oy := i*cell+2*zoom, j*cell+2*zoom
					for y := 0; y < size; y++ {
						for x := 0; x < size; x++ {
							c := im.NRGBAAt(x, y)
							if c.A == 0 {
								continue
							}
							r := image.Rect(ox+x*zoom, oy+y*zoom, ox+(x+1)*zoom, oy+(y+1)*zoom)
							draw.Draw(sheet, r, image.NewUniform(c), image.Point{}, draw.Over)
						}
					}
				}
			}
			save(fmt.Sprintf("sheet_%s_x%d.png", bg.name, zoom), sheet)
		}
	}
}
