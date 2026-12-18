package aec

import "math"

// fft is a complex FFT of a fixed size n built from radix 4, 3 and 5 stages
// (Stockham autosort, so no bit reversal). It works on separate real and
// imaginary arrays and never allocates after newFFT. It is a copy of the FFT
// in internal/rnnoise (kept separate so the two packages stay independent);
// the AEC uses n = 960 for the filter and n = 16384 for the delay estimator.
type fft struct {
	n      int
	stages []fftStage
	bufRe  [2][]float32
	bufIm  [2][]float32
}

type fftStage struct {
	radix int
	m     int // n_cur / radix
	s     int // stride: product of the radices before this stage
	// Twiddles w_p^j = exp(-2*pi*i*p*j/n_cur) for j = 1..radix-1, p < m,
	// stored at [(j-1)*m + p].
	wr, wi []float32
}

func newFFT(n int, radices []int) *fft {
	f := &fft{n: n}
	for k := range f.bufRe {
		f.bufRe[k] = make([]float32, n)
		f.bufIm[k] = make([]float32, n)
	}
	cur, s := n, 1
	for _, r := range radices {
		m := cur / r
		st := fftStage{radix: r, m: m, s: s, wr: make([]float32, (r-1)*m), wi: make([]float32, (r-1)*m)}
		for j := 1; j < r; j++ {
			for p := 0; p < m; p++ {
				a := -2 * math.Pi * float64(p*j) / float64(cur)
				st.wr[(j-1)*m+p] = float32(math.Cos(a))
				st.wi[(j-1)*m+p] = float32(math.Sin(a))
			}
		}
		f.stages = append(f.stages, st)
		cur = m
		s *= r
	}
	if cur != 1 {
		panic("aec: bad FFT radices")
	}
	return f
}

// transform computes the unscaled forward DFT of (re, im) in place. The first
// stage reads the caller's arrays, the last one writes them, and the stages in
// between ping-pong between the two internal buffers.
func (f *fft) transform(re, im []float32) {
	re, im = re[:f.n], im[:f.n]
	last := len(f.stages) - 1
	sr, si := re, im
	for k := range f.stages {
		st := &f.stages[k]
		dr, di := f.bufRe[k%2], f.bufIm[k%2]
		if k == last {
			dr, di = re, im
		}
		switch st.radix {
		case 4:
			bfly4(st, sr, si, dr, di)
		case 3:
			bfly3(st, sr, si, dr, di)
		case 5:
			bfly5(st, sr, si, dr, di)
		}
		sr, si = dr, di
	}
}

func bfly4(st *fftStage, xr, xi, yr, yi []float32) {
	m, s := st.m, st.s
	w1r, w1i := st.wr[:m], st.wi[:m]
	w2r, w2i := st.wr[m:2*m], st.wi[m:2*m]
	w3r, w3i := st.wr[2*m:3*m], st.wi[2*m:3*m]
	for p := 0; p < m; p++ {
		c1r, c1i, c2r, c2i, c3r, c3i := w1r[p], w1i[p], w2r[p], w2i[p], w3r[p], w3i[p]
		i0 := s * p
		i1 := s * (p + m)
		i2 := s * (p + 2*m)
		i3 := s * (p + 3*m)
		o := s * 4 * p
		for q := 0; q < s; q++ {
			a0r, a0i := xr[i0+q], xi[i0+q]
			a1r, a1i := xr[i1+q], xi[i1+q]
			a2r, a2i := xr[i2+q], xi[i2+q]
			a3r, a3i := xr[i3+q], xi[i3+q]
			s02r, s02i := a0r+a2r, a0i+a2i
			d02r, d02i := a0r-a2r, a0i-a2i
			s13r, s13i := a1r+a3r, a1i+a3i
			// -i*(a1-a3)
			d13r, d13i := a1i-a3i, -(a1r - a3r)
			yr[o+q], yi[o+q] = s02r+s13r, s02i+s13i
			t1r, t1i := d02r+d13r, d02i+d13i
			t2r, t2i := s02r-s13r, s02i-s13i
			t3r, t3i := d02r-d13r, d02i-d13i
			yr[o+s+q], yi[o+s+q] = t1r*c1r-t1i*c1i, t1r*c1i+t1i*c1r
			yr[o+2*s+q], yi[o+2*s+q] = t2r*c2r-t2i*c2i, t2r*c2i+t2i*c2r
			yr[o+3*s+q], yi[o+3*s+q] = t3r*c3r-t3i*c3i, t3r*c3i+t3i*c3r
		}
	}
}

