package share

import (
	"bytes"
	"errors"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/vcodec"
	"squadvoice/internal/vstream"
)

// fakeDecoder turns an access unit "w/2, h/2, shade, ..." into a w x h
// picture of one luma value; an AU starting with 0xEE fails, one with 0xED is refused as a bad stream.
type fakeDecoder struct {
	mu     sync.Mutex
	gate   chan struct{} // if set, Decode waits for it
	frames int
	resets int
	closed bool
}

func (d *fakeDecoder) Decode(au []byte, fn func(*vcodec.Frame)) error {
	if g := d.gate; g != nil {
		<-g
	}
	if au[0] == 0xEE {
		return errors.New("bad stream")
	}
	if au[0] == 0xED { // refused by the decoder, which has already dealt with its own state
		return vcodec.ErrBadStream
	}
	w, h, shade := int(au[0])*2, int(au[1])*2, au[2]
	y := bytes.Repeat([]byte{shade}, w*h)
	uv := bytes.Repeat([]byte{128}, w*h/2)
	d.mu.Lock()
	d.frames++
	d.mu.Unlock()
	fn(&vcodec.Frame{Width: w, Height: h, Y: y, YStride: w, UV: uv, UVStride: w})
	return nil
}
func (d *fakeDecoder) Reset() error { d.mu.Lock(); d.resets++; d.mu.Unlock(); return nil }
func (d *fakeDecoder) Close()       { d.mu.Lock(); d.closed = true; d.mu.Unlock() }

// source of packets: a packetizer feeding the viewer.
type feeder struct {
	pk *vstream.Packetizer
	v  *Viewer
}

func (f *feeder) send(w, h int, shade byte, key bool, size int, skip ...uint16) {
	au := make([]byte, size)
	au[0], au[1], au[2] = byte(w/2), byte(h/2), shade
	pkts, _ := f.pk.Packetize(nil, au, key, uint32(time.Now().UnixMilli()))
next:
	for _, p := range pkts {
		for _, s := range skip {
			if p.Seq == s {
				continue next
			}
		}
		fl := uint8(0)
		if p.Keyframe() {
			fl = proto.VideoKeyframe
		}
		f.v.Push(proto.VideoHeader{Stream: p.Stream, Seq: p.Seq, Frame: p.Frame, Frag: p.Frag, Frags: p.Frags, Flags: fl, TS: p.TS}, p.Data)
	}
}

func newViewerRig(t *testing.T, dec *fakeDecoder) (*Viewer, *fakeLink, *feeder) {
	t.Helper()
	link := &fakeLink{}
	v, err := StartViewer(ViewerConfig{
		Link: link, Sharer: 7,
		NewDecoder: func() (Decoder, error) { return dec, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.Stop)
	return v, link, &feeder{pk: vstream.NewPacketizer(3), v: v}
}

func TestViewerDecodesAndPublishesPictures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dec := &fakeDecoder{}
		v, link, f := newViewerRig(t, dec)
		if img, st, gen := v.Frame(); img != nil || st.State != ViewerWaiting || gen != 0 || st.LossPct != -1 {
			t.Fatalf("before any picture: %v %+v %d", img != nil, st, gen)
		}
		link.mu.Lock()
		first := append([]bool(nil), link.watches...)
		link.mu.Unlock()
		if len(first) != 1 || !first[0] {
			t.Fatalf("watches %v", first)
		}
		f.send(160, 90, 200, true, 3000) // three fragments
		settled(t, "picture", func() bool { img, _, _ := v.Frame(); return img != nil })
		img, st, gen := v.Frame()
		if b := img.Bounds(); b.Dx() != 160 || b.Dy() != 90 || st.W != 160 || st.H != 90 || gen == 0 || st.State != ViewerLive {
			t.Fatalf("picture %v stats %+v gen %d", b, st, gen)
		}
		if px := img.Pix[0]; px < 180 { // shade 200 limited-range luma is bright
			t.Fatalf("pixel %d", px)
		}
		f.send(160, 90, 30, false, 1500)
		settled(t, "second picture", func() bool { _, _, g := v.Frame(); return g > gen })

		// The display bound scales down, keeps the aspect ratio, never enlarges.
		v.SetSize(80, 80)
		settled(t, "scaled", func() bool { img, _, _ := v.Frame(); return img.Bounds().Dx() == 80 && img.Bounds().Dy() == 45 })
		v.SetSize(1280, 720)
		settled(t, "back at source size", func() bool { img, _, _ := v.Frame(); return img.Bounds().Dx() == 160 })

		// Watch is refreshed.
		after(3*watchInterval + 5*time.Millisecond)
		settled(t, "watch refresh, one a second", func() bool { link.mu.Lock(); defer link.mu.Unlock(); return len(link.watches) == 4 })
		// A size change in the stream (new epoch, new SPS) follows.
		f.pk.Restart(4)
		f.send(96, 64, 90, true, 1200)
		settled(t, "new size", func() bool { _, st, _ := v.Frame(); return st.W == 96 && st.H == 64 })
	})
}

