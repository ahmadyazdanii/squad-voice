package jitter

import (
	"math"
	"math/rand"
	"testing"
	"time"

	"squadvoice/internal/codec"
)

const musicLen = codec.MusicFrameValues

func musicCfg() Config {
	return Config{FrameLen: musicLen, MaxPacket: codec.MaxPacketBytes, MinTarget: 4, MaxTarget: 7, BaseMs: 80}
}

// A stereo buffer with the music settings starts playing after about 80 ms,
// never goes beyond 140 ms and takes packets up to MaxPacketBytes.
func TestMusicBufferTargetsAndSizes(t *testing.T) {
	b := NewWith(&fakeDec{}, musicCfg())
	if got := b.Target(); got != 4 {
		t.Fatalf("initial target %d frames, want 4 (80 ms)", got)
	}
	big := make([]byte, codec.MaxPacketBytes)
	big[0], big[1] = 0, 1
	b.Push(1, 0, big, t0)
	if b.Stats().Rejected != 0 {
		t.Fatal("a 400-byte packet was rejected")
	}
	b.Push(2, 0, make([]byte, codec.MaxPacketBytes+1), t0)
	if b.Stats().Rejected != 1 {
		t.Fatal("an oversized packet was accepted")
	}
	// Heavy jitter pushes the target to the cap, not beyond.
	b = NewWith(&fakeDec{}, musicCfg())
	b.jit = 500
	b.anchor(10)
	if got := b.Target(); got != 7 {
		t.Fatalf("target under heavy jitter %d frames, want the cap 7 (140 ms)", got)
	}
	b.jit = 0
	b.SetExtra(20)
	b.anchor(10)
	if got := b.Target(); got != 4+20 {
		t.Fatalf("target with extra %d, want the base 4 plus the extra 20", got)
	}
}

func TestMusicBufferPopsStereoFrames(t *testing.T) {
	b := NewWith(&fakeDec{}, musicCfg())
	pcm := make([]float32, musicLen)
	for i := 0; i < 6; i++ {
		b.Push(uint16(100+i), 0, []byte{0, byte(100 + i), 0}, t0.Add(time.Duration(i)*20*time.Millisecond))
	}
	// The first pops buffer until the target is reached, then frames play in order.
	var played []float32
	for i := 0; i < 8; i++ {
		if b.Pop(pcm) == Played {
			played = append(played, pcm[musicLen-1])
		}
	}
	if len(played) < 5 || played[0] != 100 || played[1] != 101 {
		t.Fatalf("played %v", played)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("a mono sized buffer must be refused")
		}
	}()
	b.Pop(make([]float32, FrameSamples))
}

// Real stereo Opus through the buffer with random loss: the lost frames are
// recovered from FEC or concealed, the output has no holes in the tone and
// the counters add up.
func TestMusicBufferLossWithRealCodec(t *testing.T) {
	const frames = 400
	rng := rand.New(rand.NewSource(7))
	enc, err := codec.NewMusicEncoder()
	if err != nil {
		t.Fatal(err)
	}
	if err := enc.Apply(codec.MusicSettings{Bitrate: codec.MusicBitrate, FEC: true, LossPct: 10}); err != nil {
		t.Fatal(err)
	}
	dec, err := codec.NewMusicDecoder()
	if err != nil {
		t.Fatal(err)
	}
	b := NewWith(dec, musicCfg())

	in := make([]float32, musicLen)
	pcm := make([]float32, musicLen)
	var pkt [codec.MaxPacketBytes]byte
	lost, sent := 0, 0
	prevLost := false
	var playedRMS, silentFrames int
	phase := 0
	for f := 0; f < frames; f++ {
		for i := 0; i < codec.FrameSamples; i++ {
			v := float32(0.4 * math.Sin(2*math.Pi*440*float64(phase)/48000))
			in[2*i], in[2*i+1] = v, -v
			phase++
		}
		n, err := enc.Encode(in, pkt[:])
		if err != nil {
			t.Fatal(err)
		}
		// About 8% random loss, never two packets in a row.
		if f > 20 && !prevLost && rng.Float64() < 0.08 {
			lost++
			prevLost = true
		} else {
			prevLost = false
			b.Push(uint16(f), 0, pkt[:n], t0.Add(time.Duration(f)*20*time.Millisecond))
			sent++
		}
		st := b.Pop(pcm)
		if f > 20 {
			switch st {
			case Silence:
				silentFrames++
			default:
				var e float64
				for _, v := range pcm {
					e += float64(v) * float64(v)
				}
				if e/float64(len(pcm)) > 0.01 {
					playedRMS++
				}
			}
		}
	}
	s := b.Stats()
	t.Logf("lost %d of %d: played %d recovered(FEC) %d concealed(PLC) %d late %d silent pops %d (music at 96k is CELT: no in-band FEC data, so PLC repairs)",
		lost, frames, s.Played, s.Recovered, s.Concealed, s.Late, silentFrames)
	if lost < 10 {
		t.Fatalf("test did not lose enough packets (%d)", lost)
	}
	if s.Recovered+s.Concealed < uint64(lost)*7/10 {
		t.Errorf("only %d of %d lost frames were repaired", s.Recovered+s.Concealed, lost)
	}
	if silentFrames > 3 {
		t.Errorf("%d silent frames in a continuous tone with repair", silentFrames)
	}
	if s.DecodeErrors != 0 {
		t.Errorf("%d decode errors", s.DecodeErrors)
	}
	if playedRMS < (frames-20)*9/10 {
		t.Errorf("only %d frames carried the tone", playedRMS)
	}
}

// A DTX frame ends the run; the next packet starts a new one without PLC
// filling the gap, and the sequence stays contiguous.
func TestMusicBufferDTXGap(t *testing.T) {
	b := NewWith(&fakeDec{}, musicCfg())
	pcm := make([]float32, musicLen)
	at := t0
	for i := 0; i < 6; i++ {
		fl := byte(0)
		if i == 5 {
			fl = FlagLast
		}
		b.Push(uint16(i), fl, []byte{0, byte(i), 0}, at)
		at = at.Add(20 * time.Millisecond)
	}
	for i := 0; i < 12; i++ {
		b.Pop(pcm)
	}
	conc := b.Stats().Concealed
	for i := 0; i < 50; i++ { // a second of silence: nothing is concealed
		if st := b.Pop(pcm); st != Silence {
			t.Fatalf("pop %d after the DTX frame gave %v", i, st)
		}
	}
	if b.Stats().Concealed != conc {
		t.Fatal("PLC ran through the DTX pause")
	}
	for i := 6; i < 14; i++ {
		b.Push(uint16(i), 0, []byte{0, byte(i), 0}, at)
		at = at.Add(20 * time.Millisecond)
	}
	got := 0
	for i := 0; i < 14; i++ {
		if b.Pop(pcm) == Played {
			got++
		}
	}
	if got < 8 {
		t.Fatalf("resumed run played %d frames, want 8", got)
	}
}

func TestMusicBufferTrim(t *testing.T) {
	b := NewWith(&fakeDec{}, musicCfg())
	pcm := make([]float32, musicLen)
	for i := 0; i < 9; i++ {
		b.Push(uint16(i), 0, []byte{0, byte(i), 0}, t0.Add(time.Duration(i)*20*time.Millisecond))
	}
	b.Pop(pcm) // starts playing
	d0 := b.Depth()
	n := b.Trim(100)
	if n <= 0 || b.Depth() >= d0 || b.Depth() < b.Target()-1 {
		t.Fatalf("trimmed %d: depth %d -> %d (target %d)", n, d0, b.Depth(), b.Target())
	}
}
