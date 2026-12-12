package music

import (
	"testing"
	"time"

	"squadvoice/internal/codec"
	"squadvoice/internal/proto"
)

// feed encodes n frames of a tone and returns the payloads (opus only).
func encodeTone(t *testing.T, n int, bitrate int) [][]byte {
	t.Helper()
	enc, err := codec.NewMusicEncoder()
	if err != nil {
		t.Fatal(err)
	}
	if err := enc.Apply(codec.MusicSettings{Bitrate: bitrate}); err != nil {
		t.Fatal(err)
	}
	var out [][]byte
	pcm := make([]float32, codec.MusicFrameValues)
	pkt := make([]byte, codec.MaxPacketBytes)
	for i := 0; i < n; i++ {
		k, err := enc.Encode(sine(pcm, i, 0.4), pkt)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, append([]byte(nil), pkt[:k]...))
	}
	return out
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

// play pushes the frames (those not in drop) 20 ms apart and pops one frame per
// push, returning the popped frames' energy.
func play(t *testing.T, l *Listener, clk *clock, frames [][]byte, drop map[int]bool, epoch uint8, onTick func(i int)) []float64 {
	t.Helper()
	var out []float64
	pcm := make([]float32, codec.MusicFrameValues)
	for i, f := range frames {
		if !drop[i] {
			l.Push(proto.MusicAudioHeader{Epoch: epoch, Seq: uint16(i), TS: uint32(i * 20)}, f)
		}
		if onTick != nil {
			onTick(i)
		}
		l.Pop(pcm)
		out = append(out, rms(pcm))
		clk.t = clk.t.Add(20 * time.Millisecond)
	}
	return out
}

func newTestListener(t *testing.T) (*Listener, *clock) {
	t.Helper()
	clk := &clock{t: time.Unix(1000, 0)}
	l, err := NewListener(clk.now)
	if err != nil {
		t.Fatal(err)
	}
	return l, clk
}

func TestListenerPlaysWithABufferOf250To400ms(t *testing.T) {
	l, clk := newTestListener(t)
	frames := encodeTone(t, 100, 96000)
	e := play(t, l, clk, frames, nil, 1, nil)
	// Silent while buffering for at least 250 ms, then sound.
	first := -1
	for i, v := range e {
		if v > 0.05 {
			first = i
			break
		}
	}
	if first < MinTargetFrames-2 || first > MaxTargetFrames+2 {
		t.Fatalf("playout starts after %d frames (%d ms), want 250..400 ms", first, first*20)
	}
	for i := first; i < len(e)-1; i++ {
		if e[i] < 0.05 {
			t.Fatalf("a hole in a clean stream at frame %d", i)
		}
	}
	st := l.Stats()
	if st.Jitter.TargetFrames < MinTargetFrames || st.Jitter.TargetFrames > MaxTargetFrames || st.Frames != 100 || st.Jitter.Concealed != 0 {
		t.Fatalf("stats %+v", st)
	}
	if !l.Flowing() {
		t.Fatal("not flowing")
	}
}

func TestListenerNackRepairsLoss(t *testing.T) {
	l, clk := newTestListener(t)
	frames := encodeTone(t, 200, 96000)
	drop := map[int]bool{}
	for i := 30; i < 190; i += 7 {
		drop[i] = true // about 14% loss, single frames
	}
	var asked []uint16
	var pending [][]uint16
	buf := make([]uint16, 0, proto.MaxMusicNacks)
	play(t, l, clk, frames, drop, 2, func(i int) {
		_, nk := l.DueNacks(buf[:0])
		if len(nk) > 0 {
			asked = append(asked, nk...)
			pending = append(pending, append([]uint16(nil), nk...))
		}
		// The repair comes 40 ms (two frames) after the ask.
		if len(pending) > 0 && i%2 == 0 {
			for _, seqs := range pending {
				for _, s := range seqs {
					if drop[int(s)] {
						l.Push(proto.MusicAudioHeader{Epoch: 2, Seq: s}, frames[s])
						delete(drop, int(s))
					}
				}
			}
			pending = nil
		}
	})
	st := l.Stats()
	if len(asked) < 15 {
		t.Fatalf("only %d frames asked for", len(asked))
	}
	if st.Jitter.Concealed > 3 {
		t.Fatalf("%d frames concealed although every ask was answered in time", st.Jitter.Concealed)
	}
	t.Logf("asked %d, concealed %d, played %d", len(asked), st.Jitter.Concealed, st.Jitter.Played)
}

