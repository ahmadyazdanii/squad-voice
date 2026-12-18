// Package sim holds deterministic signal generators and a room/loudspeaker
// simulator for the echo canceller's tests (and the capture chain's tests that
// need a realistic echo). Nothing here is used by the product.
package sim

import (
	"math"
	"math/cmplx"
	"math/rand"
)

// Rate is the sample rate of everything generated here.
const Rate = 48000

const fs = Rate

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

// Speech makes n samples of speech-like signal with the given rms (over the
// whole signal, pauses included): syllables of 80-250 ms, voiced (glottal
// pulse train with gliding pitch through formant resonators) or unvoiced
// (shaped noise), separated by pauses, with a slow amplitude envelope.
func Speech(n int, seed int64, rms float64) []float32 {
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
	return ScaleRMS(out, rms)
}

func ScaleRMS(x []float64, rms float64) []float32 {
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

func Noise(n int, seed int64, rms float64) []float32 {
	rng := rand.New(rand.NewSource(seed))
	o := make([]float32, n)
	for i := range o {
		o[i] = float32(rng.NormFloat64() * rms)
	}
	return o
}

// RIR builds a room impulse response of a small loudspeaker and a room:
// a direct path at index 0, early reflections, and an exponentially decaying
// diffuse tail (rt60 in seconds), band limited like a laptop loudspeaker.
// The result is scaled so that the broadband power gain is gain^2.
func RIR(seed int64, rt60, gain float64) []float64 {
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

// Speaker models a small loudspeaker driven hard: a tilt of the frequency
// response, a soft saturation and a little harmonic distortion. The zero value
// is an ideal speaker.
type Speaker struct {
	// TiltDB is the level difference between high and low frequencies in dB (negative: dull).
	TiltDB float64
	// Knee is the amplitude (full scale 1) at which the saturation sets in, 0 for none:
	// y = Knee*tanh(x/Knee).
	Knee float64
	// H2, H3 are the amplitudes of the second and third power terms relative to
	// the signal's rms.
	H2, H3 float64
}

// Play returns what the loudspeaker radiates for x.
func (s Speaker) Play(x []float32) []float32 {
	rms := RMS(x) + 1e-12
	o := make([]float32, len(x))
	var lp float64
	a := 1 - math.Exp(-2*math.Pi*1000/fs)
	gHi := math.Pow(10, s.TiltDB/20)
	for i, v := range x {
		u := float64(v)
		if s.H2 != 0 || s.H3 != 0 {
			r := u / rms
			u += rms * (s.H2*(r*r-1) + s.H3*r*r*r) * 0.5
		}
		if s.Knee > 0 {
			u = s.Knee * math.Tanh(u/s.Knee)
		}
		if s.TiltDB != 0 {
			lp += a * (u - lp)
			u = lp + gHi*(u-lp)
		}
		o[i] = float32(u)
	}
	return o
}

func fftc(x []complex128, inv bool) {
	n := len(x)
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			x[i], x[j] = x[j], x[i]
		}
	}
	for l := 2; l <= n; l <<= 1 {
		ang := -2 * math.Pi / float64(l)
		if inv {
			ang = -ang
		}
		wl := cmplx.Rect(1, ang)
		for i := 0; i < n; i += l {
			w := complex(1, 0)
			for k := 0; k < l/2; k++ {
				u, v := x[i+k], x[i+k+l/2]*w
				x[i+k], x[i+k+l/2] = u+v, u-v
				w *= wl
			}
		}
	}
}

// Convolve returns x * h delayed by delay samples, same length as x.
func Convolve(x []float32, h []float64, delay int) []float32 {
	const L = 32768
	const F = 65536
	if len(h) > F-L {
		h = h[:F-L]
	}
	hc := make([]complex128, F)
	for i, v := range h {
		hc[i] = complex(v, 0)
	}
	fftc(hc, false)
	out := make([]float64, len(x)+F)
	b := make([]complex128, F)
	for s := 0; s < len(x); s += L {
		clear(b)
		for i := 0; i < L && s+i < len(x); i++ {
			b[i] = complex(float64(x[s+i]), 0)
		}
		fftc(b, false)
		for i := range b {
			b[i] *= hc[i]
		}
		fftc(b, true)
		for i := range b {
			out[s+i] += real(b[i]) / F
		}
	}
	res := make([]float32, len(x))
	for i := range res {
		if j := i - delay; j >= 0 {
			res[i] = float32(out[j])
		}
	}
	return res
}