func TestViewerKeepsHeldPictureUntouched(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v, _, f := newViewerRig(t, &fakeDecoder{})
		f.send(64, 48, 100, true, 500)
		settled(t, "picture", func() bool { img, _, _ := v.Frame(); return img != nil })
		held, _, _ := v.Frame()
		snapshot := append([]byte(nil), held.Pix...)
		for i := 0; i < 20; i++ {
			f.send(64, 48, byte(20+i*10), false, 400)
			after(4 * time.Millisecond)
		}
		after(statsInterval) // the stats are published this often
		if n := v.Stats().Frames; n != 21 {
			t.Fatalf("%d pictures decoded, want 21", n)
		}
		if !bytes.Equal(snapshot, held.Pix) {
			t.Fatal("the picture the UI holds was overwritten before its next Frame call")
		}
		if cur, _, _ := v.Frame(); bytes.Equal(cur.Pix, snapshot) {
			t.Fatal("no newer picture")
		}
	})
}

func TestViewerNacksGapsAndAsksForKeyframe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v, link, f := newViewerRig(t, &fakeDecoder{})
		f.send(64, 48, 100, true, 500) // seq 0
		settled(t, "first picture", func() bool { img, _, _ := v.Frame(); return img != nil })
		f.send(64, 48, 110, false, 2300, 2) // frame 1: seqs 1..3, seq 2 missing
		after(50 * time.Millisecond)
		settled(t, "NACK for seq 2", func() bool {
			link.mu.Lock()
			defer link.mu.Unlock()
			for _, fb := range link.feedbacks {
				for _, n := range fb.Nacks {
					if n == 2 && fb.Sharer == 7 && fb.Stream == 3 {
						return true
					}
				}
			}
			return false
		})
		// The repair arrives: the picture completes without a keyframe request.
		before := v.Stats().Frames
		hist := f.pk.Retransmit(nil, []uint16{2})
		if len(hist) != 1 {
			t.Fatal("packetizer lost the history")
		}
		p := hist[0]
		v.Push(proto.VideoHeader{Stream: p.Stream, Seq: p.Seq, Frame: p.Frame, Frag: p.Frag, Frags: p.Frags, Flags: proto.VideoRetransmit, TS: p.TS}, p.Data)
		after(statsInterval)
		settled(t, "repaired frame decoded", func() bool { return v.Stats().Frames > before })
		if v.Stats().Repaired == 0 {
			t.Fatal("repair not counted")
		}

		// A hopeless gap: the packets never come, the viewer asks for a keyframe.
		reqs := v.Stats().KeyframeRequests
		f.send(64, 48, 120, false, 2300, 5) // seq 5 never arrives
		after(2 * time.Second)
		settled(t, "keyframe request", func() bool { return v.Stats().KeyframeRequests > reqs })
		link.mu.Lock()
		var sawFlag bool
		for _, fb := range link.feedbacks {
			if fb.Flags&proto.FeedbackKeyframe != 0 {
				sawFlag = true
			}
		}
		link.mu.Unlock()
		if !sawFlag {
			t.Fatal("no feedback with the keyframe flag")
		}
		// A keyframe ends it.
		frames := v.Stats().Frames
		f.send(64, 48, 130, true, 800)
		after(statsInterval)
		settled(t, "picture after keyframe", func() bool { return v.Stats().Frames > frames })
	})
}

