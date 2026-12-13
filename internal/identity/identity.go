// Package identity manages the long-term X25519 device key. The private key
// is stored only in DPAPI-protected form.
package identity

import (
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

const fileMagic = "SQID1"

// LoadOrCreate loads the identity at path, or creates and stores a new one if
// the file does not exist. created reports whether a new key was made.
func LoadOrCreate(path string) (kp proto.Keypair, created bool, err error) {
	blob, err := os.ReadFile(path)
	switch {
	case err == nil:
		kp, err = decode(blob)
		return kp, false, err
	case !errors.Is(err, os.ErrNotExist):
		return kp, false, fmt.Errorf("identity: read: %w", err)
	}
	kp, err = proto.GenerateKeypair()
	if err != nil {
		return kp, false, err
	}
	protected, err := protect(append([]byte(fileMagic), kp.Private[:]...))
	if err != nil {
		return proto.Keypair{}, false, fmt.Errorf("identity: protect: %w", err)
	}
	if err := atomicfile.Write(path, protected, 0o600); err != nil {
		return proto.Keypair{}, false, fmt.Errorf("identity: write: %w", err)
	}
	return kp, true, nil
}

func decode(blob []byte) (proto.Keypair, error) {
	plain, err := unprotect(blob)
	if err != nil {
		return proto.Keypair{}, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	defer clear(plain)
	if len(plain) != len(fileMagic)+32 || string(plain[:len(fileMagic)]) != fileMagic {
		return proto.Keypair{}, fmt.Errorf("%w: unexpected content", ErrUnreadable)
	}
	var priv [32]byte
	copy(priv[:], plain[len(fileMagic):])
	kp, err := proto.KeypairFromPrivate(priv)
	if err != nil {
		return proto.Keypair{}, fmt.Errorf("%w: invalid key", ErrUnreadable)
	}
	return kp, nil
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
