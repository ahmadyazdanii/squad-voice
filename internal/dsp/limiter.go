package dsp

import "math"

// SoftLimiter is a stateless waveshaper: samples below Knee pass unchanged,
// above it they are compressed smoothly towards +-1 (never beyond).
type SoftLimiter struct{ Knee float32 }

func NewSoftLimiter() *SoftLimiter { return &SoftLimiter{Knee: 0.7} }

// Process limits x in place. NaN becomes 0.
func (l *SoftLimiter) Process(x []float32) {
	k := l.Knee
	room := 1 - k
	for i, v := range x {
		a := v
		if a < 0 {
			a = -a
		}
		if a <= k {
			if v != v {
				x[i] = 0
			}
			continue
		}
		if a != a {
			x[i] = 0
			continue
		}
		// tanh(t) = 1 - 2/(exp(2t)+1); saturate for large inputs.
		t := (a - k) / room
		var y float32
		if t > 10 {
			y = 1
		} else {
			y = k + room*float32(math.Tanh(float64(t)))
		}
		if v < 0 {
			y = -y
		}
		x[i] = y
	}
}
