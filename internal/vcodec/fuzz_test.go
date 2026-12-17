package vcodec

import "testing"

// FuzzStreamParsers feeds arbitrary bytes to the SPS and Annex-B code, which
// handles data from other participants: it must never panic or loop, and what
// the guard accepts must stay inside the limits.
func FuzzStreamParsers(f *testing.F) {
	f.Add(annexB(sps1080, testPPS, testIDR))
	f.Add(annexB(cropSPS(120, 68, 0, 4), testPPS, testIDR))
	f.Add(annexB(cropSPS(256, 144, 10, 10), subsetSPS()))
	f.Add([]byte{0, 0, 1, 0x67, 0x64, 0, 0x28, 0xFF, 0xFF, 0xFF, 0xFF})
	f.Add([]byte{0, 0, 0, 1, 0x67, 0x42, 0, 0x1F, 0, 0, 3, 0, 0, 3})
	f.Fuzz(func(t *testing.T, b []byte) {
		StreamSize(b)
		IsKeyframe(b)
		HasParameterSets(b)
		withParameterSets(b, []byte{0, 0, 0, 1, 0x67, 1, 0, 0, 0, 1, 0x68, 1})
		parameterSets(b)
		if CheckStream(b) == nil {
			forEachNAL(b, func(nal []byte) bool {
				if nal[0]&0x1F == nalSPS {
					i, err := parseSPS(nal)
					if err != nil || !validSize(i.Width, i.Height) || !validCodedSize(i.CodedW, i.CodedH) {
						t.Fatalf("accepted an SPS outside the limits: %+v %v", i, err)
					}
				}
				return true
			})
		}
		if len(b) > 4 {
			parseSPS(b)
		}
	})
}
