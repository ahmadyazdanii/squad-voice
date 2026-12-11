package identity

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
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
