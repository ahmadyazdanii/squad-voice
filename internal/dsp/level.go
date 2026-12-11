package dsp

import "math"

// FloorDB is returned for digital silence.
const FloorDB = -120.0

// RMSdBFS returns the RMS level of x in dBFS (full-scale sine is about -3 dB).
func RMSdBFS(x []float32) float64 {
	if len(x) == 0 {
		return FloorDB
	}
	var s float64
	for _, v := range x {
		s += float64(v) * float64(v)
	}
	return powToDB(s / float64(len(x)))
}

// PeakdBFS returns the peak level of x in dBFS.
func PeakdBFS(x []float32) float64 {
	var p float32
	for _, v := range x {
		if v < 0 {
			v = -v
		}
		if v > p {
			p = v
		}
	}
	return powToDB(float64(p) * float64(p))
}

func powToDB(p float64) float64 {
	if !(p > 1e-12) {
		return FloorDB
	}
	return 10 * math.Log10(p)
}

// DBToLinear converts a gain in dB to a linear amplitude factor.
func DBToLinear(db float64) float32 { return float32(math.Pow(10, db/20)) }

// ApplyGain multiplies x in place by g.
func ApplyGain(x []float32, g float32) {
	if g == 1 {
		return
	}
	for i := range x {
		x[i] *= g
	}
}

// Meter tracks a smoothed RMS level with a decaying peak hold, for UI meters.
// Not safe for concurrent use.
type Meter struct {
	RMS  float64 // dBFS of the last frame
	Peak float64 // held peak, decays DecayDBPerFrame per frame
	// DecayDBPerFrame defaults to 0.6 dB (30 dB/s at 20 ms frames).
	DecayDBPerFrame float64
}

func NewMeter() *Meter { return &Meter{RMS: FloorDB, Peak: FloorDB, DecayDBPerFrame: 0.6} }

// Update feeds one frame and returns its RMS level.
func (m *Meter) Update(x []float32) float64 {
	m.RMS = RMSdBFS(x)
	p := PeakdBFS(x)
	if p >= m.Peak {
		m.Peak = p
	} else {
		m.Peak = math.Max(m.Peak-m.DecayDBPerFrame, p)
	}
	return m.RMS
}
