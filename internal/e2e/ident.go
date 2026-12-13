package e2e

import (
	"crypto/ed25519"
	"crypto/sha256"
	"errors"

	"squadvoice/internal/proto"
)

// PublicIdentity is the public half of a device: its X25519 key (Noise static
// key) and its Ed25519 signing key.
type PublicIdentity struct {
	X25519  [32]byte
	Ed25519 ed25519.PublicKey
}

// Equal reports whether both keys match.
func (p PublicIdentity) Equal(o PublicIdentity) bool {
	return p.X25519 == o.X25519 && p.Ed25519.Equal(o.Ed25519)
}

// wellFormed reports whether the identity has plausible keys: an Ed25519 key of
// the right length and an X25519 key that is not all zero.
func (p PublicIdentity) wellFormed() bool {
	return len(p.Ed25519) == ed25519.PublicKeySize && p.X25519 != [32]byte{}
}

// BindingLen is the length of an identity binding signature.
const BindingLen = ed25519.SignatureSize

func bindingMessage(x25519 [32]byte) []byte {
	m := make([]byte, 0, len(LabelBinding)+32)
	m = append(m, LabelBinding...)
	return append(m, x25519[:]...)
}

// Bind proves that the holder of the Ed25519 key sign also holds the X25519
// key x25519: it returns Sign(ed25519, "squadvoice e2e v2 id" || x25519_pub).
// A verifier that got the binding inside a Noise-authenticated message knows
// that the same device holds both keys.
func Bind(sign ed25519.PrivateKey, x25519 [32]byte) ([]byte, error) {
	if len(sign) != ed25519.PrivateKeySize {
		return nil, errors.New("e2e: bad signing key")
	}
	return ed25519.Sign(sign, bindingMessage(x25519)), nil
}

// VerifyBinding reports whether sig is a valid binding of id's two keys.
func VerifyBinding(id PublicIdentity, sig []byte) bool {
	if !id.wellFormed() || len(sig) != BindingLen {
		return false
	}
	return ed25519.Verify(id.Ed25519, bindingMessage(id.X25519), sig)
}

// SafetyCode is the short code a host and a joining member compare by voice:
// Crockford base32 of the first 5 bytes of
// SHA-256("squadvoice sas2" || host Ed25519 || member Ed25519 || member X25519),
// formatted XXXX-XXXX. It depends only on device keys, so a forwarder cannot
// influence it.
func SafetyCode(host, member PublicIdentity) string {
	h := sha256.New()
	h.Write([]byte(LabelSafety))
	// Both Ed25519 keys are 32 bytes (checked by wellFormed callers); pad or
	// cut defensively so malformed input still gives a deterministic value
	// rather than an ambiguous concatenation.
	h.Write(fixed32(host.Ed25519))
	h.Write(fixed32(member.Ed25519))
	h.Write(member.X25519[:])
	s := proto.EncodeBase32(h.Sum(nil)[:5])
	return s[:4] + "-" + s[4:]
}

func fixed32(b []byte) []byte {
	var out [32]byte
	copy(out[:], b)
	return out[:]
}
