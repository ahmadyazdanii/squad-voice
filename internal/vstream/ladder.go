package vstream

// Preset selects the quality ladder and bitrate cap of a share.
type Preset uint8

// Presets, numbered like the quality field of the ShareState message.
const (
	PresetAuto Preset = iota
	PresetLow
	PresetMedium
	PresetHigh
)

// PresetFromQuality maps the wire quality value to a Preset; unknown values
// select PresetAuto.
func PresetFromQuality(q uint8) Preset {
	if q <= uint8(PresetHigh) {
		return Preset(q)
	}
	return PresetAuto
}

// Rate limits of the encoder target.
const (
	// MinKbps is the lowest target bitrate.
	MinKbps = 250
	// StartKbps is the initial target bitrate (limited by the preset cap).
	StartKbps = 1500
)

// level is one step of a quality ladder: it applies while the target is at
// least minKbps.
type level struct {
	height  int
	fps     int
	minKbps int
}

var (
	ladderHigh = []level{
		{1080, 30, 2500}, {720, 30, 1200}, {720, 15, 600}, {540, 15, 350}, {360, 10, 0},
	}
	ladderMedium = ladderHigh[1:]
	ladderLow    = ladderHigh[2:]
)

// CapKbps returns the highest target bitrate of the preset.
func (p Preset) CapKbps() int {
	switch p {
	case PresetLow:
		return 1000
	case PresetMedium:
		return 2000
	default:
		return 4000
	}
}

func (p Preset) ladder() []level {
	switch p {
	case PresetLow:
		return ladderLow
	case PresetMedium:
		return ladderMedium
	default:
		return ladderHigh
	}
}

// Encoded size limits of the wire protocol.
const (
	minDim    = 16
	maxWidth  = 1920
	maxHeight = 1088
)

// fitSize returns the even encoded size for a source of srcW x srcH at the
// given ladder height. It keeps the aspect ratio and never upscales.
func fitSize(srcW, srcH, height int) (w, h int) {
	if srcW <= 0 || srcH <= 0 {
		srcW, srcH = 1920, 1080
	}
	scale := min(1, float64(height)/float64(srcH), float64(maxWidth)/float64(srcW),
		float64(maxHeight)/float64(srcH))
	w = even(int(float64(srcW)*scale + 0.5))
	h = even(int(float64(srcH)*scale + 0.5))
	return min(max(w, minDim), maxWidth), min(max(h, minDim), maxHeight)
}

func even(v int) int { return v &^ 1 }
