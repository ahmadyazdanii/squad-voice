//go:build !windows

package vcodec

import (
	"time"

	"squadvoice/internal/screen"
)

// MaxAccessUnit bounds the size of one access unit given to Decode.
const MaxAccessUnit = 4 << 20

// DecoderStats are counters of a decoder.
type DecoderStats struct {
	Frames, Errors, Rejected, Resets uint64
}

// Encoder is a placeholder: Media Foundation only exists on Windows.
type Encoder struct{}

// NewEncoder always fails on this platform.
func NewEncoder(EncoderConfig) (*Encoder, error) { return nil, ErrUnsupported }

// Info returns the zero value.
func (e *Encoder) Info() EncoderInfo { return EncoderInfo{} }

// Stats returns zero counters.
func (e *Encoder) Stats() EncoderStats { return EncoderStats{} }

// RequestKeyframe does nothing.
func (e *Encoder) RequestKeyframe() {}

// SetBitrate is not supported here.
func (e *Encoder) SetBitrate(int) error { return ErrUnsupported }

// EncodeNV12 is not supported here.
func (e *Encoder) EncodeNV12([]byte, time.Duration) ([]Packet, error) { return nil, ErrUnsupported }

// EncodeFrame is not supported here.
func (e *Encoder) EncodeFrame(*screen.Frame, time.Duration) ([]Packet, error) {
	return nil, ErrUnsupported
}

// Close does nothing.
func (e *Encoder) Close() {}

// Decoder is a placeholder.
type Decoder struct{}

// NewDecoder always fails on this platform.
func NewDecoder() (*Decoder, error) { return nil, ErrUnsupported }

// Stats returns zero counters.
func (d *Decoder) Stats() DecoderStats { return DecoderStats{} }

// Decode is not supported here.
func (d *Decoder) Decode([]byte, func(*Frame)) error { return ErrUnsupported }

// Reset is not supported here.
func (d *Decoder) Reset() error { return ErrUnsupported }

// Close does nothing.
func (d *Decoder) Close() {}