func TestViewerPeriodicFeedbackCarriesStats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v, link, f := newViewerRig(t, &fakeDecoder{})
		for i := 0; i < 10; i++ {
			f.send(64, 48, 100, i == 0, 1000)
			time.Sleep(10 * time.Millisecond)
		}
		after(3*feedbackInterval - 100*time.Millisecond + 5*time.Millisecond) // 1.505 s after the start
		link.mu.Lock()
		n := len(link.feedbacks)
		link.mu.Unlock()
		if n != 3 {
			t.Fatalf("%d reports in 1.5 s, want one every 500 ms", n)
		}
		link.mu.Lock()
		last := link.feedbacks[len(link.feedbacks)-1]
		link.mu.Unlock()
		if last.Sharer != 7 || last.Stream != 3 {
			t.Fatalf("feedback %+v", last)
		}
		_ = v
	})
}

func TestViewerStates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v, _, f := newViewerRig(t, &fakeDecoder{})
		if v.Stats().State != ViewerWaiting {
			t.Fatal(v.Stats().State)
		}
		f.send(64, 48, 100, true, 500)
		settled(t, "live", func() bool { return v.Stats().State == ViewerLive })
		v.SetSharerState(true, true)
		if v.Stats().State != ViewerPaused {
			t.Fatalf("state %v, want paused", v.Stats().State)
		}
		_, _, g1 := v.Frame()
		v.SetSharerState(true, false)
		if v.Stats().State != ViewerLive {
			t.Fatal(v.Stats().State)
		}
		// Pictures stop arriving: poor only once the stall (2 s) has lasted 1.5 s.
		after(3400 * time.Millisecond)
		if v.Stats().State != ViewerLive {
			t.Fatalf("state %v after a 3.4 s stall, want live (hysteresis)", v.Stats().State)
		}
		after(200 * time.Millisecond)
		if v.Stats().State != ViewerPoor {
			t.Fatalf("state %v, want poor", v.Stats().State)
		}
		// A new picture heals it only after it was clear for 2 s; the sharer keeps
		// refreshing once a second meanwhile.
		pic := func() {
			v.mu.Lock()
			old := v.picAt
			v.mu.Unlock()
			f.send(64, 48, 100, false, 300)
			settled(t, "new picture shown", func() bool {
				v.mu.Lock()
				defer v.mu.Unlock()
				return v.picAt.After(old)
			})
			v.Stats() // the viewer sees the stall is over
		}
		pic()
		if v.Stats().State != ViewerPoor {
			t.Fatalf("state %v right after the picture, want poor still", v.Stats().State)
		}
		after(time.Second)
		pic()
		if v.Stats().State != ViewerPoor {
			t.Fatalf("state %v 1 s after the picture, want poor still", v.Stats().State)
		}
		after(1100 * time.Millisecond)
		pic()
		settled(t, "live again", func() bool { return v.Stats().State == ViewerLive })
		v.SetSharerState(false, false)
		if v.Stats().State != ViewerEnded {
			t.Fatal(v.Stats().State)
		}
		after(statsInterval)
		settled(t, "generation moved on the state change", func() bool { _, _, g := v.Frame(); return g > g1 })
	})
}

func TestViewerHandoffDropsOldestWhenFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		v, _, f := newViewerRig(t, &fakeDecoder{gate: gate})
		f.send(64, 48, 100, true, 100) // the viewer goroutine blocks decoding this one
		settled(t, "decoder entered", func() bool {
			v.inMu.Lock()
			defer v.inMu.Unlock()
			return v.count == 0
		})
		// A Push that waited for the decoder would deadlock the bubble here.
		for i := 0; i < QueueSize+100; i++ {
			f.send(64, 48, 100, false, 100)
		}
		if d := v.Dropped(); d != 100 {
			t.Fatalf("dropped %d, want 100", d)
		}
		v.inMu.Lock()
		n := v.count
		v.inMu.Unlock()
		if n != QueueSize {
			t.Fatalf("queue holds %d", n)
		}
		close(gate)
	})
}

