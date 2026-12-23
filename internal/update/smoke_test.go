//go:build smoke

package update

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// The real HTTP transport must give up a body that stops arriving. The rules of
// the time limit are checked on virtual time in TestSlowServerTimesOut.
func TestSmokeSlowServerTimesOut(t *testing.T) {
	f := newFakeRelease(t, "1.4.0")
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.tweak = func(path string, w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(path, "/SquadVoice.exe") {
			w.Write(f.exe[:100])
			w.(http.Flusher).Flush()
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return true
		}
		return false
	}
	u, exe := f.updater(t, "1.3.0", func(o *Options) { o.FileTimeout = 2 * time.Second })
	if err := u.Check(context.Background()); err == nil {
		t.Fatal("slow download accepted")
	}
	if _, err := os.Stat(TempPath(exe)); err == nil {
		t.Fatal("partial file kept")
	}
}
