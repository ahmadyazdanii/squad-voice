package vstream

import (
	"bytes"
	"container/heap"
	"math/rand"
	"testing"
	"time"
)

type simEvent struct {
	at  time.Time
	seq int // tie breaker keeps the order stable
	pkt Packet
	// nack, when non-nil, is a feedback message travelling to the sender.
	nack []uint16
	key  bool
}

type simQueue []simEvent

func (q simQueue) Len() int { return len(q) }
func (q simQueue) Less(i, j int) bool {
	if q[i].at.Equal(q[j].at) {
		return q[i].seq < q[j].seq
	}
	return q[i].at.Before(q[j].at)
}
func (q simQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *simQueue) Push(x any)   { *q = append(*q, x.(simEvent)) }
func (q *simQueue) Pop() any {
	old := *q
	e := old[len(old)-1]
	*q = old[:len(old)-1]
	return e
}

type simCfg struct {
	name       string
	loss       float64 // forward packet loss
	nackLoss   float64 // loss of feedback messages
	dup        float64
	delay      time.Duration // one way base delay
	jitter     time.Duration // uniform extra delay, produces reordering
	frames     int
	startSeq   uint16
	startFrame uint16
	minRatio   float64 // minimum fraction of frames that must be delivered
}

// runSim sends frames through a lossy, reordering link to an Assembler with
// NACK feedback and keyframe requests, and checks every delivery invariant.
func runSim(t *testing.T, cfg simCfg, seed int64) (delivered, sent int) {
	rng := rand.New(rand.NewSource(seed))
	pz := NewPacketizer(3)
	pz.seq, pz.frame = cfg.startSeq, cfg.startFrame
	as := NewAssembler()
	as.SetRTT(2 * cfg.delay)

	var q simQueue
	order := 0
	push := func(e simEvent) {
		order++
		e.seq = order
		heap.Push(&q, e)
	}
	link := func(now time.Time) time.Time {
		d := cfg.delay
		if cfg.jitter > 0 {
			d += time.Duration(rng.Int63n(int64(cfg.jitter)))
		}
		return now.Add(d)
	}
	transmit := func(now time.Time, p Packet) {
		if rng.Float64() < cfg.loss {
			return
		}
		p.Data = bytes.Clone(p.Data)
		push(simEvent{at: link(now), pkt: p})
		if rng.Float64() < cfg.dup {
			push(simEvent{at: link(now).Add(ms(3)), pkt: p})
		}
	}

	originals := map[uint16][]byte{}
	keys := map[uint16]bool{}
	frameGap := time.Second / 30
	nextFrame := t0
	forceKey := false
	var prev uint16
	haveDelivered := false
	end := t0.Add(time.Duration(cfg.frames)*frameGap + 3*time.Second)

	for now := t0; now.Before(end); now = now.Add(time.Millisecond) {
		// Sender.
		if sent < cfg.frames && !now.Before(nextFrame) {
			key := sent%90 == 0 || forceKey
			forceKey = false
			size := 200 + rng.Intn(30000)
			if key {
				size += 20000
			}
			au := payload(rng.Int(), size)
			num := pz.frame
			pkts, err := pz.Packetize(nil, au, key, uint32(now.UnixMilli()))
			if err != nil {
				t.Fatal(err)
			}
			originals[num], keys[num] = au, key
			for _, p := range pkts {
				transmit(now, p)
			}
			sent++
			nextFrame = nextFrame.Add(frameGap)
		}
		// Link.
		for len(q) > 0 && !q[0].at.After(now) {
			e := heap.Pop(&q).(simEvent)
			switch {
			case e.key:
				forceKey = true
			case e.nack != nil:
				for _, r := range pz.Retransmit(nil, e.nack) {
					transmit(now, r)
				}
			default:
				for _, f := range as.Push(e.pkt, now) {
					orig, ok := originals[f.Num]
					if !ok {
						t.Fatalf("seed %d: delivered unknown frame %d", seed, f.Num)
					}
					if !bytes.Equal(f.Data, orig) || f.Key != keys[f.Num] {
						t.Fatalf("seed %d: frame %d corrupted or mislabeled", seed, f.Num)
					}
					step := uint16(0)
					if haveDelivered {
						step = f.Num - prev
						if step == 0 || step > 32768 {
							t.Fatalf("seed %d: frame %d delivered after %d (reorder/duplicate)", seed, f.Num, prev)
						}
					}
					if (!haveDelivered || step != 1) && !f.Key {
						t.Fatalf("seed %d: delta frame %d after %d breaks the decoding chain", seed, f.Num, prev)
					}
					prev, haveDelivered = f.Num, true
					delivered++
				}
			}
		}
		// Viewer timers.
		if now.Sub(t0)%ms(5) == 0 {
			fb := as.Poll(now)
			if len(fb.Nacks) > 0 && rng.Float64() >= cfg.nackLoss {
				push(simEvent{at: link(now), nack: append([]uint16(nil), fb.Nacks...)})
			}
			if fb.KeyframeRequest && rng.Float64() >= cfg.nackLoss {
				push(simEvent{at: link(now), key: true})
			}
			if st := as.Stats(now); st.InFlight > MaxFramesInFlight || st.Buffered > MaxBuffered || st.Missing > maxMissing {
				t.Fatalf("seed %d: bounds exceeded: %+v", seed, st)
			}
		}
	}
	if st := as.Stats(end); st.InFlight != 0 || st.Missing != 0 {
		t.Fatalf("seed %d: state left behind after drain: %+v", seed, st)
	}
	return delivered, sent
}

func TestSimulation(t *testing.T) {
	tests := []simCfg{
		{name: "clean", delay: ms(20), frames: 300, minRatio: 1},
		{name: "wrap clean", delay: ms(20), frames: 300, startSeq: 65000, startFrame: 65400, minRatio: 1},
		{name: "reorder only", delay: ms(20), jitter: ms(30), frames: 300, minRatio: 1},
		{name: "duplicates", delay: ms(20), dup: 0.2, frames: 300, minRatio: 1},
		{name: "1pct loss", loss: 0.01, delay: ms(25), jitter: ms(5), frames: 400, minRatio: 0.9},
		{name: "5pct loss reorder dup", loss: 0.05, dup: 0.05, delay: ms(30), jitter: ms(20), frames: 400,
			startSeq: 65200, startFrame: 65450, minRatio: 0.8},
		{name: "5pct loss lossy feedback", loss: 0.05, nackLoss: 0.3, delay: ms(30), jitter: ms(10), frames: 400, minRatio: 0.3},
		{name: "15pct loss", loss: 0.15, delay: ms(40), jitter: ms(20), frames: 400, minRatio: 0.1},
		{name: "30pct loss", loss: 0.30, nackLoss: 0.2, delay: ms(40), jitter: ms(40), dup: 0.1, frames: 300, minRatio: 0},
		{name: "huge jitter", loss: 0.02, delay: ms(10), jitter: ms(200), frames: 300, minRatio: 0.3},
	}
	for _, cfg := range tests {
		t.Run(cfg.name, func(t *testing.T) {
			var total, sent int
			for seed := int64(1); seed <= 4; seed++ {
				d, s := runSim(t, cfg, seed)
				total += d
				sent += s
			}
			ratio := float64(total) / float64(sent)
			t.Logf("delivered %d/%d (%.1f%%)", total, sent, 100*ratio)
			if ratio < cfg.minRatio {
				t.Fatalf("delivery ratio %.2f below %.2f", ratio, cfg.minRatio)
			}
		})
	}
}
