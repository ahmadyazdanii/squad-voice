package screen

// SyntheticSource generates NV12 test pictures on the CPU: colour bars, a
// gradient and a moving square so that motion exists for rate-control tests.
// It needs no desktop or GPU.
type SyntheticSource struct {
	// W and H are the picture size (even).
	W, H int
	// Static freezes the picture: every frame equals frame 0.
	Static bool
}

// NewSyntheticSource returns a generator for even w and h.
func NewSyntheticSource(w, h int) *SyntheticSource {
	return &SyntheticSource{W: w &^ 1, H: h &^ 1}
}

// Fill renders frame number n into dst (reallocated when too small) as packed
// NV12 (Y plane then interleaved UV) and returns it.
func (s *SyntheticSource) Fill(dst []byte, n int) []byte {
	size := NV12Size(s.W, s.H)
	if cap(dst) < size {
		dst = make([]byte, size)
	}
	dst = dst[:size]
	if s.Static {
		n = 0
	}
	w, h := s.W, s.H
	y := dst[:w*h]
	uv := dst[w*h:]

	// Base: horizontal luma gradient with vertical colour bars in chroma.
	bars := [8][2]byte{{128, 128}, {16, 146}, {170, 16}, {145, 54}, {106, 202}, {81, 90}, {41, 240}, {235, 128}}
	for j := 0; j < h; j++ {
		row := y[j*w : (j+1)*w]
		for i := range row {
			row[i] = byte(32 + (i*160)/w + (j*40)/h)
		}
	}
	for j := 0; j < h/2; j++ {
		row := uv[j*w : (j+1)*w]
		for i := 0; i < w/2; i++ {
			c := bars[(i*8)/(w/2)]
			if j > h/4 {
				c = bars[7-(i*8)/(w/2)]
			}
			row[2*i], row[2*i+1] = c[0], c[1]
		}
	}
	// Texture detail so that bitrate matters: a checker that shifts with n.
	for j := h / 3; j < h/3+h/4 && j < h; j++ {
		row := y[j*w : (j+1)*w]
		for i := range row {
			if ((i+n*3)/8+(j/8))&1 == 0 {
				row[i] = row[i]/2 + 100
			}
		}
	}
	// Moving square.
	sq := h / 6
	if sq < 8 {
		sq = 8
	}
	x0 := (n * 7) % (w - sq)
	y0 := (n * 5) % (h - sq)
	for j := y0; j < y0+sq; j++ {
		row := y[j*w+x0 : j*w+x0+sq]
		for i := range row {
			row[i] = 235
		}
	}
	return dst
}
