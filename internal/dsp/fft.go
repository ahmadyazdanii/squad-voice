package dsp

import "math"

// fft is an in-place iterative radix-2 complex FFT of a fixed power-of-two size.
type fft struct {
	n   int
	rev []uint16
	cos []float32
	sin []float32
}

func newFFT(n int) *fft {
	if n < 2 || n&(n-1) != 0 || n > 1<<16 {
		panic("dsp: fft size must be a power of two")
	}
	f := &fft{n: n, rev: make([]uint16, n), cos: make([]float32, n/2), sin: make([]float32, n/2)}
	bits := 0
	for 1<<bits < n {
		bits++
	}
	for i := 0; i < n; i++ {
		r := 0
		for b := 0; b < bits; b++ {
			if i&(1<<b) != 0 {
				r |= 1 << (bits - 1 - b)
			}
		}
		f.rev[i] = uint16(r)
	}
	for i := 0; i < n/2; i++ {
		a := 2 * math.Pi * float64(i) / float64(n)
		f.cos[i] = float32(math.Cos(a))
		f.sin[i] = float32(math.Sin(a))
	}
	return f
}

// transform computes the unscaled DFT (forward: e^-i, inverse: e^+i).
func (f *fft) transform(re, im []float32, inverse bool) {
	n := f.n
	re, im = re[:n], im[:n]
	for i := 0; i < n; i++ {
		j := int(f.rev[i])
		if j > i {
			re[i], re[j] = re[j], re[i]
			im[i], im[j] = im[j], im[i]
		}
	}
	sgn := float32(-1)
	if inverse {
		sgn = 1
	}
	for size := 2; size <= n; size <<= 1 {
		half := size >> 1
		step := n / size
		for start := 0; start < n; start += size {
			k := 0
			for j := start; j < start+half; j++ {
				wr, wi := f.cos[k], sgn*f.sin[k]
				l := j + half
				tr := re[l]*wr - im[l]*wi
				ti := re[l]*wi + im[l]*wr
				re[l] = re[j] - tr
				im[l] = im[j] - ti
				re[j] += tr
				im[j] += ti
				k += step
			}
		}
	}
}
