package jitter

import (
	"math"
	"math/rand"
)

func mathSin(x float64) float64 { return math.Sin(x) }

// speechLike is a voiced, formant-shaped test signal with slow amplitude
// modulation and a little noise.
func speechLike(n int, seed int64) []float32 {
	r := rand.New(rand.NewSource(seed))
	out := make([]float32, n)
	for i := range out {
		t := float64(i) / 48000
		env := 0.5 + 0.5*math.Sin(2*math.Pi*3*t)
		var s float64
		for h := 1; h <= 20; h++ {
			f := 140 * float64(h)
			g := math.Exp(-math.Pow((f-700)/400, 2)) + 0.6*math.Exp(-math.Pow((f-1500)/500, 2)) + 0.2*math.Exp(-math.Pow((f-2600)/600, 2))
			s += g / float64(h) * math.Sin(2*math.Pi*f*t)
		}
		out[i] = float32(0.25*env*s + 0.003*r.NormFloat64())
	}
	return out
}
