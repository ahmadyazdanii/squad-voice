package vcodec

import "bytes"

// H.264 NAL unit types used here.
const (
	nalSlice     = 1
	nalIDR       = 5
	nalSEI       = 6
	nalSPS       = 7
	nalPPS       = 8
	nalAUD       = 9
	nalSubsetSPS = 15 // SVC/MVC extension: never used by our encoder
)

var startCode = []byte{0, 0, 0, 1}

// nextStartCode finds the next 3-byte start code at or after from. It returns
// the index of the first 0x000001 and ok=false when there is none.
func nextStartCode(b []byte, from int) (int, bool) {
	if from < 0 {
		from = 0
	}
	if from >= len(b) {
		return 0, false
	}
	i := bytes.Index(b[from:], []byte{0, 0, 1})
	if i < 0 {
		return 0, false
	}
	return from + i, true
}

// forEachNAL calls fn with every NAL unit (without start code and without
// trailing zero bytes) of an Annex-B stream. fn returning false stops the walk.
func forEachNAL(b []byte, fn func(nal []byte) bool) {
	pos, ok := nextStartCode(b, 0)
	for ok {
		start := pos + 3
		next, more := nextStartCode(b, start)
		end := len(b)
		if more {
			end = next
		}
		nal := b[start:end]
		for len(nal) > 0 && nal[len(nal)-1] == 0 { // zero_byte of the next 4-byte start code
			nal = nal[:len(nal)-1]
		}
		if len(nal) > 0 && !fn(nal) {
			return
		}
		pos, ok = next, more
	}
}

// accessUnitInfo summarizes the NAL types of one access unit.
type accessUnitInfo struct {
	idr, sps, pps bool
}

func inspect(au []byte) accessUnitInfo {
	var info accessUnitInfo
	forEachNAL(au, func(nal []byte) bool {
		switch nal[0] & 0x1F {
		case nalIDR:
			info.idr = true
		case nalSPS:
			info.sps = true
		case nalPPS:
			info.pps = true
		}
		return true
	})
	return info
}

// IsKeyframe reports whether an Annex-B access unit contains an IDR slice.
func IsKeyframe(au []byte) bool { return inspect(au).idr }

// HasParameterSets reports whether the access unit carries both SPS and PPS.
func HasParameterSets(au []byte) bool {
	i := inspect(au)
	return i.sps && i.pps
}

// parameterSets extracts SPS and PPS NAL units as an Annex-B byte string with
// 4-byte start codes, or nil when either is missing.
func parameterSets(au []byte) []byte {
	var sps, pps []byte
	forEachNAL(au, func(nal []byte) bool {
		switch nal[0] & 0x1F {
		case nalSPS:
			if sps == nil {
				sps = nal
			}
		case nalPPS:
			if pps == nil {
				pps = nal
			}
		}
		return true
	})
	if sps == nil || pps == nil {
		return nil
	}
	out := make([]byte, 0, len(sps)+len(pps)+8)
	out = append(out, startCode...)
	out = append(out, sps...)
	out = append(out, startCode...)
	out = append(out, pps...)
	return out
}

// isAnnexB reports whether b starts with an Annex-B start code.
func isAnnexB(b []byte) bool {
	return bytes.HasPrefix(b, []byte{0, 0, 1}) || bytes.HasPrefix(b, startCode)
}

// withParameterSets returns au with params placed in front, unless au already
// carries SPS and PPS. A leading access unit delimiter stays first.
func withParameterSets(au, params []byte) []byte {
	if len(params) == 0 || HasParameterSets(au) {
		return au
	}
	out := make([]byte, 0, len(au)+len(params))
	// Keep an AUD (if present) at the start of the access unit.
	if pos, ok := nextStartCode(au, 0); ok && pos <= 1 {
		start := pos + 3
		if start < len(au) && au[start]&0x1F == nalAUD {
			next, more := nextStartCode(au, start)
			if more {
				if next > 0 && au[next-1] == 0 {
					next--
				}
				out = append(out, au[:next]...)
				out = append(out, params...)
				return append(out, au[next:]...)
			}
		}
	}
	out = append(out, params...)
	return append(out, au...)
}

// StreamSize returns the picture size announced by the SPS of an Annex-B access
// unit (after cropping), or ok=false when there is no parsable SPS. The decoder
// uses it to refuse oversized streams before any memory is allocated for them.
func StreamSize(au []byte) (w, h int, ok bool) {
	forEachNAL(au, func(nal []byte) bool {
		if nal[0]&0x1F != nalSPS {
			return true
		}
		if info, err := parseSPS(nal); err == nil {
			w, h, ok = info.Width, info.Height, true
		} else {
			w, h, ok = -1, -1, true // an SPS we cannot parse is treated as hostile
		}
		return false
	})
	return w, h, ok
}

// CheckStream is the guard the decoder runs before an access unit reaches the
// Media Foundation decoder, which allocates by what an SPS announces. It looks
// at every SPS in the unit, not only the first, and judges the coded size (whole
// macroblocks, which is what is allocated) as well as the cropped one. A subset
// SPS (NAL type 15) is refused: it can announce a second, unchecked size, and
// we never send one. An SPS we cannot parse counts as hostile.
func CheckStream(au []byte) error {
	bad := false
	forEachNAL(au, func(nal []byte) bool {
		switch nal[0] & 0x1F {
		case nalSubsetSPS:
			bad = true
		case nalSPS:
			info, err := parseSPS(nal)
			if err != nil || !validSize(info.Width, info.Height) || !validCodedSize(info.CodedW, info.CodedH) {
				bad = true
			}
		}
		return !bad
	})
	if bad {
		return ErrBadStream
	}
	return nil
}
