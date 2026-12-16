package vcodec

import "errors"

// spsInfo is the part of a sequence parameter set the decoder guard needs.
type spsInfo struct {
	Profile, Level int
	Width, Height  int // after cropping
	CodedW, CodedH int // whole macroblocks, before cropping
}

var errSPS = errors.New("vcodec: malformed SPS")

// bitReader reads an RBSP (emulation prevention bytes already removed).
type bitReader struct {
	b   []byte
	pos int // bit position
	err bool
}

func (r *bitReader) bit() uint32 {
	if r.pos>>3 >= len(r.b) {
		r.err = true
		return 0
	}
	v := uint32(r.b[r.pos>>3]>>(7-uint(r.pos&7))) & 1
	r.pos++
	return v
}

func (r *bitReader) bits(n int) uint32 {
	var v uint32
	for i := 0; i < n; i++ {
		v = v<<1 | r.bit()
	}
	return v
}

// ue reads an unsigned Exp-Golomb value; values above 2^31 count as errors.
func (r *bitReader) ue() uint32 {
	zeros := 0
	for r.bit() == 0 {
		zeros++
		if zeros > 31 || r.err {
			r.err = true
			return 0
		}
	}
	if zeros == 0 {
		return 0
	}
	return (1 << uint(zeros)) - 1 + r.bits(zeros)
}

func (r *bitReader) se() int32 {
	v := r.ue()
	if v&1 == 1 {
		return int32((v + 1) >> 1)
	}
	return -int32(v >> 1)
}

// unescape removes emulation prevention bytes (00 00 03 -> 00 00).
func unescape(b []byte) []byte {
	out := make([]byte, 0, len(b))
	zeros := 0
	for _, c := range b {
		if zeros >= 2 && c == 3 {
			zeros = 0
			continue
		}
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
		out = append(out, c)
	}
	return out
}

func skipScalingList(r *bitReader, size int) {
	last, next := 8, 8
	for j := 0; j < size; j++ {
		if next != 0 {
			delta := int(r.se())
			next = (last + delta + 256) % 256
		}
		if next != 0 {
			last = next
		}
		if r.err {
			return
		}
	}
}

// parseSPS decodes the dimensions from an SPS NAL unit (including its header byte).
func parseSPS(nal []byte) (spsInfo, error) {
	var info spsInfo
	if len(nal) < 5 || nal[0]&0x1F != nalSPS {
		return info, errSPS
	}
	info.Profile, info.Level = int(nal[1]), int(nal[3])
	r := &bitReader{b: unescape(nal[4:])}
	r.ue() // seq_parameter_set_id
	chroma := uint32(1)
	switch info.Profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		chroma = r.ue()
		if chroma > 3 {
			return info, errSPS
		}
		if chroma == 3 {
			r.bit() // separate_colour_plane_flag
		}
		r.ue() // bit_depth_luma_minus8
		r.ue() // bit_depth_chroma_minus8
		r.bit()
		if r.bit() == 1 { // seq_scaling_matrix_present_flag
			n := 8
			if chroma == 3 {
				n = 12
			}
			for i := 0; i < n; i++ {
				if r.bit() == 1 {
					if i < 6 {
						skipScalingList(r, 16)
					} else {
						skipScalingList(r, 64)
					}
				}
			}
		}
	}
	r.ue()          // log2_max_frame_num_minus4
	switch r.ue() { // pic_order_cnt_type
	case 0:
		r.ue()
	case 1:
		r.bit()
		r.se()
		r.se()
		n := r.ue()
		if n > 255 {
			return info, errSPS
		}
		for i := uint32(0); i < n; i++ {
			r.se()
		}
	}
	r.ue() // max_num_ref_frames
	r.bit()
	mbsW := int64(r.ue()) + 1
	mbsH := int64(r.ue()) + 1
	frameMbsOnly := r.bit()
	if frameMbsOnly == 0 {
		r.bit()
	}
	r.bit() // direct_8x8_inference_flag
	var cl, cr, ct, cb int64
	if r.bit() == 1 {
		cl, cr, ct, cb = int64(r.ue()), int64(r.ue()), int64(r.ue()), int64(r.ue())
	}
	if r.err {
		return info, errSPS
	}
	unitX, unitY := int64(1), int64(2-frameMbsOnly)
	switch chroma {
	case 1:
		unitX, unitY = 2, 2*unitY
	case 2:
		unitX = 2
	}
	mbsH *= int64(2 - frameMbsOnly)
	w := mbsW*16 - (cl+cr)*unitX
	h := mbsH*16 - (ct+cb)*unitY
	if w <= 0 || h <= 0 || w > 1<<20 || h > 1<<20 {
		return info, errSPS
	}
	info.Width, info.Height = int(w), int(h)
	info.CodedW, info.CodedH = int(mbsW*16), int(mbsH*16)
	return info, nil
}
