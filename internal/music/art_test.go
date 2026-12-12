package music

import (
	"bytes"
	"image"
	"image/jpeg"
	"testing"

	"squadvoice/internal/proto"
)

func jpegOf(w, h int) []byte {
	var b bytes.Buffer
	_ = jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h)), nil)
	return b.Bytes()
}

func TestSplitArt(t *testing.T) {
	if SplitArt(nil) != nil || SplitArt(make([]byte, proto.MaxMusicArt+1)) != nil {
		t.Fatal("bad sizes accepted")
	}
	for _, n := range []int{1, 999, 1000, 1001, 5000, proto.MaxMusicArt} {
		c := SplitArt(make([]byte, n))
		total := 0
		for i, p := range c {
			if len(p) > proto.MusicArtChunk || (i < len(c)-1 && len(p) != proto.MusicArtChunk) {
				t.Fatalf("n=%d chunk %d is %d", n, i, len(p))
			}
			total += len(p)
		}
		if total != n || len(c) > proto.MaxMusicArtChunks {
			t.Fatalf("n=%d: %d chunks, %d bytes", n, len(c), total)
		}
	}
}

func feedArt(a *Assembler, ver uint8, art []byte, order []int) bool {
	chunks := SplitArt(art)
	a.Add(proto.MusicMeta{Epoch: 1, Version: ver, Kind: proto.MetaText, Title: "t", Artist: "a", ArtChunks: uint8(len(chunks)), ArtLen: uint16(len(art))})
	changed := false
	for _, i := range order {
		changed = a.Add(proto.MusicMeta{Epoch: 1, Version: ver, Kind: proto.MetaArt, ArtIdx: uint8(i), ArtChunks: uint8(len(chunks)), Data: chunks[i]}) || changed
	}
	return changed
}

func TestAssemblerReordersAndIgnoresDuplicates(t *testing.T) {
	art := append(jpegOf(96, 96), make([]byte, 2500)...) // trailing bytes do not matter to the decoder
	n := len(SplitArt(art))
	var a Assembler
	order := make([]int, 0, 2*n)
	for i := n - 1; i >= 0; i-- { // reversed, every chunk twice
		order = append(order, i, i)
	}
	if !feedArt(&a, 3, art, order) {
		t.Fatal("not completed")
	}
	if !bytes.Equal(a.Art, art) || a.Title != "t" {
		t.Fatalf("art %d bytes", len(a.Art))
	}
	v := a.Version
	feedArt(&a, 3, art, []int{0}) // the same version again: nothing changes
	if a.Version != v || !bytes.Equal(a.Art, art) {
		t.Fatal("a repeat changed the state")
	}
}

func TestAssemblerRejectsBadArtAndOldVersions(t *testing.T) {
	var a Assembler
	// A text only track.
	if !a.Add(proto.MusicMeta{Epoch: 1, Version: 1, Kind: proto.MetaText, Title: "x"}) || a.Art != nil {
		t.Fatal("text")
	}
	// Art for a version we have no text for.
	if a.Add(proto.MusicMeta{Epoch: 1, Version: 9, Kind: proto.MetaArt, ArtIdx: 0, ArtChunks: 1, Data: []byte{1}}) {
		t.Fatal("art of an unknown version accepted")
	}
	// Not a JPEG.
	junk := make([]byte, 700)
	feedArt(&a, 2, junk, []int{0})
	if a.Art != nil {
		t.Fatal("junk accepted as a cover")
	}
	// A JPEG that claims a different length than announced.
	good := jpegOf(32, 32)
	a.Add(proto.MusicMeta{Epoch: 1, Version: 4, Kind: proto.MetaText, Title: "y", ArtChunks: 1, ArtLen: uint16(len(good) + 1)})
	a.Add(proto.MusicMeta{Epoch: 1, Version: 4, Kind: proto.MetaArt, ArtIdx: 0, ArtChunks: 1, Data: good})
	if a.Art != nil {
		t.Fatal("length mismatch accepted")
	}
	// An oversized picture is refused.
	big := jpegOf(1200, 1200)
	if len(big) <= proto.MaxMusicArt {
		a.Add(proto.MusicMeta{Epoch: 1, Version: 5, Kind: proto.MetaText, Title: "z", ArtChunks: uint8(len(SplitArt(big))), ArtLen: uint16(len(big))})
		for i, c := range SplitArt(big) {
			a.Add(proto.MusicMeta{Epoch: 1, Version: 5, Kind: proto.MetaArt, ArtIdx: uint8(i), ArtChunks: uint8(len(SplitArt(big))), Data: c})
		}
		if a.Art != nil {
			t.Fatal("a 1200 px cover was accepted")
		}
	}
	a.Reset()
	if a.Title != "" || a.have {
		t.Fatal("reset")
	}
}
