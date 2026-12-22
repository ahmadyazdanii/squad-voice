package relay_test

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"squadvoice/internal/relay"
)

// On Windows a file that another program has open without sharing (a virus
// scanner, an indexer, or the rename that puts a new claim file in place)
// cannot be opened for a moment. A relay that reads its claim file every
// second must not take that for a file it cannot read: that closes the room.
func TestReadingAFileThatIsLockedForAMomentWaitsForIt(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir := t.TempDir()
		st, err := relay.OpenDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, rec, err := relay.NewClaim(time.Now(), true)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SaveClaim(rec); err != nil {
			t.Fatal(err)
		}
		p, _ := syscall.UTF16PtrFromString(filepath.Join(dir, relay.ClaimFile))
		h, err := syscall.CreateFile(p, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
		if err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(300*time.Millisecond, func() { syscall.CloseHandle(h) })
		got, err := st.LoadClaim()
		if err != nil || got == nil {
			t.Fatalf("reading a file that is locked for 300 ms: %v, %v", got, err)
		}
	})
}

// A file that stays locked is still an error: the relay still fails closed
// when it cannot tell whether it has been told to forget its owner.
func TestReadingAFileThatStaysLockedFails(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir := t.TempDir()
		st, err := relay.OpenDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, rec, err := relay.NewClaim(time.Now(), true)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SaveClaim(rec); err != nil {
			t.Fatal(err)
		}
		p, _ := syscall.UTF16PtrFromString(filepath.Join(dir, relay.ClaimFile))
		h, err := syscall.CreateFile(p, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer syscall.CloseHandle(h)
		if _, err := st.LoadClaim(); err == nil {
			t.Fatal("a file that stays locked was read")
		}
	})
}
