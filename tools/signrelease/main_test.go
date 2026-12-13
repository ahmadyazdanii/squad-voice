package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"squadvoice/internal/update"
)

func TestSignThenVerifyWithUpdater(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "SquadVoice.exe")
	os.WriteFile(exe, []byte("program bytes"), 0o600)
	seed := make([]byte, 32)
	rand.Read(seed)
	pub := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	out := filepath.Join(dir, "dist")
	var buf bytes.Buffer
	if err := run([]string{"-exe", exe, "-version", "1.4.0", "-out", out}, base64.StdEncoding.EncodeToString(seed), &buf, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	mb, _ := os.ReadFile(filepath.Join(out, "update.json"))
	sig, _ := os.ReadFile(filepath.Join(out, "update.json.sig"))
	if len(sig) != 64 {
		t.Fatal("sig size")
	}
	if err := update.VerifySignature([]ed25519.PublicKey{pub}, mb, sig); err != nil {
		t.Fatal(err)
	}
	m, err := update.Decode(mb)
	if err != nil {
		t.Fatal(err)
	}
	cur, _ := update.ParseVersion("1.3.0")
	if _, err := m.Validate(cur); err != nil {
		t.Fatal(err)
	}
	if m.Size != 13 || m.Published != "2026-12-01T10:00:00Z" {
		t.Fatalf("%+v", m)
	}
	if strings.Contains(buf.String(), base64.StdEncoding.EncodeToString(seed)) {
		t.Fatal("private key printed")
	}
}

func TestRefusals(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "x.exe")
	os.WriteFile(exe, []byte("x"), 0o600)
	seed := base64.StdEncoding.EncodeToString(make([]byte, 32))
	var buf bytes.Buffer
	for name, args := range map[string][]string{
		"pre":     {"-exe", exe, "-version", "1.4.0-rc.1"},
		"v":       {"-exe", exe, "-version", "v1.4.0"},
		"missing": {"-exe", filepath.Join(dir, "none"), "-version", "1.4.0"},
	} {
		if err := run(append(args, "-out", dir), seed, &buf, time.Now()); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if run([]string{"-exe", exe, "-version", "1.4.0"}, "", &buf, time.Now()) == nil {
		t.Error("no key accepted")
	}
	if run([]string{"-exe", exe, "-version", "1.4.0"}, "AAAA", &buf, time.Now()) == nil {
		t.Error("short key accepted")
	}
}

func TestKeygen(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "k.seed")
	var buf bytes.Buffer
	if err := run([]string{"-keygen", p}, "", &buf, time.Now()); err != nil {
		t.Fatal(err)
	}
	seedText, _ := os.ReadFile(p)
	seed, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(string(seedText)))
	if len(seed) != 32 {
		t.Fatal("seed size")
	}
	if strings.Contains(buf.String(), strings.TrimSpace(string(seedText))) {
		t.Fatal("private seed printed")
	}
	pub := base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey))
	if !strings.Contains(buf.String(), "public key: "+pub) {
		t.Fatal("public key not printed")
	}
	if run([]string{"-keygen", p}, "", &buf, time.Now()) == nil {
		t.Fatal("overwrote an existing key")
	}
}
