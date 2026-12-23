package aec

import (
	"math"
	"testing"
	"testing/synctest"
	"time"
)

// runFlushed feeds the canceller like run, but waits for the delay worker
// after every frame so that the result does not depend on the scheduler.
func runFlushed(c *Canceller, mic, ref []float32) []float32 {
	out := make([]float32, len(mic))
	for s := 0; s+FrameSize <= len(mic); s += FrameSize {
		c.Process(mic[s:s+FrameSize], ref[s:s+FrameSize], out[s:s+FrameSize])
		c.Flush()
	}
	return out
}

func TestAsyncDelayCancels(t *testing.T) {
	for _, delay := range []float64{10, 100, 250} {
		ref, echo, mic := farScene(14, 1, delay, 0.3)
		c := New(Config{AsyncDelay: true})
		out := runFlushed(c, mic, ref)
		c.Close()
		e := erle(echo, out, c.Latency(), 4, 14)
		st := c.Stats()
		t.Logf("delay %3.0f ms: ERLE %.1f dB, estimate %.2f ms", delay, e, st.DelayMs)
		if e < 25 {
			t.Errorf("delay %.0f ms: ERLE %.1f dB < 25 dB", delay, e)
		}
		if math.Abs(st.DelayMs-delay) > 1 {
			t.Errorf("delay %.0f ms: estimate %.2f ms", delay, st.DelayMs)
		}
	}
}

// Without any waiting the worker runs concurrently; the echo must still go.
func TestAsyncDelayFreeRunning(t *testing.T) {
	ref, echo, mic := farScene(14, 3, 120, 0.3)
	synctest.Test(t, func(t *testing.T) {
		c := New(Config{AsyncDelay: true})
		defer c.Close()
		out := make([]float32, len(mic))
		for s := 0; s+FrameSize <= len(mic); s += FrameSize {
			c.Process(mic[s:s+FrameSize], ref[s:s+FrameSize], out[s:s+FrameSize])
			// The real thing runs at 50 frames/s. The bubble's clock moves on
			// only when the worker is idle, so it never falls behind here,
			// however slow the machine is.
			time.Sleep(20 * time.Millisecond)
		}
		if e := erle(echo, out, c.Latency(), 4, 14); e < 25 {
			t.Errorf("ERLE %.1f dB < 25 dB", e)
		}
	})
}

func TestAsyncMatchesSyncDelayEstimate(t *testing.T) {
	ref, _, mic := farScene(10, 5, 80, 0.3)
	a := New(Config{AsyncDelay: true})
	defer a.Close()
	s := New(Config{})
	runFlushed(a, mic, ref)
	run(s, mic, ref)
	if da, ds := a.Stats().DelayMs, s.Stats().DelayMs; math.Abs(da-ds) > 0.5 {
		t.Errorf("async delay %.2f ms, sync %.2f ms", da, ds)
	}
}

func TestAsyncResetDropsStaleEstimate(t *testing.T) {
	ref, _, mic := farScene(6, 1, 100, 0.3)
	c := New(Config{AsyncDelay: true})
	defer c.Close()
	out := make([]float32, FrameSize)
	for s := 0; s+FrameSize <= len(mic); s += FrameSize {
		c.Process(mic[s:s+FrameSize], ref[s:s+FrameSize], out)
	}
	c.Reset()
	c.Flush()
	if c.Stats().DelayLocked {
		t.Error("delay still locked after Reset")
	}
	// The result of a job that was running during Reset must not apply.
	c.Process(mic[:FrameSize], ref[:FrameSize], out)
	if c.Stats().DelayLocked {
		t.Error("a stale estimate was applied after Reset")
	}
}

func TestAsyncNoAllocations(t *testing.T) {
	ref, _, mic := farScene(4, 1, 100, 0.3)
	c := New(Config{AsyncDelay: true})
	defer c.Close()
	runFlushed(c, mic, ref)
	out := make([]float32, FrameSize)
	i := 0
	allocs := testing.AllocsPerRun(300, func() {
		o := (i % (len(mic)/FrameSize - 1)) * FrameSize
		c.Process(mic[o:o+FrameSize], ref[o:o+FrameSize], out)
		i++
	})
	if allocs != 0 {
		t.Errorf("Process allocates %.1f times per frame", allocs)
	}
}

func TestCloseKeepsWorking(t *testing.T) {
	ref, echo, mic := farScene(12, 1, 100, 0.3)
	c := New(Config{AsyncDelay: true})
	c.Close()
	c.Close()
	out := run(c, mic, ref)
	if e := erle(echo, out, c.Latency(), 4, 12); e < 25 {
		t.Errorf("ERLE after Close %.1f dB", e)
	}
}

// BenchmarkProcessEstimatorFrame measures the frame that starts the delay
// estimate (every 12th): the cost on the audio thread, with the estimate
// itself on the worker (async) or in the call (sync).
func BenchmarkProcessEstimatorFrame(b *testing.B) {
	for _, async := range []bool{true, false} {
		name := "sync"
		if async {
			name = "async"
		}
		b.Run(name, func(b *testing.B) {
			ref, _, mic := farScene(10, 1, 100, 0.3)
			c := New(Config{AsyncDelay: async})
			defer c.Close()
			runFlushed(c, mic, ref)
			out := make([]float32, FrameSize)
			frames := len(mic)/FrameSize - 1
			var worst time.Duration
			var total time.Duration
			n := 0
			b.ResetTimer()
			for i := 0; n < b.N; i++ {
				o := (i % frames) * FrameSize
				due := (c.frames+1)%estEvery == 0
				t0 := time.Now()
				c.Process(mic[o:o+FrameSize], ref[o:o+FrameSize], out)
				d := time.Since(t0)
				if !due {
					continue
				}
				c.Flush()
				total += d
				worst = max(worst, d)
				n++
			}
			b.ReportMetric(float64(total.Microseconds())/float64(n), "us/estimator-frame")
			b.ReportMetric(float64(worst.Microseconds()), "us-worst")
		})
	}
}
