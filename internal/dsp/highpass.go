package dsp

import "math"

// HighPass is a 2nd-order Butterworth high-pass biquad (transposed direct form II).
type HighPass struct {
	b0, b1, b2, a1, a2 float64
	z1, z2             float64
}

// NewHighPass returns a high-pass filter with the given cutoff.
func NewHighPass(cutoffHz, sampleRate float64) *HighPass {
	w0 := 2 * math.Pi * cutoffHz / sampleRate
	cs, sn := math.Cos(w0), math.Sin(w0)
	alpha := sn / (2 * math.Sqrt2 / 2) // Q = 1/sqrt(2)
	a0 := 1 + alpha
	return &HighPass{
		b0: (1 + cs) / 2 / a0,
		b1: -(1 + cs) / a0,
		b2: (1 + cs) / 2 / a0,
		a1: -2 * cs / a0,
		a2: (1 - alpha) / a0,
	}
}

// NewHighPass80 is the 80 Hz / 48 kHz filter used in the capture chain.
func NewHighPass80() *HighPass { return NewHighPass(80, 48000) }

// Process filters x in place.
func (h *HighPass) Process(x []float32) {
	z1, z2 := h.z1, h.z2
	b0, b1, b2, a1, a2 := h.b0, h.b1, h.b2, h.a1, h.a2
	for i, v := range x {
		in := float64(v)
		out := b0*in + z1
		z1 = b1*in - a1*out + z2
		z2 = b2*in - a2*out
		x[i] = float32(out)
	}
	// Denormals and NaN would stick in the recursive state forever.
	if z1 != z1 || z2 != z2 || math.IsInf(z1, 0) || math.IsInf(z2, 0) {
		z1, z2 = 0, 0
	}
	if math.Abs(z1) < 1e-20 {
		z1 = 0
	}
	if math.Abs(z2) < 1e-20 {
		z2 = 0
	}
	h.z1, h.z2 = z1, z2
}

func (h *HighPass) Reset() { h.z1, h.z2 = 0, 0 }
