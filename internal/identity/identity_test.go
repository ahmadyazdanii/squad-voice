package identity

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"squadvoice/internal/proto"
	"testing"
)

func TestLoadOrCreate(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("DPAPI is Windows-only")
	}
	p := filepath.Join(t.TempDir(), "sub", "identity.bin")
	k1, created, err := LoadOrCreate(p)
	if err != nil || !created {
		t.Fatal(err, created)
	}
	raw, _ := os.ReadFile(p)
	if bytes.Contains(raw, k1.Private[:]) {
		t.Fatal("private key stored in clear")
	}
	k2, created, err := LoadOrCreate(p)
	if err != nil || created || k2 != k1 {
		t.Fatal("reload mismatch", err)
	}
}

func TestUnreadableIsNeverOverwritten(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("DPAPI is Windows-only")
	}
	p := filepath.Join(t.TempDir(), "identity.bin")
	junk := []byte("this is not a dpapi blob")
	os.WriteFile(p, junk, 0o600)
	_, _, err := LoadOrCreate(p)
	if !errors.Is(err, ErrUnreadable) {
		t.Fatal("expected ErrUnreadable, got", err)
	}
	if got, _ := os.ReadFile(p); !bytes.Equal(got, junk) {
		t.Fatal("file was modified")
	}
	// empty file too
	os.WriteFile(p, nil, 0o600)
	if _, _, err := LoadOrCreate(p); !errors.Is(err, ErrUnreadable) {
		t.Fatal(err)
	}
}

func skipUnlessWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("DPAPI is Windows-only")
	}
}

func TestDeviceCreateReload(t *testing.T) {
	skipUnlessWindows(t)
	p := filepath.Join(t.TempDir(), "identity.bin")
	d1, created, err := LoadOrCreateDevice(p)
	if err != nil || !created {
		t.Fatal(err, created)
	}
	if len(d1.Sign) != ed25519.PrivateKeySize {
		t.Fatal("no signing key")
	}
	raw, _ := os.ReadFile(p)
	if bytes.Contains(raw, d1.X25519.Private[:]) || bytes.Contains(raw, d1.Sign.Seed()) {
		t.Fatal("private key stored in clear")
	}
	d2, created, err := LoadOrCreateDevice(p)
	if err != nil || created {
		t.Fatal(err, created)
	}
	if d2.X25519 != d1.X25519 || !bytes.Equal(d2.Sign, d1.Sign) {
		t.Fatal("reload mismatch")
	}
	// the legacy API sees the same X25519 key
	kp, created, err := LoadOrCreate(p)
	if err != nil || created || kp != d1.X25519 {
		t.Fatal("legacy API mismatch", err)
	}
	// and the signing key really signs
	sig := ed25519.Sign(d2.Sign, []byte("m"))
	if !ed25519.Verify(d2.SignPublic(), []byte("m"), sig) {
		t.Fatal("signature does not verify")
	}
}

// writeV1 writes an identity file in the old SQID1 format.
func writeV1(t *testing.T, p string, priv [32]byte) {
	t.Helper()
	blob, err := protect(append([]byte(magicV1), priv[:]...))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, blob, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeFromV1KeepsX25519(t *testing.T) {
	skipUnlessWindows(t)
	for _, viaLegacy := range []bool{false, true} {
		p := filepath.Join(t.TempDir(), "identity.bin")
		old, err := proto.GenerateKeypair()
		if err != nil {
			t.Fatal(err)
		}
		writeV1(t, p, old.Private)
		before, _ := os.ReadFile(p)

		var d Device
		if viaLegacy {
			kp, created, err := LoadOrCreate(p)
			if err != nil || created || kp != old {
				t.Fatal("legacy load of v1 file", err)
			}
			d, _, err = LoadOrCreateDevice(p)
			if err != nil {
				t.Fatal(err)
			}
		} else {
			var created bool
			d, created, err = LoadOrCreateDevice(p)
			if err != nil || created {
				t.Fatal(err, created)
			}
		}
		if d.X25519 != old || len(d.Sign) != ed25519.PrivateKeySize {
			t.Fatal("upgrade lost or changed the X25519 key")
		}
		after, _ := os.ReadFile(p)
		if bytes.Equal(before, after) {
			t.Fatal("file was not rewritten")
		}
		plain, err := unprotect(after)
		if err != nil || string(plain[:5]) != magicV2 || len(plain) != 5+64 {
			t.Fatal("file is not SQID2")
		}
		// the upgrade is stable: a second load returns the same keys
		d2, _, err := LoadOrCreateDevice(p)
		if err != nil || d2.X25519 != d.X25519 || !bytes.Equal(d2.Sign, d.Sign) {
			t.Fatal("second load differs", err)
		}
	}
}

func TestCorruptContentRejected(t *testing.T) {
	skipUnlessWindows(t)
	good := make([]byte, 32)
	good[0] = 7
	cases := map[string][]byte{
		"short":         []byte("SQI"),
		"bad magic":     append([]byte("SQID9"), good...),
		"v1 too short":  append([]byte(magicV1), good[:31]...),
		"v1 too long":   append(append([]byte(magicV1), good...), 0),
		"v2 missing":    append([]byte(magicV2), good...),
		"v2 too long":   append(append([]byte(magicV2), make([]byte, 64)...), 1),
		"v1 raw magic2": append([]byte(magicV1), make([]byte, 64)...),
	}
	for name, plain := range cases {
		p := filepath.Join(t.TempDir(), "identity.bin")
		blob, err := protect(plain)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(p, blob, 0o600)
		if _, _, err := LoadOrCreateDevice(p); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: expected ErrUnreadable, got %v", name, err)
		}
		if got, _ := os.ReadFile(p); !bytes.Equal(got, blob) {
			t.Errorf("%s: file was modified", name)
		}
	}
}

func TestDeviceUnreadableIsNeverOverwritten(t *testing.T) {
	skipUnlessWindows(t)
	p := filepath.Join(t.TempDir(), "identity.bin")
	junk := []byte("this is not a dpapi blob")
	os.WriteFile(p, junk, 0o600)
	if _, _, err := LoadOrCreateDevice(p); !errors.Is(err, ErrUnreadable) {
		t.Fatal("expected ErrUnreadable, got", err)
	}
	if got, _ := os.ReadFile(p); !bytes.Equal(got, junk) {
		t.Fatal("file was modified")
	}
}
