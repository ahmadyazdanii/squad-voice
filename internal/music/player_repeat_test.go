package music

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/media"
	"squadvoice/internal/proto"
)

// cover makes a valid JPEG of a flat color; size grows with n.
func cover(t *testing.T, c color.RGBA, n int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			img.Set(x, y, color.RGBA{c.R + uint8(x*7), c.G + uint8(y*5), c.B, 255})
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// room is a listener behind a link that may lose messages.
type room struct {
	mu   sync.Mutex
	asm  Assembler
	drop func(proto.MusicMeta) bool
	vers []uint32 // asm.Version after each change
}

func (r *room) hook(m proto.MusicMeta) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drop != nil && r.drop(m) {
		return true // recorded by the link, lost on the way
	}
	if r.asm.Add(m) {
		r.vers = append(r.vers, r.asm.Version)
	}
	return true
}

func (r *room) view() (title string, art []byte, ver uint32) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.asm.Title, r.asm.Art, r.asm.Version
}

// startRepeatPlayer starts a player whose link feeds a room, inside a bubble.
// It returns half a second after the start: the player polls on every full
// second, so the test never acts in the same instant as a poll.
func startRepeatPlayer(t *testing.T) (*Player, *fakeLink, *fakeMedia, *room) {
	t.Helper()
	rm := &room{}
	p, link, _, fm := startTestPlayer(t, nil)
	link.mu.Lock()
	link.hook = rm.hook
	link.mu.Unlock()
	time.Sleep(time.Second / 2)
	return p, link, fm, rm
}

// step lets d pass: every poll in it has run when step returns.
func step(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func (l *fakeLink) countMeta(kind uint8, idx int) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, m := range l.metas {
		if m.Kind == kind && (kind == proto.MetaText || int(m.ArtIdx) == idx) {
			n++
		}
	}
	return n
}

func TestPlayerLostTextIsRepeated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, link, fm, rm := startRepeatPlayer(t)
		dropped := false
		rm.drop = func(m proto.MusicMeta) bool {
			if m.Kind == proto.MetaText && !dropped {
				dropped = true
				return true
			}
			return false
		}
		art := cover(t, color.RGBA{R: 10}, 40)
		fm.set(media.Track{Title: "Song", Artist: "Band", Art: art, Playing: true}, nil)
		step(time.Second) // sent at the next poll
		if n := link.countMeta(proto.MetaText, 0); n != 1 {
			t.Fatalf("%d texts, want the track once", n)
		}
		step(repeatFirst - time.Second) // the last poll before the repeat
		if title, _, _ := rm.view(); title != "" {
			t.Fatalf("the lost text showed up: %q", title)
		}
		step(time.Second)
		if title, a, _ := rm.view(); title != "Song" || !bytes.Equal(a, art) {
			t.Fatal("the repeat did not bring the track and its cover")
		}
	})
}

func TestPlayerLostArtChunkIsRepeated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, link, fm, rm := startRepeatPlayer(t)
		art := cover(t, color.RGBA{G: 50}, 90)
		if len(SplitArt(art)) < 2 {
			t.Fatalf("cover too small (%d bytes)", len(art))
		}
		dropped := false
		rm.drop = func(m proto.MusicMeta) bool {
			if m.Kind == proto.MetaArt && m.ArtIdx == 1 && !dropped {
				dropped = true
				return true
			}
			return false
		}
		fm.set(media.Track{Title: "Song", Artist: "Band", Art: art, Playing: true}, nil)
		step(time.Second) // sent at the next poll, the chunks paced
		if n := link.countMeta(proto.MetaArt, len(SplitArt(art))-1); n != 1 {
			t.Fatalf("cover sent %d times, want once", n)
		}
		step(repeatFirst - time.Second)
		if title, a, _ := rm.view(); title != "Song" || a != nil {
			t.Fatalf("before the repeat: %q, cover %v", title, a != nil)
		}
		step(time.Second)
		if _, a, _ := rm.view(); !bytes.Equal(a, art) {
			t.Fatal("the repeat did not complete the cover")
		}
	})
}

func TestPlayerStaleCoverIsReplaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, _, fm, rm := startRepeatPlayer(t)
		artA, artB := cover(t, color.RGBA{R: 200}, 40), cover(t, color.RGBA{B: 200}, 40)
		fm.set(media.Track{Title: "A", Artist: "Band", Art: artA, Playing: true}, nil)
		step(time.Second)
		if _, a, _ := rm.view(); !bytes.Equal(a, artA) {
			t.Fatal("first track not shown")
		}
		// The app publishes the new title, but still the old cover.
		fm.set(media.Track{Title: "B", Artist: "Band", Art: artA, Playing: true}, nil)
		step(time.Second)
		if title, _, _ := rm.view(); title != "B" {
			t.Fatal("new title not shown")
		}
		vB := p.Track().Version
		step(2 * time.Second)
		fm.set(media.Track{Title: "B", Artist: "Band", Art: artB, Playing: true}, nil)
		step(time.Second) // the next poll reads it, as the title is still new
		if _, a, _ := rm.view(); !bytes.Equal(a, artB) {
			t.Fatal("the new cover never arrived")
		}
		if v := p.Track().Version; v != vB+1 {
			t.Fatalf("version %d, want %d", v, vB+1)
		}
	})
}

func TestPlayerEqualLengthCoverIsDetected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, link, fm, _ := startRepeatPlayer(t)
		a := cover(t, color.RGBA{R: 90}, 40)
		b := bytes.Clone(a)
		b[len(b)/2] ^= 0xFF // same length, other content
		fm.set(media.Track{Title: "A", Artist: "Band", Art: a, Playing: true}, nil)
		step(time.Second)
		if n := link.countMeta(proto.MetaText, 0); n != 1 {
			t.Fatalf("%d texts, want the track once", n)
		}
		v0 := p.Track().Version
		step(artRecheck + time.Second) // the late re-check
		fm.set(media.Track{Title: "A", Artist: "Band", Art: b, Playing: true}, nil)
		step(artRecheck)
		if v := p.Track().Version; v != v0+1 {
			t.Fatalf("version %d, want %d", v, v0+1)
		}
		if got := p.Track().Art; !bytes.Equal(got, b) {
			t.Fatal("the new cover is not the current one")
		}
	})
}

func TestPlayerRepeatSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, link, fm, rm := startRepeatPlayer(t)
		art := cover(t, color.RGBA{G: 120}, 40)
		// The times of the texts and of the covers, from the start of the player.
		start := time.Now().Add(-time.Second / 2)
		var texts, covers []time.Duration
		link.mu.Lock()
		link.hook = func(m proto.MusicMeta) bool {
			if m.Kind == proto.MetaText {
				texts = append(texts, time.Since(start).Truncate(time.Second))
			} else if m.ArtIdx == 0 {
				covers = append(covers, time.Since(start).Truncate(time.Second))
			}
			return rm.hook(m)
		}
		link.mu.Unlock()
		fm.set(media.Track{Title: "Song", Artist: "Band", Art: art, Playing: true}, nil)
		step(time.Second)
		if _, a, _ := rm.view(); !bytes.Equal(a, art) {
			t.Fatal("not shown")
		}
		rm.mu.Lock()
		nvers := len(rm.vers)
		rm.mu.Unlock()
		ver := func() uint32 { _, _, v := rm.view(); return v }
		v0 := ver()
		for i := 0; i < 70; i++ {
			step(time.Second)
			if i%10 == 0 {
				if title, a, v := rm.view(); title != "Song" || !bytes.Equal(a, art) || v != v0 {
					t.Fatalf("repeats disturbed the view at %ds: %q v%d (was %d)", i, title, v, v0)
				}
			}
		}
		rm.mu.Lock()
		changes := len(rm.vers)
		rm.mu.Unlock()
		if changes != nvers {
			t.Fatalf("repeats changed the view %d times", changes-nvers)
		}
		// Sent first at the poll of second 1; texts again 2 and 6 s later (full),
		// then every 10 s, with the cover every 30 s.
		link.mu.Lock()
		defer link.mu.Unlock()
		secs := func(n ...int) (d []time.Duration) {
			for _, v := range n {
				d = append(d, time.Duration(v)*time.Second)
			}
			return d
		}
		if want := secs(1, 3, 7, 17, 27, 37, 47, 57, 67); !slices.Equal(texts, want) {
			t.Fatalf("texts at %v, want %v", texts, want)
		}
		if want := secs(1, 3, 7, 37, 67); !slices.Equal(covers, want) {
			t.Fatalf("covers at %v, want %v", covers, want)
		}
	})
}

