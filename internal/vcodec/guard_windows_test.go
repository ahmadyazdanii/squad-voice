//go:build windows

package vcodec

import (
	"errors"
	"testing"
)

// A big picture hidden behind a small crop, a second SPS, or a subset SPS must
// be refused before the Media Foundation decoder sees it, and refusing must not
// cost a decoder rebuild.
func TestDecoderRefusesHiddenBigPictures(t *testing.T) {
	dec := newDecoder(t)
	small := cropSPS(40, 30, 0, 0)
	cases := map[string][]byte{
		"cropped":     annexB(cropSPS(256, 144, (4096-640)/2, (2304-480)/2), testPPS, testIDR),
		"second SPS":  annexB(small, cropSPS(512, 512, 0, 0), testPPS, testIDR),
		"subset SPS":  annexB(small, subsetSPS(), testPPS, testIDR),
		"coded 1104h": annexB(cropSPS(120, 69, 0, 8), testPPS, testIDR),
	}
	for name, au := range cases {
		for i := 0; i < 20; i++ {
			if err := dec.Decode(au, func(*Frame) {}); !errors.Is(err, ErrBadStream) {
				t.Fatalf("%s: %v", name, err)
			}
		}
	}
	if s := dec.Stats(); s.Rejected != 80 || s.Resets != 0 {
		t.Fatalf("stats %+v: refused streams must not rebuild the decoder", s)
	}
}