func TestListenerConcealsWhatIsNotRepaired(t *testing.T) {
	l, clk := newTestListener(t)
	frames := encodeTone(t, 120, 96000)
	drop := map[int]bool{50: true, 51: true, 80: true}
	e := play(t, l, clk, frames, drop, 1, func(int) {
		l.DueNacks(make([]uint16, 0, 8)) // asks, nobody answers
	})
	st := l.Stats()
	if st.Jitter.Concealed != 3 {
		t.Fatalf("concealed %d, want 3", st.Jitter.Concealed)
	}
	for i := 40; i < len(e)-5; i++ {
		if i < 45 {
			continue
		}
		if e[i] == 0 {
			t.Fatalf("silence at %d: loss was not concealed", i)
		}
	}
}

func TestListenerEpochChangeAndDTX(t *testing.T) {
	l, clk := newTestListener(t)
	frames := encodeTone(t, 60, 96000)
	play(t, l, clk, frames, nil, 1, nil)
	// A new epoch restarts: sequence numbers may start anywhere, no NACK for the jump.
	_, nk := l.DueNacks(make([]uint16, 0, 8))
	if len(nk) != 0 {
		t.Fatal("nack on a clean stream")
	}
	l.Push(proto.MusicAudioHeader{Epoch: 9, Seq: 5000}, frames[0])
	if e, nk := l.DueNacks(make([]uint16, 0, 8)); e != 9 || len(nk) != 0 {
		t.Fatalf("epoch %d nacks %v", e, nk)
	}
	// DTX ends the run: not flowing at once.
	l.Push(proto.MusicAudioHeader{Epoch: 9, Seq: 5001, Flags: proto.MusicDTX}, frames[1])
	if l.Flowing() {
		t.Fatal("still flowing after the end of the run")
	}
	l.Push(proto.MusicAudioHeader{Epoch: 9, Seq: 5002}, frames[2])
	if !l.Flowing() {
		t.Fatal("not flowing after sound returned")
	}
	clk.t = clk.t.Add(time.Second)
	if l.Flowing() {
		t.Fatal("flowing a second after the last frame")
	}
	l.Reset()
	if l.Flowing() || l.Pop(make([]float32, codec.MusicFrameValues)) {
		t.Fatal("reset listener plays")
	}
}

func TestListenerHotPathDoesNotAllocate(t *testing.T) {
	l, clk := newTestListener(t)
	frames := encodeTone(t, 150, 96000)
	pcm := make([]float32, codec.MusicFrameValues)
	buf := make([]uint16, 0, 8)
	i := 0
	// Warm up: fill the buffer and let the run start.
	for ; i < 40; i++ {
		l.Push(proto.MusicAudioHeader{Epoch: 1, Seq: uint16(i)}, frames[i])
		l.Pop(pcm)
		clk.t = clk.t.Add(20 * time.Millisecond)
	}
	a := testing.AllocsPerRun(100, func() {
		l.Push(proto.MusicAudioHeader{Epoch: 1, Seq: uint16(i)}, frames[i%len(frames)])
		l.DueNacks(buf[:0])
		l.Pop(pcm)
		i++
		clk.t = clk.t.Add(20 * time.Millisecond)
	})
	if a != 0 {
		t.Fatalf("%v allocations per frame", a)
	}
}

// The listener takes frames up to proto.MaxMusicAudio (a 320 kbit/s frame is
// about 800 bytes), not beyond.
func TestListenerAcceptsLargeFrames(t *testing.T) {
	l, err := NewListener(nil)
	if err != nil {
		t.Fatal(err)
	}
	frame := make([]byte, proto.MaxMusicAudio)
	frame[0] = 0xFC
	l.Push(proto.MusicAudioHeader{Epoch: 1, Seq: 1}, frame)
	if r := l.buf.Stats().Rejected; r != 0 {
		t.Fatalf("a %d-byte frame was rejected", len(frame))
	}
	l.Push(proto.MusicAudioHeader{Epoch: 1, Seq: 2}, make([]byte, proto.MaxMusicAudio+1))
	if r := l.buf.Stats().Rejected; r != 1 {
		t.Fatalf("rejected %d, want the oversized frame only", r)
	}
}
