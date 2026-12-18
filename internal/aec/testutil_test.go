package aec

import (
	"math"
	"math/rand"
)

// Test signal generators and a room simulator. Everything is deterministic
// (seeded) and synthesized here; no audio files are used.

const fs = 48000

type biquad struct{ b0, a1, a2, y1, y2 float64 }

func resonator(f, bw float64) biquad {
	r := math.Exp(-math.Pi * bw / fs)
	return biquad{b0: 1 - r, a1: -2 * r * math.Cos(2*math.Pi*f/fs), a2: r * r}
}

func (b *biquad) step(x float64) float64 {
	y := b.b0*x - b.a1*b.y1 - b.a2*b.y2
	b.y2, b.y1 = b.y1, y
	return y
}

// speech makes n samples of speech-like signal with the given rms (over the
// whole signal, pauses included): syllables of 80-250 ms, voiced (glottal
// pulse train with gliding pitch through formant resonators) or unvoiced
// (shaped noise), separated by pauses, with a slow amplitude envelope.
func speech(n int, seed int64, rms float64) []float32 {
	rng := rand.New(rand.NewSource(seed))
	out := make([]float64, n)
	f0base := 85 + rng.Float64()*130
	pos := 0
	// the voice's formant offset: a longer or shorter vocal tract
	tract := 0.85 + 0.3*rng.Float64()
	for pos < n {
		pause := int((0.03 + 0.25*rng.Float64()*rng.Float64()) * fs)
		if rng.Float64() < 0.12 {
			pause += int((0.3 + 0.5*rng.Float64()) * fs) // phrase break
		}
		pos += pause
		dur := int((0.08 + 0.17*rng.Float64()) * fs)
		if pos+dur > n {
			dur = n - pos
		}
		if dur <= 0 {
			break
		}
		amp := 0.3 + 0.7*rng.Float64()
		if rng.Float64() < 0.2 {
			// unvoiced fricative / burst
			hp := resonator(3000+3000*rng.Float64(), 2500)
			for i := 0; i < dur; i++ {
				env := math.Sin(math.Pi * float64(i) / float64(dur))
				out[pos+i] = 0.5 * amp * env * hp.step(rng.NormFloat64()) * 3
			}
		} else {
			// voiced: two vowel targets, formants glide between them
			v1 := [4]float64{300 + 500*rng.Float64(), 900 + 1500*rng.Float64(), 2400 + 600*rng.Float64(), 3500}
			v2 := [4]float64{300 + 500*rng.Float64(), 900 + 1500*rng.Float64(), 2400 + 600*rng.Float64(), 3500}
			bws := [4]float64{70, 110, 160, 220}
			var res [4]biquad
			f0 := f0base * (0.9 + 0.3*rng.Float64())
			f0end := f0 * (0.85 + 0.3*rng.Float64())
			phase := 0.0
			var glot float64
			for i := 0; i < dur; i++ {
				a := float64(i) / float64(dur)
				if i%48 == 0 {
					for k := range res {
						f := (v1[k]*(1-a) + v2[k]*a) * tract
						res[k] = resonator(f, bws[k])
					}
				}
				f := f0 + (f0end-f0)*a
				f *= 1 + 0.01*math.Sin(2*math.Pi*5.5*float64(pos+i)/fs)
				phase += f / fs
				pulse := 0.0
				if phase >= 1 {
					phase -= 1
					pulse = fs / f * 0.05
				}
				glot += 0.15 * (pulse - glot) // glottal spectral tilt
				env := math.Sin(math.Pi * a)
				env = math.Sqrt(env)
				var y float64
				for k := range res {
					y += res[k].step(glot)
				}
				y += 0.0005 * rng.NormFloat64() * 0 // keep deterministic and clean
				out[pos+i] = amp * env * y
			}
		}
		pos += dur
	}
	// Real speech has no DC and no sub-50 Hz content; the pulse train does.
	hp := math.Exp(-2 * math.Pi * 50 / fs)
	var x1, y1 float64
	for i, x := range out {
		y := x - x1 + hp*y1
		x1, y1 = x, y
		out[i] = y
	}
	return scaleRMS(out, rms)
}

func scaleRMS(x []float64, rms float64) []float32 {
	var s float64
	for _, v := range x {
		s += v * v
	}
	g := 0.0
	if s > 0 {
		g = rms / math.Sqrt(s/float64(len(x)))
	}
	o := make([]float32, len(x))
	for i, v := range x {
		o[i] = float32(v * g)
	}
	return o
}

func noise(n int, seed int64, rms float64) []float32 {
	rng := rand.New(rand.NewSource(seed))
	o := make([]float32, n)
	for i := range o {
		o[i] = float32(rng.NormFloat64() * rms)
	}
	return o
}