func TestViewerDecodeErrorResetsDecoderAndAsksKeyframe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dec := &fakeDecoder{}
		v, _, f := newViewerRig(t, dec)
		f.send(64, 48, 100, true, 300)
		after(statsInterval)
		settled(t, "picture", func() bool { return v.Stats().Frames == 1 })
		reqs := v.Stats().KeyframeRequests
		au := make([]byte, 300)
		au[0] = 0xEE
		pkts, _ := f.pk.Packetize(nil, au, false, 0)
		for _, p := range pkts {
			v.Push(proto.VideoHeader{Stream: p.Stream, Seq: p.Seq, Frame: p.Frame, Frag: p.Frag, Frags: p.Frags}, p.Data)
		}
		after(statsInterval)
		settled(t, "reset and keyframe request", func() bool {
			dec.mu.Lock()
			r := dec.resets
			dec.mu.Unlock()
			return r >= 1 && v.Stats().KeyframeRequests > reqs && v.Stats().DecodeErrors == 1
		})
	})
}

// A refused stream is not a reason to rebuild the decoder a second time: it has
// rebuilt itself (or never touched its state). The sharer still gets asked for a
// keyframe.
func TestViewerBadStreamDoesNotRebuildTheDecoderAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dec := &fakeDecoder{}
		v, _, f := newViewerRig(t, dec)
		f.send(64, 48, 100, true, 300)
		after(statsInterval)
		settled(t, "picture", func() bool { return v.Stats().Frames == 1 })
		reqs := v.Stats().KeyframeRequests
		au := make([]byte, 300)
		au[0] = 0xED
		pkts, _ := f.pk.Packetize(nil, au, false, 0)
		for _, p := range pkts {
			v.Push(proto.VideoHeader{Stream: p.Stream, Seq: p.Seq, Frame: p.Frame, Frag: p.Frag, Frags: p.Frags}, p.Data)
		}
		after(statsInterval)
		settled(t, "keyframe request", func() bool {
			return v.Stats().KeyframeRequests > reqs && v.Stats().DecodeErrors == 1
		})
		dec.mu.Lock()
		defer dec.mu.Unlock()
		if dec.resets != 0 {
			t.Fatalf("decoder reset %d times after a refused stream", dec.resets)
		}
	})
}

func TestViewerResyncAndStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dec := &fakeDecoder{}
		base := runtime.NumGoroutine()
		v, link, f := newViewerRig(t, dec)
		f.send(64, 48, 100, true, 300)
		after(statsInterval)
		settled(t, "picture", func() bool { return v.Stats().Frames == 1 })
		link.mu.Lock()
		w0 := len(link.watches)
		link.mu.Unlock()
		v.Resync()
		settled(t, "decoder reset and Watch again", func() bool {
			dec.mu.Lock()
			r := dec.resets
			dec.mu.Unlock()
			link.mu.Lock()
			defer link.mu.Unlock()
			return r >= 1 && len(link.watches) > w0
		})
		v.Stop()
		v.Stop()
		link.mu.Lock()
		lastWatch := link.watches[len(link.watches)-1]
		link.mu.Unlock()
		if lastWatch {
			t.Fatal("Stop must send Watch off")
		}
		dec.mu.Lock()
		closed := dec.closed
		dec.mu.Unlock()
		if !closed {
			t.Fatal("decoder not closed")
		}
		synctest.Wait()
		if n := runtime.NumGoroutine(); n > base {
			t.Fatalf("%d goroutines left", n-base)
		}
		// Late packets after Stop do not panic or block.
		f.send(64, 48, 100, false, 300)
	})
}

