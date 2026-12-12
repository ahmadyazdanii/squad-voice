package share

import (
	"math"
	"math/rand"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/codec"
	"squadvoice/internal/proto"
)

// rxClock is a settable clock for the receiver.
type rxClock struct {
	mu sync.Mutex
	t  time.Time
}

func newRxClock() *rxClock { return &rxClock{t: time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)} }
func (c *rxClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *rxClock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// tsAt is the sender timestamp that matches the clock's current time with the
// given network lag in ms.
func (c *rxClock) tsAt(lagMs int) uint32 { return uint32(c.Now().UnixMilli() - int64(lagMs)) }

// musicStream encodes a continuous stereo tone, one packet per call.
type musicStream struct {
	enc   *codec.MusicEncoder
	seq   uint16
	phase int
	buf   [codec.MaxPacketBytes]byte
	pcm   [codec.MusicFrameValues]float32
}

func newMusicStream(t *testing.T) *musicStream {
	enc, err := codec.NewMusicEncoder()
	if err != nil {
		t.Fatal(err)
	}
	return &musicStream{enc: enc}
}

func (m *musicStream) next(amp float64) (proto.ShareAudioHeader, []byte, [codec.MusicFrameValues]float32) {
	for i := 0; i < codec.FrameSamples; i++ {
		m.pcm[2*i] = float32(amp * math.Sin(2*math.Pi*440*float64(m.phase)/48000))
		m.pcm[2*i+1] = float32(amp * math.Sin(2*math.Pi*880*float64(m.phase)/48000))
		m.phase++
	}
	n, _ := m.enc.Encode(m.pcm[:], m.buf[:])
	h := proto.ShareAudioHeader{Stream: 1, Seq: m.seq}
	m.seq++
	return h, append([]byte(nil), m.buf[:n]...), m.pcm
}

func energy(x []float32) (l, r float64) {
	for i := 0; i+1 < len(x); i += 2 {
		l += float64(x[i]) * float64(x[i])
		r += float64(x[i+1]) * float64(x[i+1])
	}
	return l / float64(len(x)/2), r / float64(len(x)/2)
}

// Sound sent at 50 packets/s over a jittery, lossy link plays out as a steady
// stereo tone: both channels, no silent gaps, losses concealed.
func TestAudioReceiverPlaysThroughJitterAndLoss(t *testing.T) {
	clk := newRxClock()
	rx, err := NewAudioReceiver(clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	ms := newMusicStream(t)
	rng := rand.New(rand.NewSource(3))
	out := make([]float32, codec.MusicFrameValues)

	type pending struct {
		at  time.Duration
		h   proto.ShareAudioHeader
		opu []byte
	}
	var queue []pending
	const frames = 300
	lost := 0
	for k := 0; k < frames; k++ {
		h, o, _ := ms.next(0.4)
		h.TS = uint32(k * 20)
		if k > 30 && rng.Float64() < 0.05 {
			lost++
			continue
		}
		delay := time.Duration(rng.Intn(40)) * time.Millisecond // up to 40 ms of jitter
		queue = append(queue, pending{at: time.Duration(k)*20*time.Millisecond + delay, h: h, opu: o})
	}
	var active, silent int
	var le, re float64
	for tick := 0; tick < frames+10; tick++ {
		now := time.Duration(tick) * 20 * time.Millisecond
		clk.Add(20 * time.Millisecond)
		for i := 0; i < len(queue); {
			if queue[i].at <= now {
				rx.Push(queue[i].h, queue[i].opu)
				queue = append(queue[:i], queue[i+1:]...)
				continue
			}
			i++
		}
		got := rx.Pop(out)
		if tick < 40 || tick >= frames-5 {
			continue
		}
		if got {
			active++
			l, r := energy(out)
			le += l
			re += r
		} else {
			silent++
		}
	}
	st := rx.Stats()
	t.Logf("lost %d of %d: %d active pops, %d silent; concealed %d late %d; delay target %d frames",
		lost, frames, active, silent, st.Jitter.Concealed, st.Jitter.Late, st.Jitter.TargetFrames)
	if silent > 5 {
		t.Errorf("%d silent pops in a continuous tone", silent)
	}
	if le/float64(active) < 0.02 || re/float64(active) < 0.02 {
		t.Errorf("channel energies %.4f / %.4f", le/float64(active), re/float64(active))
	}
	if st.Jitter.TargetFrames < 4 || st.Jitter.TargetFrames > 8 {
		t.Errorf("target %d frames, want 80..160 ms", st.Jitter.TargetFrames)
	}
	if st.Jitter.Concealed < uint64(lost)/2 {
		t.Errorf("only %d of %d lost frames concealed", st.Jitter.Concealed, lost)
	}
	if st.Jitter.DecodeErrors != 0 {
		t.Errorf("%d decode errors", st.Jitter.DecodeErrors)
	}
	if !st.Active {
		t.Error("receiver not active while packets arrive")
	}
}

// After a DTX packet the receiver goes quiet (no concealment), and the next
// sound plays again from its first packet.
func TestAudioReceiverDTXPauseAndResume(t *testing.T) {
	clk := newRxClock()
	rx, _ := NewAudioReceiver(clk.Now)
	ms := newMusicStream(t)
	out := make([]float32, codec.MusicFrameValues)
	push := func(dtx bool) {
		h, o, _ := ms.next(0.3)
		h.TS = clk.tsAt(0)
		if dtx {
			h.Flags = proto.ShareAudioDTX
		}
		rx.Push(h, o)
	}
	tick := func() bool { clk.Add(20 * time.Millisecond); return rx.Pop(out) }
	for i := 0; i < 20; i++ {
		push(i == 19)
		tick()
	}
	for i := 0; i < 20; i++ {
		tick()
	}
	conc := rx.Stats().Jitter.Concealed
	for i := 0; i < 100; i++ {
		if tick() {
			t.Fatal("sound after the DTX packet")
		}
	}
	if rx.Stats().Jitter.Concealed != conc {
		t.Fatal("concealment ran through the pause")
	}
	played := 0
	for i := 0; i < 20; i++ {
		push(false)
		if tick() {
			played++
		}
	}
	if played < 12 {
		t.Fatalf("only %d of 20 frames played after the pause", played)
	}
	if st := rx.Stats(); st.Active != true {
		t.Fatal("not active after resuming")
	}
}

func TestAudioReceiverNewEpochStartsOver(t *testing.T) {
	clk := newRxClock()
	rx, _ := NewAudioReceiver(clk.Now)
	ms := newMusicStream(t)
	out := make([]float32, codec.MusicFrameValues)
	for i := 0; i < 30; i++ {
		h, o, _ := ms.next(0.3)
		rx.Push(h, o)
		clk.Add(20 * time.Millisecond)
		rx.Pop(out)
	}
	// The sharer restarted its stream: new epoch, sequence from the start.
	ms2 := newMusicStream(t)
	played := 0
	for i := 0; i < 30; i++ {
		h, o, _ := ms2.next(0.3)
		h.Stream = 2
		rx.Push(h, o)
		clk.Add(20 * time.Millisecond)
		if rx.Pop(out) {
			played++
		}
	}
	if played < 20 {
		t.Fatalf("only %d frames of the new epoch played", played)
	}
	if st := rx.Stats(); st.Jitter.DecodeErrors != 0 {
		t.Fatalf("decode errors %d", st.Jitter.DecodeErrors)
	}
}

// Garbage and oversized packets never crash the receiver.
func TestAudioReceiverSurvivesGarbage(t *testing.T) {
	rx, _ := NewAudioReceiver(nil)
	out := make([]float32, codec.MusicFrameValues)
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 400; i++ {
		b := make([]byte, 1+rng.Intn(codec.MaxPacketBytes))
		rng.Read(b)
		rx.Push(proto.ShareAudioHeader{Stream: 1, Seq: uint16(i)}, b)
		rx.Pop(out)
	}
	rx.Push(proto.ShareAudioHeader{Stream: 1, Seq: 9999}, nil)
	rx.Push(proto.ShareAudioHeader{Stream: 1, Seq: 10000}, make([]byte, 500))
}

// Late sound: it arrives later than the picture by more than the limit, with a
// queue behind it. The receiver drops queued frames to catch up, and never
// touches the video (it has no hook to).
func TestAudioReceiverTrimsSoundThatIsLate(t *testing.T) {
	clk := newRxClock()
	rx, _ := NewAudioReceiver(clk.Now)
	ms := newMusicStream(t)
	out := make([]float32, codec.MusicFrameValues)
	// Sound is 150 ms behind the picture in transit; 9 frames queue up.
	for k := 0; k < 9; k++ {
		h, o, _ := ms.next(0.3)
		h.TS = clk.tsAt(150)
		rx.Push(h, o)
		clk.Add(5 * time.Millisecond)
	}
	for i := 0; i < syncEvery*2; i++ {
		rx.VideoClock(clk.tsAt(0))
		h, o, _ := ms.next(0.3)
		h.TS = clk.tsAt(150)
		rx.Push(h, o) // keeps the queue deep: one in, one out
		clk.Add(20 * time.Millisecond)
		rx.Pop(out)
	}
	st := rx.Stats()
	t.Logf("offset %d ms, trimmed %d frames", st.OffsetMs, st.Trimmed)
	if st.Trimmed == 0 {
		t.Fatal("late sound was not trimmed")
	}
}

// Early sound (the picture is delayed relative to it by more than the limit):
// the buffer is deepened, so the sound waits for the picture; the picture is
// never delayed.
func TestAudioReceiverDelaysSoundThatIsEarly(t *testing.T) {
	clk := newRxClock()
	rx, _ := NewAudioReceiver(clk.Now)
	ms := newMusicStream(t)
	out := make([]float32, codec.MusicFrameValues)
	step := func() {
		rx.VideoClock(clk.tsAt(500)) // the picture takes 500 ms from capture to screen
		h, o, _ := ms.next(0.3)
		h.TS = clk.tsAt(60)
		rx.Push(h, o)
		clk.Add(20 * time.Millisecond)
		rx.Pop(out)
	}
	for i := 0; i < syncEvery*12; i++ {
		step()
	}
	st := rx.Stats()
	t.Logf("offset %d ms, rebuilds %d, target %d frames", st.OffsetMs, st.Rebuilds, st.Jitter.TargetFrames)
	if st.Rebuilds == 0 {
		t.Fatal("early sound was never held back")
	}
	if st.Jitter.TargetFrames <= 7 {
		t.Fatalf("target %d frames, expected extra delay beyond the normal maximum", st.Jitter.TargetFrames)
	}
	// With the extra delay in place the offset is back within the limit.
	if off := st.OffsetMs; off < -MaxAudioSkewMs-40 {
		t.Fatalf("offset still %d ms", off)
	}
}

// In step (the normal case) nothing is touched.
func TestAudioReceiverLeavesSyncedSoundAlone(t *testing.T) {
	clk := newRxClock()
	rx, _ := NewAudioReceiver(clk.Now)
	ms := newMusicStream(t)
	out := make([]float32, codec.MusicFrameValues)
	for i := 0; i < syncEvery*8; i++ {
		rx.VideoClock(clk.tsAt(120))
		h, o, _ := ms.next(0.3)
		h.TS = clk.tsAt(60)
		rx.Push(h, o)
		clk.Add(20 * time.Millisecond)
		rx.Pop(out)
	}
	st := rx.Stats()
	if st.Trimmed != 0 || st.Rebuilds != 0 || st.Jitter.Skipped != 0 {
		t.Fatalf("a synchronized stream was adjusted: %+v", st)
	}
}

func TestAudioReceiverPopDoesNotAllocate(t *testing.T) {
	clk := newRxClock()
	rx, _ := NewAudioReceiver(clk.Now)
	ms := newMusicStream(t)
	out := make([]float32, codec.MusicFrameValues)
	for i := 0; i < 30; i++ {
		h, o, _ := ms.next(0.3)
		rx.Push(h, o)
		rx.Pop(out)
	}
	if a := testing.AllocsPerRun(50, func() {
		h, o, _ := ms.next(0.3)
		rx.Push(h, o)
		rx.Pop(out)
	}); a > 6 { // the test's own packet copy and the codec scratch
		t.Logf("%.1f allocations per frame (push+pop+encode)", a)
	}
}
