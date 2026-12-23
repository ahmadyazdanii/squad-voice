package dsp

import "testing"

type fakeEcho struct {
	resets, calls int
	gotRef        float32
	mark          float32
}

func (f *fakeEcho) Reset() { f.resets++ }
func (f *fakeEcho) Process(mic, ref, out []float32) {
	f.calls++
	f.gotRef = ref[0]
	for i := range out {
		out[i] = mic[i] + f.mark
	}
}

func TestChainEchoHook(t *testing.T) {
	c := NewCaptureChain()
	c.Gate = NewGateSeeded(1) // the default is seeded at random
	c.Noise, c.AutoGain = NoiseOff, false
	f := &fakeEcho{mark: 0.25}
	refs := 0
	ref := func(d []float32) { refs++; d[0] = 0.5 }
	frame := make([]float32, chainFrame)

	c.Process(frame, false)
	if f.calls != 0 || refs != 0 || c.EchoActive() {
		t.Fatal("echo touched while not set")
	}
	c.SetEcho(f, ref)
	if !c.EchoActive() {
		t.Fatal("not active after SetEcho")
	}
	c.Process(frame, false)
	if f.resets != 1 || f.calls != 1 || refs != 1 || f.gotRef != 0.5 {
		t.Fatalf("first frame: %+v refs %d", f, refs)
	}
	c.Process(frame, false)
	if f.resets != 1 || f.calls != 2 {
		t.Fatalf("second frame: %+v", f)
	}
	c.SetEcho(f, ref) // the same canceller again (new settings snapshot): no reset
	c.Process(frame, false)
	if f.resets != 1 {
		t.Fatalf("reset by an unchanged SetEcho: %+v", f)
	}
	c.ResetEcho()
	c.Process(frame, false)
	if f.resets != 2 {
		t.Fatalf("ResetEcho: %+v", f)
	}
	// Frames the chain does not see (muted) still consume the reference.
	r0 := refs
	c.SkipEcho()
	if refs != r0+1 {
		t.Fatal("SkipEcho did not take the reference")
	}
	c.Process(frame, false)
	if f.resets != 3 {
		t.Fatalf("no restart after a skipped frame: %+v", f)
	}
	// Off: nothing is called, ResetEcho and SkipEcho do nothing.
	c.SetEcho(nil, nil)
	calls, r1 := f.calls, refs
	c.ResetEcho()
	c.SkipEcho()
	c.Process(frame, false)
	if f.calls != calls || refs != r1 || c.EchoActive() {
		t.Fatal("echo called after it was turned off")
	}
	// A canceller without a reference source is not used.
	c.SetEcho(f, nil)
	if c.EchoActive() {
		t.Fatal("active without a reference source")
	}
}

func TestChainEchoRunsAfterHighPass(t *testing.T) {
	c := NewCaptureChain()
	c.Gate = NewGateSeeded(2) // the default is seeded at random
	c.Noise, c.AutoGain = NoiseOff, false
	f := &fakeEcho{}
	c.SetEcho(f, func([]float32) {})
	// A constant (DC) input: the high-pass removes it before the canceller sees it.
	var seen float32
	c.SetEcho(spy{func(mic []float32) { seen = mic[len(mic)-1] }}, func([]float32) {})
	frame := make([]float32, chainFrame)
	for i := 0; i < 200; i++ {
		for j := range frame {
			frame[j] = 0.5
		}
		c.Process(frame, false)
	}
	if seen > 0.05 || seen < -0.05 {
		t.Fatalf("the canceller saw %v of a DC input: it runs before the high-pass filter", seen)
	}
}

type spy struct{ f func(mic []float32) }

func (s spy) Reset()                        {}
func (s spy) Process(mic, _, out []float32) { s.f(mic) }
