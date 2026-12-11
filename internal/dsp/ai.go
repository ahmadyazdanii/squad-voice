package dsp

import "squadvoice/internal/rnnoise"

// NoiseMode selects the noise suppressor of the capture chain.
type NoiseMode int

const (
	// NoiseOff leaves the microphone signal as it is.
	NoiseOff NoiseMode = iota
	// NoiseStandard is the spectral suppressor (NoiseSuppressor): steady
	// noise such as a fan, at most 12 dB.
	NoiseStandard
	// NoiseAI is the RNNoise neural suppressor (AISuppressor): it also removes
	// short, sudden noise while someone talks, and reports a voice probability.
	NoiseAI
)

// AISuppressor runs RNNoise over 20 ms frames (two 10 ms RNNoise frames). Not
// safe for concurrent use; Process does not allocate.
type AISuppressor struct {
	d     *rnnoise.Denoiser
	clean [2 * rnnoise.FrameSize]float32
	// Failures counts frames that were replaced by the clean input because
	// the network state turned invalid (it is reset each time).
	Failures int
}

// AIDelay is the delay in samples that AISuppressor adds (10 ms).
const AIDelay = rnnoise.FrameSize

// NewAISuppressor creates the denoiser state. Do it outside the audio
// callback.
func NewAISuppressor() *AISuppressor { return &AISuppressor{d: rnnoise.New()} }

// Reset forgets all audio and network state.
func (a *AISuppressor) Reset() { a.d.Reset() }

// Process denoises one frame in place (len(x) must be 960) and returns the
// voice probability of the frame, the larger of its two halves (0 to 1). If
// the state turns out invalid, x is left as the input, the state is reset and
// ok is false.
func (a *AISuppressor) Process(x []float32) (voice float64, ok bool) {
	if len(x) != len(a.clean) {
		return 0, false
	}
	copy(a.clean[:], x)
	for h := 0; h < len(x); h += rnnoise.FrameSize {
		v, good := a.d.Process(x[h:h+rnnoise.FrameSize], x[h:h+rnnoise.FrameSize])
		if !good {
			a.d.Reset()
			a.Failures++
			// The input is still in a.clean (sanitised by Denoiser only
			// where it was non-finite).
			for i, c := range a.clean {
				if !(c >= -8 && c <= 8) {
					c = 0
				}
				x[i] = c
			}
			return 0, false
		}
		if float64(v) > voice {
			voice = float64(v)
		}
	}
	return voice, true
}
