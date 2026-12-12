package media

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"

	_ "image/png" // the covers applications hand out
)

// Cover limits: a small square JPEG goes to everybody in the room.
const (
	ArtSize     = 96
	MaxArtBytes = 12 << 10
	// maxArtSource bounds the picture that is decoded.
	maxArtSource = 4 << 20
	// maxArtPixels bounds the decoded size, so a hostile picture header cannot
	// make the decoder allocate gigabytes.
	maxArtPixels = 4096 * 4096
)

// ErrArt: the cover could not be used.
var ErrArt = errors.New("media: the cover picture is unusable")

// Thumbnail decodes a cover (JPEG or PNG), cuts the largest centred square,
// scales it to ArtSize x ArtSize with a box filter and encodes it as a JPEG of
// at most MaxArtBytes, lowering the quality until it fits.
func Thumbnail(raw []byte) ([]byte, error) {
	if len(raw) == 0 || len(raw) > maxArtSource {
		return nil, ErrArt
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxArtPixels {
		return nil, ErrArt
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, ErrArt
	}
	sq := squareScale(src, ArtSize)
	for _, q := range []int{82, 70, 58, 45, 32, 20} {
		var b bytes.Buffer
		if err := jpeg.Encode(&b, sq, &jpeg.Options{Quality: q}); err != nil {
			return nil, ErrArt
		}
		if b.Len() <= MaxArtBytes {
			return b.Bytes(), nil
		}
	}
	return nil, ErrArt
}

// squareScale returns the centred square of src scaled to n x n by averaging
// the source pixels each target pixel covers. Transparent pixels are
// composited on black.
func squareScale(src image.Image, n int) *image.RGBA {
	b := src.Bounds()
	side := min(b.Dx(), b.Dy())
	x0, y0 := b.Min.X+(b.Dx()-side)/2, b.Min.Y+(b.Dy()-side)/2
	out := image.NewRGBA(image.Rect(0, 0, n, n))
	draw.Draw(out, out.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
	for y := 0; y < n; y++ {
		ya, yb := y0+y*side/n, y0+(y+1)*side/n
		yb = max(yb, ya+1)
		for x := 0; x < n; x++ {
			xa, xb := x0+x*side/n, x0+(x+1)*side/n
			xb = max(xb, xa+1)
			var r, g, bl, cnt uint64
			for sy := ya; sy < yb; sy++ {
				for sx := xa; sx < xb; sx++ {
					cr, cg, cb, _ := src.At(sx, sy).RGBA()
					r, g, bl, cnt = r+uint64(cr), g+uint64(cg), bl+uint64(cb), cnt+1
				}
			}
			out.SetRGBA(x, y, color.RGBA{R: uint8(r / cnt >> 8), G: uint8(g / cnt >> 8), B: uint8(bl / cnt >> 8), A: 255})
		}
	}
	return out
}
