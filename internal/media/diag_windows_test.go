//go:build windows

package media

import (
	"os"
	"testing"
)

// Diagnostics against the real system media controls; they play nothing,
// touch no window and write no file. Run with
// SQUADVOICE_DIAG=1 go test ./internal/media -run Diag -v

func TestDiagSessions(t *testing.T) {
	if os.Getenv("SQUADVOICE_DIAG") != "1" {
		t.Skip("set SQUADVOICE_DIAG=1 to run the real-system diagnostics")
	}
	if !Supported() {
		t.Skip("the system media controls need Windows 10 1809 or newer")
	}
	r, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	list, err := r.Sessions()
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	t.Logf("%d media sessions:", len(list))
	for _, s := range list {
		t.Logf("  app=%-48q playing=%-5v title=%q artist=%q", s.AppID, s.Playing, s.Title, s.Artist)
		// Read the cover too (read only): it must decode into a small JPEG.
		cur, err := r.Now(s.AppID, true)
		if err != nil {
			t.Logf("    Now: %v", err)
			continue
		}
		t.Logf("    cover: %d bytes", len(cur.Art))
		if len(cur.Art) > MaxArtBytes {
			t.Errorf("cover too big: %d", len(cur.Art))
		}
	}
	if _, err := r.Now("definitely-not-running-xyz.exe", false); err != ErrNoSession {
		t.Fatalf("unknown app: %v", err)
	}
}
