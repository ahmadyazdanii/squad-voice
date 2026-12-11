//go:build windows

package audio

import (
	"math"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func skipUnlessSmoke(t *testing.T) {
	if os.Getenv("SQUADVOICE_AUDIO") != "1" {
		t.Skip("set SQUADVOICE_AUDIO=1 to run the hardware smoke test")
	}
}

func TestSmokeDevices(t *testing.T) {
	skipUnlessSmoke(t)
	for _, fl := range []Flow{FlowCapture, FlowRender} {
		devs, err := ListDevices(fl)
		if err != nil {
			t.Fatalf("%v list: %v", fl, err)
		}
		for _, d := range devs {
			t.Logf("%v device: %q default=%v id=%.40s", fl, d.Name, d.IsDefault, d.ID)
		}
		if def, err := DefaultDevice(fl); err != nil {
			t.Logf("%v default: %v", fl, err)
		} else {
			t.Logf("%v default: %q", fl, def.Name)
		}
	}
}

func TestSmokeCapture(t *testing.T) {
	skipUnlessSmoke(t)
	baseG := runtime.NumGoroutine()
	stamps := make([]time.Time, 0, 256)
	var peak float64
	var sumSq float64
	var samples int
	var states []State
	var frames atomic.Int64
	c := NewCapture(func(f []float32) {
		if len(f) != FrameSamples {
			t.Errorf("frame len %d", len(f))
		}
		if len(stamps) < cap(stamps) {
			stamps = append(stamps, time.Now())
		}
		for _, v := range f {
			a := math.Abs(float64(v))
			peak = math.Max(peak, a)
			sumSq += a * a
		}
		samples += len(f)
		frames.Add(1)
	}, func(s State) { states = append(states, s) })

	var ms0, ms1 runtime.MemStats
	devID := DefaultDeviceID
	if sub := os.Getenv("SQUADVOICE_AUDIO_CAPTURE_NAME"); sub != "" { // optional: pick another microphone by name part
		devs, _ := ListDevices(FlowCapture)
		for _, d := range devs {
			if strings.Contains(d.Name, sub) {
				devID = d.ID
				break
			}
		}
	}
	c.Start(devID)
	for i := 0; i < 100 && c.State().Phase != PhaseRunning; i++ { // up to 2 s to open
		time.Sleep(20 * time.Millisecond)
	}
	st := c.State()
	t.Logf("capture state after open: %v", st)
	if st.Phase != PhaseRunning {
		t.Logf("capture did not reach running: %v (no microphone / access denied is a valid outcome)", st)
		c.Stop()
		c.Close()
		return
	}
	time.Sleep(500 * time.Millisecond) // some drivers deliver the first packets late
	runtime.GC()
	runtime.ReadMemStats(&ms0)
	n0 := frames.Load()
	t0 := time.Now()
	time.Sleep(1000 * time.Millisecond)
	n1 := frames.Load()
	el := time.Since(t0)
	runtime.ReadMemStats(&ms1)

	got := n1 - n0
	t.Logf("captured %d frames in %v (%.1f/s); peak %.1f dBFS, rms %.1f dBFS", got, el, float64(got)/el.Seconds(),
		20*math.Log10(peak+1e-9), 10*math.Log10(sumSq/float64(samples)+1e-12))
	if got < 45 || got > 55 {
		t.Errorf("frame cadence %d/s, want about 50", got)
	}

	// Inter-frame gaps (callbacks are batched per 10 ms WASAPI period).
	var gaps []float64
	for i := 1; i < len(stamps); i++ {
		gaps = append(gaps, float64(stamps[i].Sub(stamps[i-1]))/1e6)
	}
	sort.Float64s(gaps)
	if len(gaps) > 10 {
		t.Logf("frame gap ms: min %.1f median %.1f p95 %.1f max %.1f", gaps[0], gaps[len(gaps)/2], gaps[len(gaps)*95/100], gaps[len(gaps)-1])
	}
	t.Logf("mallocs during 1 s of capture: %d (bytes %d)", ms1.Mallocs-ms0.Mallocs, ms1.TotalAlloc-ms0.TotalAlloc)

	// Live switch to the explicit default device id, then stop.
	if def, err := DefaultDevice(FlowCapture); err == nil {
		c.SetDevice(def.ID)
		time.Sleep(400 * time.Millisecond)
		t.Logf("after SetDevice(explicit): %v", c.State())
		if c.State().Phase != PhaseRunning {
			t.Errorf("not running after live switch")
		}
	}
	t1 := time.Now()
	c.Stop()
	c.Close()
	t.Logf("Stop took %v; states: %v", time.Since(t1), states)
	time.Sleep(100 * time.Millisecond)
	if g := runtime.NumGoroutine(); g > baseG {
		t.Errorf("goroutines %d -> %d", baseG, g)
	}
}

func TestSmokeRenderSilence(t *testing.T) {
	skipUnlessSmoke(t)
	var calls atomic.Int64
	var states []State
	r := NewRender(func(f []float32) {
		if len(f) != FrameSamples {
			t.Errorf("frame len %d", len(f))
		}
		clear(f) // silence only
		calls.Add(1)
	}, func(s State) { states = append(states, s) })
	r.Start(DefaultDeviceID)
	time.Sleep(300 * time.Millisecond)
	st := r.State()
	t.Logf("render state: %v", st)
	if st.Phase != PhaseRunning {
		t.Logf("render did not reach running (no output device is a valid outcome)")
		r.Stop()
		r.Close()
		return
	}
	n0 := calls.Load()
	t0 := time.Now()
	time.Sleep(1000 * time.Millisecond)
	got := calls.Load() - n0
	t.Logf("render pulled %d frames in %v (%.1f/s) of silence", got, time.Since(t0), float64(got)/time.Since(t0).Seconds())
	if got < 45 || got > 55 {
		t.Errorf("render cadence %d/s", got)
	}
	t1 := time.Now()
	r.Stop()
	r.Close()
	t.Logf("Stop took %v; states: %v", time.Since(t1), states)
}

// A missing or blocked microphone must show up as a retrying state, never a crash.
func TestSmokeBogusDeviceRetries(t *testing.T) {
	skipUnlessSmoke(t)
	var states []State
	c := NewCapture(func([]float32) {}, func(s State) { states = append(states, s) })
	c.Start("{0.0.1.00000000}.{00000000-0000-0000-0000-000000000000}")
	time.Sleep(1300 * time.Millisecond)
	st := c.State()
	t.Logf("bogus device state: %v", st)
	if st.Phase != PhaseRetrying || st.Err == nil {
		t.Errorf("want retrying with error, got %v", st)
	}
	t1 := time.Now()
	c.Stop()
	c.Close()
	if d := time.Since(t1); d > time.Second {
		t.Errorf("Stop took %v", d)
	}
}
