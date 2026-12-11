//go:build windows

package audio

import (
	"testing"
	"unsafe"
)

// The COM structs are passed to WASAPI by pointer, so their layout must match
// the C headers exactly on amd64.
func TestStructLayouts(t *testing.T) {
	var w waveFormatExtensible
	checks := []struct {
		name      string
		got, want uintptr
	}{
		{"sizeof WAVEFORMATEXTENSIBLE", unsafe.Sizeof(w), 40},
		{"offset nSamplesPerSec", unsafe.Offsetof(w.SamplesPerSec), 4},
		{"offset nBlockAlign", unsafe.Offsetof(w.BlockAlign), 12},
		{"offset cbSize", unsafe.Offsetof(w.CbSize), 16},
		{"offset wValidBitsPerSample", unsafe.Offsetof(w.ValidBits), 18},
		{"offset dwChannelMask", unsafe.Offsetof(w.ChannelMask), 20},
		{"offset SubFormat", unsafe.Offsetof(w.SubFormat), 24},
		{"sizeof PROPVARIANT", unsafe.Sizeof(propVariant{}), 24},
		{"sizeof PROPERTYKEY", unsafe.Sizeof(propertyKey{}), 20},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %d, want %d", c.name, c.got, c.want)
		}
	}
	f := floatFormat(1)
	if f.BlockAlign != 4 || f.AvgBytesPerSec != 192000 || f.ChannelMask != 4 {
		t.Errorf("mono format %+v", f)
	}
	f = floatFormat(2)
	if f.BlockAlign != 8 || f.AvgBytesPerSec != 384000 || f.ChannelMask != 3 {
		t.Errorf("stereo format %+v", f)
	}
}
