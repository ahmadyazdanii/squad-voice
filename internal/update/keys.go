// Package update checks GitHub for a new SquadVoice release, verifies it
// against an embedded Ed25519 public key, and swaps the executable. See
// docs/10-updates.md for the security design.
package update

import (
	"crypto/ed25519"
	"encoding/base64"
)

// trustedKeysB64 lists the public keys whose signatures are accepted, as the
// base64 of the 32-byte Ed25519 public key (the output of
// `go run ./tools/signrelease -keygen <file>`). Several keys allow rotation:
// add the new key in one release, sign with it from the next, and drop the old
// one later (docs/06-development.md).
//
// The matching private seed lives only in the repository secret
// SQUADVOICE_UPDATE_KEY and the owner's offline backup. If this list is ever
// empty the updater is disabled and the app says so.
var trustedKeysB64 = []string{
	"UwmQsyfqpx1hDMRYFg3Er0vPZSZOMlp8KaBRR5EaBSU=", // first release key, 2026-12
}

// trustedKeys is trustedKeysB64 decoded. Malformed entries are skipped (and
// reported by the tests), never trusted.
var trustedKeys = parseKeys(trustedKeysB64)

// MaxTrustedKeys bounds the key list.
const MaxTrustedKeys = 8

func parseKeys(in []string) []ed25519.PublicKey {
	var out []ed25519.PublicKey
	for _, s := range in {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil || len(b) != ed25519.PublicKeySize || len(out) >= MaxTrustedKeys {
			continue
		}
		out = append(out, ed25519.PublicKey(b))
	}
	return out
}

// IsTrusted reports whether pub is one of the public keys this build accepts.
// The release signer uses it to refuse a seed that no client would trust.
func IsTrusted(pub ed25519.PublicKey) bool {
	for _, k := range trustedKeys {
		if k.Equal(pub) {
			return true
		}
	}
	return false
}
