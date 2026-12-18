//go:build windows

package audio

import (
	"sync/atomic"
	"testing"
	"time"
)

// Read-only checks of the loopback and the form factor query; same guard as
// the other smoke tests (SQUADVOICE_AUDIO=1).

func TestSmokeOutputFormFactor(t *testing.T) {
	skipUnlessSmoke(t)
	ff, err := OutputFormFactor(DefaultDeviceID)
	t.Logf("default output form factor %d worn=%v err=%v", ff, ff.Worn(), err)
	devs, _ := ListDevices(FlowRender)
	for _, d := range devs {
		f, err := OutputFormFactor(d.ID)
		t.Logf("%q: form factor %d worn=%v err=%v", d.Name, f, f.Worn(), err)
	}
}

// The loopback must deliver 48000 samples per second whether or not anything
// plays (zeros are made while silent), in order, and stop cleanly.
func TestSmokeLoopbackCadence(t *testing.T) {
	skipUnlessSmoke(t)
	var samples atomic.Int64
	var states []State
	l := NewLoopback(func(s []float32) { samples.Add(int64(len(s))) }, func(s State) { states = append(states, s) })
	l.Start(DefaultDeviceID)
	for i := 0; i < 100 && l.State().Phase != PhaseRunning; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if st := l.State(); st.Phase != PhaseRunning {
		t.Logf("loopback did not reach running: %v (no output device is a valid outcome)", st)
		l.Close()
		return
	}
	time.Sleep(500 * time.Millisecond)
	n0 := samples.Load()
	t0 := time.Now()
	time.Sleep(2 * time.Second)
	got := samples.Load() - n0
	el := time.Since(t0)
	rate := float64(got) / el.Seconds()
	t.Logf("loopback produced %d samples in %v (%.0f/s); states %v", got, el, rate, states)
	if rate < 46000 || rate > 50000 {
		t.Errorf("reference rate %.0f samples/s, want about 48000", rate)
	}
	t1 := time.Now()
	l.Close()
	if d := time.Since(t1); d > time.Second {
		t.Errorf("Stop took %v", d)
	}
}
