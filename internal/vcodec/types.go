package vcodec

import (
	"errors"
	"fmt"
	"time"

	"squadvoice/internal/screen"
)

// Size limits. They match the wire protocol bounds and protect the decoder.
const (
	MinDim    = 16
	MaxWidth  = 1920
	MaxHeight = 1088
)

var (
	// ErrUnsupported is returned where Media Foundation is not available.
	ErrUnsupported = errors.New("vcodec: media foundation is not available on this system")
	// ErrClosed is returned after Close.
	ErrClosed = errors.New("vcodec: closed")
	// ErrBadSize is returned for dimensions outside the supported range.
	ErrBadSize = errors.New("vcodec: unsupported picture size")
	// ErrBadStream is returned for H.264 data the decoder refuses (for example
	// an SPS announcing a size above the bound).
	ErrBadStream = errors.New("vcodec: invalid or oversized H.264 stream")
)

// HRESULTError wraps a failed Media Foundation call.
type HRESULTError struct {
	Op string
	HR uint32
}

func (e *HRESULTError) Error() string {
	return fmt.Sprintf("vcodec: %s failed: HRESULT 0x%08X", e.Op, e.HR)
}

// validSize reports whether w x h is inside the supported range.
func validSize(w, h int) bool {
	return w >= MinDim && h >= MinDim && w <= MaxWidth && h <= MaxHeight
}

// EncoderConfig describes an encoder instance. The picture size is fixed for
// the life of the encoder; create a new one when the resolution changes.
type EncoderConfig struct {
	// Width and Height are the encoded size: even, 16..1920 x 16..1088.
	Width, Height int
	// FPS is the nominal frame rate (1..60).
	FPS int
	// Bitrate is the target in bits per second.
	Bitrate int
	// Device enables the hardware path: the encoder is matched to this
	// device's adapter and can take GPU frames from the capturer. Nil forces
	// the software encoder with CPU input.
	Device *screen.Device
	// ForceSoftware skips hardware encoders even when Device is set.
	ForceSoftware bool
	// KeyframeInterval is the safety keyframe period (default 10 s). Other
	// keyframes only come on request.
	KeyframeInterval time.Duration
}

// EncoderInfo describes the encoder that was selected.
type EncoderInfo struct {
	// Name is the MFT friendly name, for example "Intel(R) Quick Sync Video H.264 Encoder MFT".
	Name string
	// Hardware is true for a GPU encoder.
	Hardware bool
	// GPUInput is true when GPU textures are consumed without a CPU copy.
	GPUInput bool
	// Adapter is the adapter name for hardware encoders.
	Adapter string
}

// Packet is one encoded access unit in Annex-B format. Keyframes always start
// with SPS and PPS.
type Packet struct {
	Data     []byte
	Keyframe bool
	// Timestamp is the value given to Encode for the source picture.
	Timestamp time.Duration
}

// EncoderStats are counters of an encoder.
type EncoderStats struct {
	Frames    uint64 // pictures accepted
	Dropped   uint64 // pictures skipped because the encoder was busy
	Keyframes uint64
	Bytes     uint64
}

// Frame is a decoded NV12 picture. Its slices point into decoder memory and
// are only valid during the callback that receives it.
type Frame struct {
	Width, Height int
	Y             []byte
	YStride       int
	UV            []byte
	UVStride      int
}

// Size is the byte size of a packed NV12 image.
func nv12Size(w, h int) int { return w * h * 3 / 2 }

// validCodedSize judges the macroblock-aligned size an SPS announces against
// the same limits rounded up to whole macroblocks: 1080 rows are coded as 1088,
// and a stream may not hide a large picture behind a small crop.
func validCodedSize(w, h int) bool {
	up := func(v int) int { return (v + 15) &^ 15 }
	return w >= MinDim && h >= MinDim && w <= up(MaxWidth) && h <= up(MaxHeight)
}
