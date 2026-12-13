// Package identity manages the long-term device keys (X25519 and Ed25519). The
// private keys are stored only in DPAPI-protected form.
package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"os"

	"squadvoice/internal/atomicfile"
	"squadvoice/internal/proto"
)

// ErrUnreadable means the identity file exists but could not be decrypted or
// parsed (for example it belongs to another Windows user). The file is left
// untouched: silently replacing it would destroy the user's identity.
var ErrUnreadable = errors.New("identity: file exists but cannot be decrypted")

const (
	magicV1 = "SQID1" // X25519 private key (32 bytes)
	magicV2 = "SQID2" // X25519 private key (32 bytes) || Ed25519 seed (32 bytes)
)

// Device is the long-term identity of one installation: an X25519 key (Noise
// static key for transport and pairwise channels) and an Ed25519 key (signs the
// device's own announcements; the host's one signs the member list).
type Device struct {
	X25519 proto.Keypair
	Sign   ed25519.PrivateKey
}

// SignPublic returns the Ed25519 public key.
func (d Device) SignPublic() ed25519.PublicKey {
	return d.Sign.Public().(ed25519.PublicKey)
}

// ErrUpgradeFailed marks a failure to rewrite an SQID1 file as SQID2. The old file is
// still intact and the returned Device is valid for this run.
var ErrUpgradeFailed = errors.New("identity: upgrade to SQID2 failed")

// LoadOrCreate loads the X25519 identity at path, or creates and stores a new
// one if the file does not exist. created reports whether a new key was made.
// It is the original API kept for existing callers; it uses the same file as
// LoadOrCreateDevice and ignores the signing key. A failure to upgrade an old
// file in place is not an error here: the X25519 key is unchanged and the
// upgrade is retried on the next load.
func LoadOrCreate(path string) (kp proto.Keypair, created bool, err error) {
	d, created, err := loadOrCreateDevice(path)
	if err != nil && !errors.Is(err, ErrUpgradeFailed) {
		return proto.Keypair{}, false, err
	}
	kp = d.X25519
	clear(d.Sign)
	return kp, created, nil
}

// LoadOrCreateDevice loads the device identity at path, or creates and stores
// a new one if the file does not exist. A file in the old SQID1 format (X25519
// key only) is upgraded in place: the X25519 key is kept, an Ed25519 key is
// generated, and the SQID2 file is written atomically. An unreadable or
// corrupt file is never replaced (ErrUnreadable).
func LoadOrCreateDevice(path string) (dev Device, created bool, err error) {
	return loadOrCreateDevice(path)
}

func loadOrCreateDevice(path string) (dev Device, created bool, err error) {
	blob, err := os.ReadFile(path)
	switch {
	case err == nil:
		var upgrade bool
		dev, upgrade, err = decode(blob)
		if err != nil {
			return Device{}, false, err
		}
		if upgrade {
			if err := write(path, dev); err != nil {
				return dev, false, fmt.Errorf("%w: %v", ErrUpgradeFailed, err)
			}
		}
		return dev, false, nil
	case !errors.Is(err, os.ErrNotExist):
		return Device{}, false, fmt.Errorf("identity: read: %w", err)
	}
	kp, err := proto.GenerateKeypair()
	if err != nil {
		return Device{}, false, err
	}
	_, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return Device{}, false, err
	}
	dev = Device{X25519: kp, Sign: sk}
	if err := write(path, dev); err != nil {
		return Device{}, false, err
	}
	return dev, true, nil
}

// write stores dev as an SQID2 file, atomically.
func write(path string, dev Device) error {
	plain := make([]byte, 0, len(magicV2)+64)
	plain = append(plain, magicV2...)
	plain = append(plain, dev.X25519.Private[:]...)
	plain = append(plain, dev.Sign.Seed()...)
	defer clear(plain)
	protected, err := protect(plain)
	if err != nil {
		return fmt.Errorf("identity: protect: %w", err)
	}
	if err := atomicfile.Write(path, protected, 0o600); err != nil {
		return fmt.Errorf("identity: write: %w", err)
	}
	return nil
}

// decode parses an identity file. For an SQID1 file it generates a new Ed25519
// key and reports upgrade=true; the caller must persist it.
func decode(blob []byte) (dev Device, upgrade bool, err error) {
	plain, err := unprotect(blob)
	if err != nil {
		return Device{}, false, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	defer clear(plain)
	if len(plain) < len(magicV1) {
		return Device{}, false, fmt.Errorf("%w: unexpected content", ErrUnreadable)
	}
	var priv [32]byte
	defer clear(priv[:])
	switch {
	case string(plain[:len(magicV1)]) == magicV1 && len(plain) == len(magicV1)+32:
		copy(priv[:], plain[len(magicV1):])
		upgrade = true
	case string(plain[:len(magicV2)]) == magicV2 && len(plain) == len(magicV2)+64:
		copy(priv[:], plain[len(magicV2):])
	default:
		return Device{}, false, fmt.Errorf("%w: unexpected content", ErrUnreadable)
	}
	kp, err := proto.KeypairFromPrivate(priv)
	if err != nil {
		return Device{}, false, fmt.Errorf("%w: invalid key", ErrUnreadable)
	}
	if upgrade {
		_, sk, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return Device{}, false, err
		}
		return Device{X25519: kp, Sign: sk}, true, nil
	}
	// A seed of any 32 bytes is a valid Ed25519 key.
	return Device{X25519: kp, Sign: ed25519.NewKeyFromSeed(plain[len(magicV2)+32:])}, false, nil
}

// Protect encrypts plain for the current Windows user (DPAPI) under a purpose
// string, so a blob made for one purpose cannot be opened as another (for
// example an update resume file cannot be read as the identity file).
func Protect(purpose string, plain []byte) ([]byte, error) {
	return protectWith([]byte("squadvoice "+purpose+" v1"), plain)
}

// Unprotect reverses Protect for the same purpose and user.
func Unprotect(purpose string, blob []byte) ([]byte, error) {
	return unprotectWith([]byte("squadvoice "+purpose+" v1"), blob)
}
