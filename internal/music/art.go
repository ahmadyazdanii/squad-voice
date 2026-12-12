package music

import (
	"bytes"
	"image/jpeg"

	"squadvoice/internal/proto"
)

// SplitArt cuts a cover into the chunks the protocol carries.
func SplitArt(art []byte) [][]byte {
	if len(art) == 0 || len(art) > proto.MaxMusicArt {
		return nil
	}
	var out [][]byte
	for len(art) > 0 {
		n := min(len(art), proto.MusicArtChunk)
		out = append(out, art[:n])
		art = art[n:]
	}
	return out
}

// maxArtDim bounds the width and height of a received cover.
const maxArtDim = 512

// Assembler puts the track data of a stream back together: the text of a
// version and the chunks of its cover, which may arrive in any order and more
// than once. It is not safe for concurrent use.
type Assembler struct {
	epoch, ver uint8
	have       bool
	chunks     uint8
	artLen     int
	parts      [proto.MaxMusicArtChunks][]byte
	got        int

	// Track is the data of the current version; Art is set when the cover is
	// complete and valid. Version counts what changed.
	Title, Artist string
	Art           []byte
	Version       uint32
}

// Reset forgets everything (the stream ended or restarted).
func (a *Assembler) Reset() { *a = Assembler{} }

// Add applies one message. It reports whether what Title, Artist or Art show
// changed.
func (a *Assembler) Add(m proto.MusicMeta) (changed bool) {
	if m.Kind == proto.MetaText {
		if a.have && a.epoch == m.Epoch && a.ver == m.Version {
			return false // a repeat
		}
		if a.have && a.epoch == m.Epoch && int8(m.Version-a.ver) < 0 {
			return false // a late datagram of an older track
		}
		*a = Assembler{epoch: m.Epoch, ver: m.Version, have: true, chunks: m.ArtChunks, artLen: int(m.ArtLen),
			Title: m.Title, Artist: m.Artist, Version: a.Version + 1}
		return true
	}
	if !a.have || a.epoch != m.Epoch || a.ver != m.Version || a.chunks != m.ArtChunks || a.parts[m.ArtIdx] != nil || a.Art != nil {
		return false
	}
	a.parts[m.ArtIdx] = append([]byte(nil), m.Data...)
	a.got++
	if a.got < int(a.chunks) {
		return false
	}
	var b bytes.Buffer
	for _, p := range a.parts[:a.chunks] {
		b.Write(p)
	}
	if b.Len() != a.artLen || !validCover(b.Bytes()) {
		return false
	}
	a.Art = b.Bytes()
	a.Version++
	return true
}

// validCover reports whether b is a JPEG of a sane size.
func validCover(b []byte) bool {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
	return err == nil && cfg.Width > 0 && cfg.Height > 0 && cfg.Width <= maxArtDim && cfg.Height <= maxArtDim
}
