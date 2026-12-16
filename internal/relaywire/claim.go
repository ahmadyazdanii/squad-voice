package relaywire

import (
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"strings"
	"unicode"

	"squadvoice/internal/proto"
)

// A claim code is 16 Crockford base32 characters (80 random bits), shown as
// XXXX-XXXX-XXXX-XXXX. It is single use and valid for ClaimTTL. The claimer
// derives two values from it:
//
//	psk   = HKDF-SHA256(code bytes, info "squadvoice relay claim psk")   the Noise PSK of the claim handshake
//	proof = HKDF-SHA256(code bytes, info "squadvoice relay claim proof") sent inside the claim Init
//
// The relay keeps psk and SHA-256("squadvoice relay claim proof hash" || proof),
// never the code. The proof is what makes a handshake with a wrong code fail
// silently (Noise IKpsk2 mixes the PSK in only after the first message).
const (
	// ClaimCodeChars is the length of a claim code in characters.
	ClaimCodeChars = 16
	claimCodeBytes = 10
)

// ErrClaimCode is returned for a malformed claim code.
var ErrClaimCode = errors.New("relaywire: invalid claim code")

// NewClaimCode makes a fresh random claim code (formatted with dashes).
func NewClaimCode() (string, error) {
	var b [claimCodeBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return formatClaim(b[:]), nil
}

func formatClaim(b []byte) string {
	s := proto.EncodeBase32(b)
	return s[0:4] + "-" + s[4:8] + "-" + s[8:12] + "-" + s[12:16]
}

// ParseClaimCode accepts a claim code with or without dashes and spaces, in
// any case, and returns its canonical form and its 10 raw bytes.
func ParseClaimCode(s string) (canonical string, raw [10]byte, err error) {
	if len(s) > 64 {
		return "", raw, ErrClaimCode
	}
	var sb strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if r == '-' || unicode.IsSpace(r) {
			continue
		}
		if r > unicode.MaxASCII {
			return "", raw, ErrClaimCode
		}
		sb.WriteRune(r)
	}
	if sb.Len() != ClaimCodeChars {
		return "", raw, ErrClaimCode
	}
	b, derr := proto.DecodeBase32(sb.String())
	if derr != nil || len(b) != claimCodeBytes {
		return "", raw, ErrClaimCode
	}
	copy(raw[:], b)
	return formatClaim(b), raw, nil
}

// ClaimSecrets derives the claim PSK and proof from a claim code.
func ClaimSecrets(code string) (psk, proof [32]byte, err error) {
	_, raw, err := ParseClaimCode(code)
	if err != nil {
		return psk, proof, err
	}
	p, err := hkdf.Key(sha256.New, raw[:], nil, "squadvoice relay claim psk", 32)
	if err != nil {
		return psk, proof, err
	}
	q, err := hkdf.Key(sha256.New, raw[:], nil, "squadvoice relay claim proof", 32)
	if err != nil {
		return psk, proof, err
	}
	copy(psk[:], p)
	copy(proof[:], q)
	return psk, proof, nil
}

// ProofHash is what the relay stores of a claim proof.
func ProofHash(proof [32]byte) [32]byte {
	h := sha256.New()
	h.Write([]byte("squadvoice relay claim proof hash"))
	h.Write(proof[:])
	var out [32]byte
	h.Sum(out[:0])
	return out
}

// CheckProof reports, in constant time, whether proof matches a stored hash.
func CheckProof(proof, hash [32]byte) bool {
	got := ProofHash(proof)
	return subtle.ConstantTimeCompare(got[:], hash[:]) == 1
}
