package media

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"testing"
)

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		id, exe string
		want    bool
	}{
		{"Spotify.exe", "Spotify.exe", true},
		{"SpotifyAB.SpotifyMusic_zpdnekdrzrea0!Spotify", "spotify.exe", true},
		{"Chrome", "chrome.exe", true},
		{"MSEdge", "msedge.exe", true},
		{"Microsoft.ZuneMusic_8wekyb3d8bbwe!Microsoft.ZuneMusic", `C:\x\ZuneMusic.exe`, true},
		{"Chrome", "spotify.exe", false},
		{"", "spotify.exe", false},
		{"Spotify.exe", "", false},
		{"Spotify.exe", "a.exe", false}, // too short to mean anything
	} {
		if got := Match(c.id, c.exe); got != c.want {
			t.Errorf("Match(%q,%q)=%v", c.id, c.exe, got)
		}
	}
}

func TestFromWindowTitle(t *testing.T) {
	for _, c := range []struct {
		exe, title, track, artist string
		ok                        bool
	}{
		{"Spotify.exe", "Daft Punk - Get Lucky", "Get Lucky", "Daft Punk", true},
		{"Spotify.exe", "Spotify Premium", "", "", false},
		{"Spotify.exe", "Spotify", "", "", false},
		{"Spotify.exe", "Some Podcast", "Some Podcast", "", true},
		{"chrome.exe", "Lofi Beats - YouTube - Google Chrome", "Lofi Beats", "", true},
		{"msedge.exe", "New tab - Microsoft Edge", "", "", false},
		{"chrome.exe", "", "", "", false},
		{"vlc.exe", "song.mp3 - VLC media player", "song.mp3 - VLC media player", "", true},
	} {
		tr, ar, ok := FromWindowTitle(c.exe, c.title)
		if tr != c.track || ar != c.artist || ok != c.ok {
			t.Errorf("%q %q: got %q %q %v", c.exe, c.title, tr, ar, ok)
		}
	}
}

func encodePNG(img image.Image) []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

func TestThumbnailShrinksAndCrops(t *testing.T) {
	// A wide 640x360 cover: left half red, right half blue; the centre square
	// shows both.
	src := image.NewRGBA(image.Rect(0, 0, 640, 360))
	for y := 0; y < 360; y++ {
		for x := 0; x < 640; x++ {
			c := color.RGBA{R: 220, A: 255}
			if x >= 320 {
				c = color.RGBA{B: 220, A: 255}
			}
			src.SetRGBA(x, y, c)
		}
	}
	out, err := Thumbnail(encodePNG(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > MaxArtBytes {
		t.Fatalf("%d bytes", len(out))
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil || img.Bounds().Dx() != ArtSize || img.Bounds().Dy() != ArtSize {
		t.Fatalf("decode %v %v", img.Bounds(), err)
	}
	l, _, _, _ := img.At(10, 48).RGBA()
	_, _, b, _ := img.At(85, 48).RGBA()
	if l>>8 < 150 || b>>8 < 150 {
		t.Fatalf("crop wrong: left red %d, right blue %d", l>>8, b>>8)
	}
	// A JPEG source works too.
	var jb bytes.Buffer
	_ = jpeg.Encode(&jb, src, nil)
	if _, err := Thumbnail(jb.Bytes()); err != nil {
		t.Fatal(err)
	}
}

func TestThumbnailNoiseStillFits(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	src := image.NewRGBA(image.Rect(0, 0, 300, 300))
	for i := range src.Pix {
		src.Pix[i] = byte(rng.Intn(256))
	}
	for i := 3; i < len(src.Pix); i += 4 {
		src.Pix[i] = 255
	}
	out, err := Thumbnail(encodePNG(src))
	if err != nil || len(out) > MaxArtBytes {
		t.Fatalf("%d %v", len(out), err)
	}
	// A tiny cover is scaled up (every target pixel covers at least one source pixel).
	small := image.NewRGBA(image.Rect(0, 0, 8, 8))
	if _, err := Thumbnail(encodePNG(small)); err != nil {
		t.Fatal(err)
	}
}

func TestThumbnailRejects(t *testing.T) {
	for name, raw := range map[string][]byte{
		"empty": nil, "garbage": []byte("not a picture"), "truncated": encodePNG(image.NewRGBA(image.Rect(0, 0, 50, 50)))[:20],
		"too big": make([]byte, maxArtSource+1),
	} {
		if _, err := Thumbnail(raw); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// A header that promises a gigantic picture is refused before decoding.
	hdr := encodePNG(image.NewRGBA(image.Rect(0, 0, 4, 4)))
	copy(hdr[16:], []byte{0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00}) // 65536 x 65536
	if _, err := Thumbnail(hdr); err == nil {
		t.Error("huge picture accepted")
	}
}