// Add returns the sum of the signals.
func Add(a ...[]float32) []float32 {
	o := make([]float32, len(a[0]))
	for _, s := range a {
		for i, v := range s {
			o[i] += v
		}
	}
	return o
}

// RMS returns the root mean square of x.
func RMS(x []float32) float64 {
	var s float64
	for _, v := range x {
		s += float64(v) * float64(v)
	}
	return math.Sqrt(s / float64(len(x)+1))
}

// DB is 10 log10 of a power ratio.
func DB(r float64) float64 { return 10 * math.Log10(r+1e-30) }

// Scale returns x*g.
func Scale(x []float32, g float64) []float32 {
	o := make([]float32, len(x))
	for i, v := range x {
		o[i] = float32(float64(v) * g)
	}
	return o
}

// Scene is a far-end signal heard back through a loudspeaker and a room.
type Scene struct {
	Ref  []float32 // what the PC plays (the canceller's reference)
	Echo []float32 // what the microphone picks up of it, at the requested level
}

// NewScene plays n samples of far-end speech (rms refRMS) through spk and a
// room (rt60 seconds, delay ms) and scales the echo to echoRMS at the microphone.
func NewScene(n int, seed int64, refRMS, echoRMS, rt60, delayMs float64, spk Speaker) Scene {
	ref := Speech(n, seed, refRMS)
	e := Convolve(spk.Play(ref), RIR(seed+100, rt60, 1), int(delayMs*fs/1000))
	r := RMS(e)
	return Scene{Ref: ref, Echo: Scale(e, echoRMS/(r+1e-30))}
}

// Pow10 is 10^x.
func Pow10(x float64) float64 { return math.Pow(10, x) }

// Music makes n samples of music-like signal with the given rms: a chord
// every two seconds (decaying harmonic tones, sustained and tonal) over a kick
// on every beat, a noise snare on the off-beats and a hat between the beats,
// at 120 bpm.
func Music(n int, seed int64, rms float64) []float32 {
	rng := rand.New(rand.NewSource(seed))
	out := make([]float64, n)
	chords := [][]float64{{220, 277.18, 329.63}, {174.61, 220, 261.63}, {196, 246.94, 293.66}, {164.81, 207.65, 246.94}}
	beat := int(fs / 2)
	for b := 0; b*beat < n; b++ {
		start := b * beat
		if b%4 == 0 {
			for _, f := range chords[(b/4)%len(chords)] {
				for h := 1; h <= 4; h++ {
					a := 0.3 / float64(h)
					for i := 0; i < 2*int(fs) && start+i < n; i++ {
						env := math.Exp(-float64(i)/fs) * math.Min(1, float64(i)/(0.01*fs))
						out[start+i] += a * env * math.Sin(2*math.Pi*f*float64(h)*float64(i)/fs)
					}
				}
			}
		}
		for i := 0; i < int(fs)/8 && start+i < n; i++ {
			t := float64(i) / fs
			out[start+i] += math.Exp(-t*30) * math.Sin(2*math.Pi*(55+90*math.Exp(-t*40))*t)
			if b%2 == 1 {
				out[start+i] += 0.5 * math.Exp(-t*25) * rng.NormFloat64()
			}
		}
		h := start + beat/2
		for i := 0; i < int(fs)/20 && h+i < n; i++ {
			t := float64(i) / fs
			out[h+i] += 0.15 * math.Exp(-t*120) * rng.NormFloat64()
		}
	}
	return ScaleRMS(out, rms)
}

// NewSceneFrom is NewScene for a given reference signal.
func NewSceneFrom(ref []float32, seed int64, echoRMS, rt60, delayMs float64, spk Speaker) Scene {
	e := Convolve(spk.Play(ref), RIR(seed+100, rt60, 1), int(delayMs*fs/1000))
	r := RMS(e)
	return Scene{Ref: ref, Echo: Scale(e, echoRMS/(r+1e-30))}
}
