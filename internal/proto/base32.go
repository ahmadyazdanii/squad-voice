package proto

import "errors"

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var crockfordDecode [256]int8

func init() {
	for i := range crockfordDecode {
		crockfordDecode[i] = -1
	}
	for i := 0; i < len(crockford); i++ {
		c := crockford[i]
		crockfordDecode[c] = int8(i)
		if c >= 'A' && c <= 'Z' {
			crockfordDecode[c+'a'-'A'] = int8(i)
		}
	}
	// Crockford's look-alike aliases.
	for _, p := range [...]struct {
		c byte
		v int8
	}{{'O', 0}, {'o', 0}, {'I', 1}, {'i', 1}, {'L', 1}, {'l', 1}} {
		crockfordDecode[p.c] = p.v
	}
}

// ErrBase32 is returned for malformed Crockford base32 input.
var ErrBase32 = errors.New("proto: invalid base32")

// EncodeBase32 encodes b as uppercase Crockford base32 without padding.
func EncodeBase32(b []byte) string {
	out := make([]byte, 0, (len(b)*8+4)/5)
	var acc uint32
	var bits uint
	for _, v := range b {
		acc = acc<<8 | uint32(v)
		bits += 8
		for bits >= 5 {
			bits -= 5
			out = append(out, crockford[(acc>>bits)&31])
		}
		acc &= 1<<bits - 1
	}
	if bits > 0 {
		out = append(out, crockford[(acc<<(5-bits))&31])
	}
	return string(out)
}

// DecodeBase32 decodes Crockford base32 (case-insensitive, no separators).
// Non-canonical encodings (non-zero trailing bits, impossible lengths) are
// rejected so that every byte string has exactly one accepted spelling.
func DecodeBase32(s string) ([]byte, error) {
	switch len(s) % 8 {
	case 1, 3, 6:
		return nil, ErrBase32
	}
	out := make([]byte, 0, len(s)*5/8)
	var acc uint32
	var bits uint
	for i := 0; i < len(s); i++ {
		v := crockfordDecode[s[i]]
		if v < 0 {
			return nil, ErrBase32
		}
		acc = acc<<5 | uint32(v)
		bits += 5
		if bits >= 8 {
			bits -= 8
			out = append(out, byte(acc>>bits))
			acc &= 1<<bits - 1
		}
	}
	if acc != 0 {
		return nil, ErrBase32
	}
	return out, nil
}
