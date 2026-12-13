package music

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/media"
	"squadvoice/internal/proto"
)

// fakeClock is the time of a player, moved by hand.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeClock) Advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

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

// startRepeatPlayer starts a player on a fake clock whose link feeds a room.
func startRepeatPlayer(t *testing.T) (*Player, *fakeLink, *fakeMedia, *fakeClock, *room) {
	t.Helper()
	clk, rm := newClock(), &room{}
	p, link, _, fm := startTestPlayer(t, func(c *PlayerConfig) { c.Now = clk.Now; c.ArtPace = time.Millisecond })
	link.mu.Lock()
	link.hook = rm.hook
	link.mu.Unlock()
	return p, link, fm, clk, rm
}

// step moves the clock and waits until a whole poll ran with the new time.
func step(fm *fakeMedia, clk *fakeClock, d time.Duration) {
	clk.Advance(d)
	fm.mu.Lock()
	c0 := fm.calls
	fm.mu.Unlock()
	waitFor(func() bool { fm.mu.Lock(); defer fm.mu.Unlock(); return fm.calls >= c0+3 })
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
	_, link, fm, clk, rm := startRepeatPlayer(t)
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
	if !waitFor(func() bool { return link.countMeta(proto.MetaText, 0) == 1 }) {
		t.Fatal("track not sent")
	}
	time.Sleep(100 * time.Millisecond)
	if title, _, _ := rm.view(); title != "" {
		t.Fatalf("the lost text showed up: %q", title)
	}
	step(fm, clk, repeatFirst)
	if !waitFor(func() bool { title, a, _ := rm.view(); return title == "Song" && bytes.Equal(a, art) }) {
		t.Fatal("the repeat did not bring the track and its cover")
	}
}

func TestPlayerLostArtChunkIsRepeated(t *testing.T) {
	_, link, fm, clk, rm := startRepeatPlayer(t)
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
	if !waitFor(func() bool { return link.countMeta(proto.MetaArt, int(len(SplitArt(art))-1)) >= 1 }) {
		t.Fatal("cover not sent")
	}
	time.Sleep(50 * time.Millisecond)
	if title, a, _ := rm.view(); title != "Song" || a != nil {
		t.Fatalf("before the repeat: %q, cover %v", title, a != nil)
	}
	step(fm, clk, repeatFirst)
	if !waitFor(func() bool { _, a, _ := rm.view(); return bytes.Equal(a, art) }) {
		t.Fatal("the repeat did not complete the cover")
	}
}

func TestPlayerStaleCoverIsReplaced(t *testing.T) {
	p, _, fm, clk, rm := startRepeatPlayer(t)
	artA, artB := cover(t, color.RGBA{R: 200}, 40), cover(t, color.RGBA{B: 200}, 40)
	fm.set(media.Track{Title: "A", Artist: "Band", Art: artA, Playing: true}, nil)
	if !waitFor(func() bool { _, a, _ := rm.view(); return bytes.Equal(a, artA) }) {
		t.Fatal("first track not shown")
	}
	// The app publishes the new title, but still the old cover.
	fm.set(media.Track{Title: "B", Artist: "Band", Art: artA, Playing: true}, nil)
	if !waitFor(func() bool { title, _, _ := rm.view(); return title == "B" }) {
		t.Fatal("new title not shown")
	}
	vB := p.Track().Version
	step(fm, clk, 2*time.Second)
	fm.set(media.Track{Title: "B", Artist: "Band", Art: artB, Playing: true}, nil)
	step(fm, clk, time.Second)
	if !waitFor(func() bool { _, a, _ := rm.view(); return bytes.Equal(a, artB) }) {
		t.Fatal("the new cover never arrived")
	}
	if v := p.Track().Version; v != vB+1 {
		t.Fatalf("version %d, want %d", v, vB+1)
	}
}

func TestPlayerEqualLengthCoverIsDetected(t *testing.T) {
	p, link, fm, clk, _ := startRepeatPlayer(t)
	a := cover(t, color.RGBA{R: 90}, 40)
	b := bytes.Clone(a)
	b[len(b)/2] ^= 0xFF // same length, other content
	fm.set(media.Track{Title: "A", Artist: "Band", Art: a, Playing: true}, nil)
	if !waitFor(func() bool { return link.countMeta(proto.MetaText, 0) >= 1 }) {
		t.Fatal("not sent")
	}
	v0 := p.Track().Version
	step(fm, clk, artRecheck+time.Second) // the late re-check
	fm.set(media.Track{Title: "A", Artist: "Band", Art: b, Playing: true}, nil)
	step(fm, clk, artRecheck)
	if !waitFor(func() bool { return p.Track().Version == v0+1 }) {
		t.Fatalf("version %d, want %d", p.Track().Version, v0+1)
	}
	if got := p.Track().Art; !bytes.Equal(got, b) {
		t.Fatal("the new cover is not the current one")
	}
}

func TestPlayerRepeatSchedule(t *testing.T) {
	_, link, fm, clk, rm := startRepeatPlayer(t)
	art := cover(t, color.RGBA{G: 120}, 40)
	fm.set(media.Track{Title: "Song", Artist: "Band", Art: art, Playing: true}, nil)
	if !waitFor(func() bool { _, a, _ := rm.view(); return bytes.Equal(a, art) }) {
		t.Fatal("not shown")
	}
	rm.mu.Lock()
	nvers := len(rm.vers)
	rm.mu.Unlock()
	ver := func() uint32 { _, _, v := rm.view(); return v }
	v0 := ver()
	for i := 0; i < 70; i++ {
		step(fm, clk, time.Second)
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
	// Texts at 0, 2, 6 (full), 16, 26, 36 (full), 46, 56, 66 (full).
	if n := link.countMeta(proto.MetaText, 0); n != 9 {
		t.Fatalf("%d text messages in 70 s, want 9", n)
	}
	if n := link.countMeta(proto.MetaArt, 0); n != 5 {
		t.Fatalf("%d cover sends in 70 s, want 5", n)
	}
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
	p, link, fm, clk, _ := startRepeatPlayer(t)
	art := cover(t, color.RGBA{R: 10}, 40)
	fm.set(media.Track{Title: "Song", Artist: "Band", Art: art, Playing: true}, nil)
	if !waitFor(func() bool { return link.countMeta(proto.MetaText, 0) == 1 }) {
		t.Fatal("track not sent")
	}
	n0 := link.countMeta(proto.MetaText, 0)
	p.Rekeyed()
	for i := 1; i <= rekeyResends; i++ {
		step(fm, clk, time.Second)
		want := n0 + i
		if !waitFor(func() bool { return link.countMeta(proto.MetaText, 0) >= want }) {
			t.Fatalf("resend %d missing (%d texts)", i, link.countMeta(proto.MetaText, 0))
		}
	}
	// then it is back to the normal schedule: nothing more at the next poll
	n := link.countMeta(proto.MetaText, 0)
	step(fm, clk, time.Second)
	time.Sleep(100 * time.Millisecond)
	if link.countMeta(proto.MetaText, 0) != n {
		t.Fatal("resends went on after the third")
	}
}