func bfly3(st *fftStage, xr, xi, yr, yi []float32) {
	const sin60 = 0.8660254037844386
	m, s := st.m, st.s
	w1r, w1i := st.wr[:m], st.wi[:m]
	w2r, w2i := st.wr[m:2*m], st.wi[m:2*m]
	for p := 0; p < m; p++ {
		c1r, c1i, c2r, c2i := w1r[p], w1i[p], w2r[p], w2i[p]
		i0 := s * p
		i1 := s * (p + m)
		i2 := s * (p + 2*m)
		o := s * 3 * p
		for q := 0; q < s; q++ {
			a0r, a0i := xr[i0+q], xi[i0+q]
			a1r, a1i := xr[i1+q], xi[i1+q]
			a2r, a2i := xr[i2+q], xi[i2+q]
			t1r, t1i := a1r+a2r, a1i+a2i
			t2r, t2i := a0r-.5*t1r, a0i-.5*t1i
			t3r, t3i := sin60*(a1r-a2r), sin60*(a1i-a2i)
			yr[o+q], yi[o+q] = a0r+t1r, a0i+t1i
			// X1 = t2 - i*t3, X2 = t2 + i*t3
			x1r, x1i := t2r+t3i, t2i-t3r
			x2r, x2i := t2r-t3i, t2i+t3r
			yr[o+s+q], yi[o+s+q] = x1r*c1r-x1i*c1i, x1r*c1i+x1i*c1r
			yr[o+2*s+q], yi[o+2*s+q] = x2r*c2r-x2i*c2i, x2r*c2i+x2i*c2r
		}
	}
}

func bfly5(st *fftStage, xr, xi, yr, yi []float32) {
	var (
		c1 = float32(math.Cos(2 * math.Pi / 5))
		c2 = float32(math.Cos(4 * math.Pi / 5))
		s1 = float32(math.Sin(2 * math.Pi / 5))
		s2 = float32(math.Sin(4 * math.Pi / 5))
	)
	m, s := st.m, st.s
	for p := 0; p < m; p++ {
		var cr, ci [5]float32
		for j := 1; j < 5; j++ {
			cr[j], ci[j] = st.wr[(j-1)*m+p], st.wi[(j-1)*m+p]
		}
		o := s * 5 * p
		for q := 0; q < s; q++ {
			a0r, a0i := xr[s*p+q], xi[s*p+q]
			a1r, a1i := xr[s*(p+m)+q], xi[s*(p+m)+q]
			a2r, a2i := xr[s*(p+2*m)+q], xi[s*(p+2*m)+q]
			a3r, a3i := xr[s*(p+3*m)+q], xi[s*(p+3*m)+q]
			a4r, a4i := xr[s*(p+4*m)+q], xi[s*(p+4*m)+q]
			t1r, t1i := a1r+a4r, a1i+a4i
			t2r, t2i := a2r+a3r, a2i+a3i
			t3r, t3i := a1r-a4r, a1i-a4i
			t4r, t4i := a2r-a3r, a2i-a3i
			yr[o+q], yi[o+q] = a0r+t1r+t2r, a0i+t1i+t2i
			b1r, b1i := a0r+c1*t1r+c2*t2r, a0i+c1*t1i+c2*t2i
			b2r, b2i := a0r+c2*t1r+c1*t2r, a0i+c2*t1i+c1*t2i
			d1r, d1i := s1*t3r+s2*t4r, s1*t3i+s2*t4i
			d2r, d2i := s2*t3r-s1*t4r, s2*t3i-s1*t4i
			// X1 = b1 - i*d1, X4 = b1 + i*d1, X2 = b2 - i*d2, X3 = b2 + i*d2
			x1r, x1i := b1r+d1i, b1i-d1r
			x4r, x4i := b1r-d1i, b1i+d1r
			x2r, x2i := b2r+d2i, b2i-d2r
			x3r, x3i := b2r-d2i, b2i+d2r
			yr[o+s+q], yi[o+s+q] = x1r*cr[1]-x1i*ci[1], x1r*ci[1]+x1i*cr[1]
			yr[o+2*s+q], yi[o+2*s+q] = x2r*cr[2]-x2i*ci[2], x2r*ci[2]+x2i*cr[2]
			yr[o+3*s+q], yi[o+3*s+q] = x3r*cr[3]-x3i*ci[3], x3r*ci[3]+x3i*cr[3]
			yr[o+4*s+q], yi[o+4*s+q] = x4r*cr[4]-x4i*ci[4], x4r*ci[4]+x4i*cr[4]
		}
	}
}
