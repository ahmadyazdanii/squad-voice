package relay_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"squadvoice/internal/relay"
)

// On Windows a file that another program has open (a virus scanner, an indexer,
// a reader of ours) cannot be deleted until it lets go. The removal of the
// claim file is tried again for a short while instead of giving up (the relay
// asks again only if it still sees the file, and a failure to remove a file the
// relay has decided to remove must not go unseen).
// The store's retry sleeps on virtual time here, so the 300 ms that the file stays
// open are exact and the test does not wait for them.
func TestRemovingAFileThatIsOpenWaitsForIt(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows refuses to delete an open file")
	}
	bubble(t, func(t *testing.T) {
		dir := t.TempDir()
		st, err := relay.OpenDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, rec, err := relay.NewClaim(time.Now().Add(-time.Hour), true)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SaveClaim(rec); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, relay.ClaimFile)
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(300*time.Millisecond, func() { f.Close() })
		if err := st.SaveClaim(nil); err != nil {
			t.Fatalf("removing a file that is open for 300 ms: %v", err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("the file is still there: %v", err)
		}
	})
}
