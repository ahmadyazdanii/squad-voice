package relay_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"squadvoice/internal/relay"
)

var stateFiles = []string{relay.KeyFile, relay.ConfigFile, relay.OwnerFile, relay.ClaimFile, relay.RegistryFile,
	relay.RulesFile, relay.InvitesFile, relay.PassesFile}

// Whatever is in a state file, loading it returns an error or a state, never a
// panic, and a damaged file is never repaired.
func FuzzLoadStateFile(f *testing.F) {
	dir := f.TempDir()
	if _, err := relay.Init(relay.InitOptions{Dir: dir, Public: "127.0.0.1:7788", Now: func() time.Time { return time.Unix(1_800_000_000, 0) }}); err != nil {
		f.Fatal(err)
	}
	st, err := relay.OpenDir(dir)
	if err != nil {
		f.Fatal(err)
	}
	orig := map[string][]byte{}
	for _, n := range stateFiles {
		orig[n], _ = os.ReadFile(filepath.Join(dir, n))
	}
	f.Add(uint8(0), []byte(`{"version":1,"private":"00"}`))
	f.Add(uint8(2), []byte(`{"version":1,"x25519":"00","ed25519":"00","room":"00","claimed":"x"}`))
	f.Add(uint8(3), []byte(`{"version":1,"psk":"","proofHash":"","created":"","expires":""}`))
	f.Add(uint8(4), []byte("registry"))
	f.Add(uint8(6), []byte(`{"version":1,"invites":[{"secret":"","created":"","expires":"","uses":1,"usesLeft":1}]}`))
	f.Add(uint8(7), []byte(`{"version":1,"active":["00"],"ended":["00"]}`))
	f.Add(uint8(1), []byte{})
	f.Fuzz(func(t *testing.T, which uint8, data []byte) {
		name := stateFiles[int(which)%len(stateFiles)]
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		_, _ = st.Load()
		if b, _ := os.ReadFile(p); string(b) != string(data) {
			t.Fatalf("Load rewrote %s", name)
		}
		if orig[name] == nil {
			os.Remove(p)
		} else {
			os.WriteFile(p, orig[name], 0o600)
		}
	})
}
