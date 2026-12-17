package client

import (
	"testing"
	"time"
)

// A link is lost after the silence timeout, but not on the first tick after
// the process stood still: the answers may be waiting unread in the socket.
func TestSilentSkipsTheTickAfterAStall(t *testing.T) {
	tm := Timings{PingInterval: 100 * time.Millisecond, SilenceTimeout: 2 * time.Second}
	now := time.Unix(1000, 0)
	recv := func(ago time.Duration) int64 { return now.Add(-ago).UnixNano() }
	for _, c := range []struct {
		name      string
		sinceTick time.Duration
		heard     time.Duration
		skipped   bool
		want      bool
	}{
		{"on time, heard lately", 100 * time.Millisecond, 150 * time.Millisecond, false, false},
		{"on time, quiet too long", 100 * time.Millisecond, 2100 * time.Millisecond, false, true},
		{"a bit late, quiet too long", 250 * time.Millisecond, 2100 * time.Millisecond, false, true},
		{"after a stall, quiet too long", 4 * time.Second, 4100 * time.Millisecond, false, false},
		{"late twice in a row, quiet too long", 4 * time.Second, 8 * time.Second, true, true},
	} {
		lost, stalled := silent(now, now.Add(-c.sinceTick), recv(c.heard), tm, c.skipped)
		if lost != c.want {
			t.Errorf("%s: lost = %v, want %v", c.name, lost, c.want)
		}
		if stalled && c.skipped {
			t.Errorf("%s: skipped two rounds in a row", c.name)
		}
	}
}