func TestViewerRejectsBadPacketsAndNeverDecodesUnasked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dec := &fakeDecoder{}
		v, _, f := newViewerRig(t, dec)
		v.Push(proto.VideoHeader{Frags: 1}, nil)
		v.Push(proto.VideoHeader{Frags: 1}, make([]byte, proto.MaxVideoChunk+1))
		// A hostile header: fragment index beyond the count.
		v.Push(proto.VideoHeader{Stream: 3, Frag: 9, Frags: 2}, []byte{1, 2, 3})
		after(time.Second)
		if v.Stats().Frames != 0 || dec.frames != 0 {
			t.Fatal("garbage reached the decoder")
		}
		_ = f
	})
}

func TestOutSize(t *testing.T) {
	for _, c := range []struct{ w, h, mw, mh, ow, oh int }{
		{1920, 1080, 1280, 720, 1280, 720},
		{1920, 1080, 4000, 4000, 1920, 1080}, // never enlarged
		{1000, 1000, 500, 800, 500, 500},
		{16, 16, 1, 1, 2, 2},
	} {
		if w, h := outSize(c.w, c.h, c.mw, c.mh); w != c.ow || h != c.oh {
			t.Fatalf("%v: %dx%d", c, w, h)
		}
	}
}

// TestPoorTrackerHysteresis drives the state machine with a fake clock.
func TestPoorTrackerHysteresis(t *testing.T) {
	var p poorTracker
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }

	// A condition that flickers (1 s on, 1 s off) never makes it poor.
	for i := 0; i < 20; i++ {
		on := i%2 == 0
		for ms := 0; ms < 1000; ms += 250 {
			if p.update(at(i*1000+ms), on, time.Time{}) {
				t.Fatalf("poor after a flickering condition at %d s", i)
			}
		}
	}
	p.reset()
	// Held for 1.5 s: poor.
	now := 100_000
	for ms := 0; ms < 1500; ms += 250 {
		if p.update(at(now+ms), true, time.Time{}) {
			t.Fatalf("poor after only %d ms", ms)
		}
	}
	if !p.update(at(now+1500), true, time.Time{}) {
		t.Fatal("not poor after 1.5 s")
	}
	// Clear for less than 2 s, then bad again: stays poor throughout.
	now += 2000
	for ms := 0; ms < 1750; ms += 250 {
		if !p.update(at(now+ms), false, time.Time{}) {
			t.Fatalf("left poor after %d ms clear", ms)
		}
	}
	if !p.update(at(now+1750), true, time.Time{}) {
		t.Fatal("poor lost on a short clear period")
	}
	// Clear for 2 s: live.
	now += 3000
	p.update(at(now), false, time.Time{})
	if !p.update(at(now+1999), false, time.Time{}) {
		t.Fatal("left poor before 2 s clear")
	}
	if p.update(at(now+2000), false, time.Time{}) {
		t.Fatal("still poor after 2 s clear")
	}
	// A known onset counts: a stall that began 2 s ago is poor 1.5 s later,
	// but it is judged from the onset, not from the first sample.
	p.reset()
	if p.update(at(10_000), true, at(8_000)) != true {
		t.Fatal("onset in the past not honoured")
	}
}

func TestLossWindowNeedsMinimumAndSustain(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	feed := func(pktPerSec, lostPerSec, secs int) bool {
		var w lossWindow
		var s lossSample
		for i := 0; i <= secs*4; i++ {
			s.at = t0.Add(time.Duration(i) * 250 * time.Millisecond)
			s.packets += uint64(pktPerSec / 4)
			s.lost += uint64(lostPerSec / 4)
			w.add(s)
		}
		return w.bad()
	}
	if feed(40, 4, 10) { // 10% but only ~200 packets/5 s is enough... checked below
		// 40 pkt/s x 5 s = 200 packets with 10% given up: that is real.
	} else {
		t.Fatal("10% unrepaired over 5 s must be poor")
	}
	if feed(10, 4, 10) {
		t.Fatal("50 packets in the window is below the minimum")
	}
	if feed(60, 0, 10) {
		t.Fatal("no loss given up must be fine")
	}
	if feed(40, 4, 2) {
		t.Fatal("a window that is not yet full must not trip")
	}
	if feed(100, 4, 10) { // 4% < 5%
		t.Fatal("4% unrepaired is below the threshold")
	}
}