func TestAssemblerRepeatsDoNotResetTheCover(t *testing.T) {
	art := cover(t, color.RGBA{R: 30}, 90)
	chunks := SplitArt(art)
	text := proto.MusicMeta{Epoch: 1, Version: 4, Kind: proto.MetaText, Title: "T", Artist: "A", ArtChunks: uint8(len(chunks)), ArtLen: uint16(len(art))}
	var a Assembler
	a.Add(text)
	for i, c := range chunks {
		a.Add(proto.MusicMeta{Epoch: 1, Version: 4, Kind: proto.MetaArt, ArtIdx: uint8(i), ArtChunks: uint8(len(chunks)), Data: c})
	}
	if !bytes.Equal(a.Art, art) {
		t.Fatal("cover not assembled")
	}
	v := a.Version
	if a.Add(text) {
		t.Fatal("a repeated text reported a change")
	}
	for i, c := range chunks {
		if a.Add(proto.MusicMeta{Epoch: 1, Version: 4, Kind: proto.MetaArt, ArtIdx: uint8(i), ArtChunks: uint8(len(chunks)), Data: c}) {
			t.Fatal("a repeated chunk reported a change")
		}
	}
	if !bytes.Equal(a.Art, art) || a.Version != v || a.Title != "T" {
		t.Fatal("repeats changed the view")
	}
	// A late datagram of an older track does not bring it back.
	old := text
	old.Version, old.Title = 3, "old"
	if a.Add(old) || a.Title != "T" || !bytes.Equal(a.Art, art) {
		t.Fatal("an older track replaced the current one")
	}
	// A new track shows no cover until its own arrives.
	next := text
	next.Version, next.Title, next.ArtChunks, next.ArtLen = 5, "N", 0, 0
	if !a.Add(next) || a.Art != nil || a.Title != "N" {
		t.Fatal("new track keeps the old cover")
	}
}

// After the sender key changed the track data is sent again, sealed with the
// new key, on the next polls, so that a member who just joined can read it.
func TestPlayerRekeyedSendsTrackDataAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, link, fm, _ := startRepeatPlayer(t)
		art := cover(t, color.RGBA{R: 10}, 40)
		fm.set(media.Track{Title: "Song", Artist: "Band", Art: art, Playing: true}, nil)
		step(time.Second)
		n0 := link.countMeta(proto.MetaText, 0)
		if n0 != 1 {
			t.Fatalf("%d texts, want the track once", n0)
		}
		p.Rekeyed()
		for i := 1; i <= rekeyResends; i++ {
			step(time.Second)
			if n := link.countMeta(proto.MetaText, 0); n != n0+i {
				t.Fatalf("resend %d missing (%d texts)", i, n)
			}
		}
		// Then it is back to the normal schedule. The repeat of +2 s fell into the
		// resends, so the next poll makes it up; the one after that sends nothing.
		step(time.Second)
		n := link.countMeta(proto.MetaText, 0)
		if n != n0+rekeyResends+1 {
			t.Fatalf("%d texts after the resends, want the overdue repeat only", n)
		}
		step(time.Second)
		if link.countMeta(proto.MetaText, 0) != n {
			t.Fatal("resends went on after the third")
		}
	})
}