// rir builds a room impulse response of a small loudspeaker and a room:
// a direct path at index 0, early reflections, and an exponentially decaying
// diffuse tail (rt60 in seconds), band limited like a laptop loudspeaker.
// The result is scaled so that the broadband power gain is gain^2.
func rir(seed int64, rt60, gain float64) []float64 {
	rng := rand.New(rand.NewSource(seed))
	n := int(rt60 * fs * 1.3)
	h := make([]float64, n)
	h[0] = 1
	for i := 0; i < 10; i++ {
		d := int((0.002 + 0.040*rng.Float64()) * fs)
		a := (0.15 + 0.35*rng.Float64()) * math.Exp(-float64(d)/fs*3/rt60*2.3)
		if rng.Intn(2) == 0 {
			a = -a
		}
		h[d] += a
	}
	tau := rt60 / 6.9 // amplitude decay
	// diffuse tail with half the energy of the direct path
	tailAmp := math.Sqrt(0.5 / (tau * fs / 2))
	for i := int(0.008 * fs); i < n; i++ {
		t := float64(i) / fs
		h[i] += tailAmp * rng.NormFloat64() * math.Exp(-t/tau)
	}
	// loudspeaker band: high-pass 150 Hz, low-pass 9 kHz (one-pole sections)
	hp := math.Exp(-2 * math.Pi * 150 / fs)
	lp := math.Exp(-2 * math.Pi * 9000 / fs)
	var x1, y1, y2 float64
	for i := range h {
		x := h[i]
		y := x - x1 + hp*y1
		x1, y1 = x, y
		y2 = (1-lp)*y + lp*y2
		h[i] = y2
	}
	var e float64
	for _, v := range h {
		e += v * v
	}
	g := gain / math.Sqrt(e)
	for i := range h {
		h[i] *= g
	}
	return h
}

// convolve returns x * h delayed by delay samples, same length as x, using
// block FFT convolution (the 60 s drift test would be far too slow otherwise).
func convolve(x []float32, h []float64, delay int) []float32 {
	const L = 32768
	const F = 65536
	f := newFFT(F, []int{4, 4, 4, 4, 4, 4, 4, 4})
	if len(h) > F-L {
		h = h[:F-L]
	}
	hr, hi := make([]float32, F), make([]float32, F)
	for i, v := range h {
		hr[i] = float32(v)
	}
	f.transform(hr, hi)
	out := make([]float32, len(x)+F)
	br, bi := make([]float32, F), make([]float32, F)
	for s := 0; s < len(x); s += L {
		clear(br)
		clear(bi)
		for i := 0; i < L && s+i < len(x); i++ {
			br[i] = x[s+i]
		}
		f.transform(br, bi)
		for i := 0; i < F; i++ {
			r := br[i]*hr[i] - bi[i]*hi[i]
			im := br[i]*hi[i] + bi[i]*hr[i]
			br[i], bi[i] = r, im
		}
		f.transform(bi, br) // inverse by swap
		// the inverse (swap trick) leaves the real part in br
		for i := 0; i < F; i++ {
			out[s+i] += br[i] / F
		}
	}
	res := make([]float32, len(x))
	for i := range res {
		if j := i - delay; j >= 0 {
			res[i] = out[j]
		}
	}
	return res
}

// resample returns x read at positions i*(1+eps) with linear interpolation:
// a clock that runs eps faster than the other one.
func resample(x []float32, eps float64) []float32 {
	o := make([]float32, len(x))
	for i := range o {
		p := float64(i) * (1 + eps)
		j := int(p)
		if j+1 >= len(x) {
			break
		}
		t := float32(p - float64(j))
		o[i] = x[j]*(1-t) + x[j+1]*t
	}
	return o
}

func add(a ...[]float32) []float32 {
	o := make([]float32, len(a[0]))
	for _, s := range a {
		for i, v := range s {
			o[i] += v
		}
	}
	return o
}

// run feeds mic and ref through c frame by frame and returns the output.
func run(c *Canceller, mic, ref []float32) []float32 {
	out := make([]float32, len(mic))
	for s := 0; s+FrameSize <= len(mic); s += FrameSize {
		c.Process(mic[s:s+FrameSize], ref[s:s+FrameSize], out[s:s+FrameSize])
	}
	return out
}

func energy(x []float32) float64 {
	var s float64
	for _, v := range x {
		s += float64(v) * float64(v)
	}
	return s
}

func db(r float64) float64 { return 10 * math.Log10(r+1e-30) }

// erle is 10log10(echo energy / output energy) over [from, to) seconds; the
// output is compensated for the canceller's latency.
func erle(echo, out []float32, lat int, from, to float64) float64 {
	a, b := int(from*fs), int(to*fs)
	if b > len(echo) || b+lat > len(out) {
		b = min(len(echo), len(out)-lat)
	}
	return db(energy(echo[a:b]) / energy(out[a+lat:b+lat]))
}
