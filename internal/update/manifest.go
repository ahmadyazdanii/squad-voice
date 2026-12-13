package update

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Domain separates update signatures from any other use of the key: the
// signed message is Domain followed by the exact bytes of update.json.
const Domain = "squadvoice-update-v1\n"

// Limits.
const (
	MaxManifestSize = 16 << 10
	MaxExeSize      = 64 << 20
	SigSize         = ed25519.SignatureSize
)

// Fixed names.
const (
	ProductName   = "squadvoice"
	AssetExe      = "SquadVoice.exe"
	AssetManifest = "update.json"
	AssetSig      = "update.json.sig"
)

// Manifest is update.json. The field order here is the canonical order.
type Manifest struct {
	Schema     int    `json:"schema"`
	Product    string `json:"product"`
	Version    string `json:"version"`
	Tag        string `json:"tag"`
	Asset      string `json:"asset"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	Published  string `json:"published"`
	MinVersion string `json:"minVersion"`
}

// Verification errors.
var (
	ErrSignature = errors.New("update: signature does not verify")
	ErrManifest  = errors.New("update: manifest is not acceptable")
)

// Encode returns the canonical JSON of m: fixed field order, no whitespace.
func (m Manifest) Encode() ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// SignedMessage is what the signature covers.
func SignedMessage(manifest []byte) []byte {
	return append([]byte(Domain), manifest...)
}

// Sign signs the exact manifest bytes.
func Sign(priv ed25519.PrivateKey, manifest []byte) []byte {
	return ed25519.Sign(priv, SignedMessage(manifest))
}

// VerifySignature checks sig over manifest with any of keys.
func VerifySignature(keys []ed25519.PublicKey, manifest, sig []byte) error {
	if len(sig) != SigSize || len(manifest) == 0 || len(manifest) > MaxManifestSize {
		return ErrSignature
	}
	msg := SignedMessage(manifest)
	for _, k := range keys {
		if len(k) == ed25519.PublicKeySize && ed25519.Verify(k, msg, sig) {
			return nil
		}
	}
	return ErrSignature
}

// Decode parses manifest bytes strictly: unknown fields are refused and the
// bytes must be exactly the canonical encoding of what they say, so there is
// only one byte string for a given manifest. Call it only after the signature
// verified.
func Decode(b []byte) (Manifest, error) {
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("%w: %v", ErrManifest, err)
	}
	canon, err := m.Encode()
	if err != nil || !bytes.Equal(canon, b) {
		return Manifest{}, fmt.Errorf("%w: not canonical", ErrManifest)
	}
	return m, nil
}

// Validate checks the fields of a verified manifest against the running
// version: product, schema, stable semantic version strictly greater than
// current, tag, asset, size, hash and time format.
func (m Manifest) Validate(current Version) (Version, error) {
	bad := func(s string) (Version, error) { return Version{}, fmt.Errorf("%w: %s", ErrManifest, s) }
	if m.Schema != 1 {
		return bad("schema")
	}
	if m.Product != ProductName {
		return bad("product")
	}
	v, err := ParseVersion(m.Version)
	if err != nil || !v.Stable() {
		return bad("version")
	}
	if v.Compare(current) <= 0 {
		return bad("not newer than the running version")
	}
	if m.Tag != "v"+m.Version {
		return bad("tag")
	}
	if m.Asset != AssetExe {
		return bad("asset")
	}
	if m.Size <= 0 || m.Size > MaxExeSize {
		return bad("size")
	}
	if !isHex64(m.SHA256) {
		return bad("sha256")
	}
	if _, err := time.Parse(time.RFC3339, m.Published); err != nil {
		return bad("published")
	}
	if m.MinVersion != "" {
		if _, err := ParseVersion(m.MinVersion); err != nil {
			return bad("minVersion")
		}
	}
	return v, nil
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// NeedsManual reports whether the running version is older than minVersion,
// so the update cannot be applied in place.
func (m Manifest) NeedsManual(current Version) bool {
	if m.MinVersion == "" {
		return false
	}
	min, err := ParseVersion(m.MinVersion)
	return err != nil || current.Compare(min) < 0
}
