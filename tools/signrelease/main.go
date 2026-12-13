// Command signrelease signs a SquadVoice release for the in-app updater.
//
// Sign (CI, tag builds only):
//
//	SQUADVOICE_UPDATE_KEY=<base64 32-byte seed> signrelease -exe dist/SquadVoice.exe -version 1.4.0 -out dist
//
// writes dist/update.json and dist/update.json.sig. Generate a key pair once:
//
//	signrelease -keygen update-key.seed
//
// writes the private seed to that file (mode 0600, never overwritten, never
// printed) and prints only the public key to paste into
// internal/update/keys.go.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"squadvoice/internal/update"
)

const keyEnv = "SQUADVOICE_UPDATE_KEY"

func main() {
	if err := run(os.Args[1:], os.Getenv(keyEnv), os.Stdout, time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "signrelease:", err)
		os.Exit(1)
	}
}

// trusted is replaced in tests, which sign with throwaway keys.
var trusted = update.IsTrusted

func run(args []string, keyB64 string, stdout io.Writer, now time.Time) error {
	fs := flag.NewFlagSet("signrelease", flag.ContinueOnError)
	keygen := fs.String("keygen", "", "write a new private seed to this file and print the public key")
	exe := fs.String("exe", "", "path of SquadVoice.exe")
	version := fs.String("version", "", "version without the leading v (for example 1.4.0)")
	out := fs.String("out", ".", "directory for update.json and update.json.sig")
	minVersion := fs.String("min-version", "", "oldest version that may update to this one in place")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *keygen != "" {
		return keyGen(*keygen, stdout)
	}
	if keyB64 == "" {
		return errors.New(keyEnv + " is not set")
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(keyB64))
	if err != nil || len(seed) != ed25519.SeedSize {
		return errors.New(keyEnv + " must be the base64 of a 32-byte seed")
	}
	priv := ed25519.NewKeyFromSeed(seed)
	clear(seed)
	if !trusted(priv.Public().(ed25519.PublicKey)) {
		return errors.New(keyEnv + " does not match any public key embedded in internal/update/keys.go; clients would reject this release")
	}
	m, err := buildManifest(*exe, *version, *minVersion, now)
	if err != nil {
		return err
	}
	b, err := m.Encode()
	if err != nil {
		return err
	}
	sig := update.Sign(priv, b)
	// Verify what we are about to publish with the matching public key.
	if err := update.VerifySignature([]ed25519.PublicKey{priv.Public().(ed25519.PublicKey)}, b, sig); err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, update.AssetManifest), b, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, update.AssetSig), sig, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "signed %s %s (%d bytes, sha256 %s)\n", m.Tag, m.Asset, m.Size, m.SHA256)
	return nil
}

func buildManifest(exe, version, minVersion string, now time.Time) (update.Manifest, error) {
	v, err := update.ParseVersion(version)
	if err != nil || !v.Stable() {
		return update.Manifest{}, errors.New("-version must be a stable MAJOR.MINOR.PATCH version")
	}
	if minVersion != "" {
		if _, err := update.ParseVersion(minVersion); err != nil {
			return update.Manifest{}, errors.New("-min-version is not a valid version")
		}
	}
	f, err := os.Open(exe)
	if err != nil {
		return update.Manifest{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, update.MaxExeSize+1))
	if err != nil {
		return update.Manifest{}, err
	}
	if n == 0 || n > update.MaxExeSize {
		return update.Manifest{}, errors.New("the executable is empty or larger than the updater accepts")
	}
	return update.Manifest{Schema: 1, Product: update.ProductName, Version: version, Tag: "v" + version,
		Asset: update.AssetExe, Size: n, SHA256: hex.EncodeToString(h.Sum(nil)),
		Published: now.UTC().Format(time.RFC3339), MinVersion: minVersion}, nil
}

func keyGen(path string, stdout io.Writer) error {
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return err
	}
	defer clear(seed)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // never overwrite a key
	if err != nil {
		return err
	}
	if _, err := f.WriteString(base64.StdEncoding.EncodeToString(seed) + "\n"); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	pub := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	fmt.Fprintf(stdout, "private seed written to %s (keep it secret; store it only as the GitHub Actions secret %s)\n", path, keyEnv)
	fmt.Fprintf(stdout, "public key: %s\n", base64.StdEncoding.EncodeToString(pub))
	return nil
}
