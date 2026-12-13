package update

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// File names next to the running executable.
const (
	OldSuffix = ".old"
	TempName  = "SquadVoice.update.tmp"
)

// OldPath is where the previous executable is kept after an update.
func OldPath(exe string) string { return exe + OldSuffix }

// TempPath is where the new executable is staged.
func TempPath(exe string) string { return filepath.Join(filepath.Dir(exe), TempName) }

// fsOps are the file operations of a swap; tests inject failures.
type fsOps struct {
	Rename func(from, to string) error
	Remove func(path string) error
}

var realFS = fsOps{Rename: os.Rename, Remove: os.Remove}

// Swap is an executable replacement that can be undone.
type Swap struct {
	exe, old, staged string
	fs               fsOps
	swapped          bool
}

// Prepare re-verifies the staged file against the signed manifest (size and
// SHA-256, so a file changed after verification is never installed), then
// replaces exe with it: the running exe is renamed to exe.old (Windows allows
// renaming a running image) and the staged file takes its name. On any error
// everything is put back.
func Prepare(exe, staged string, m Manifest) (*Swap, error) { return prepare(realFS, exe, staged, m) }

func prepare(fs fsOps, exe, staged string, m Manifest) (*Swap, error) {
	if err := verifyFile(staged, m.Size, m.SHA256); err != nil {
		return nil, err
	}
	s := &Swap{exe: exe, old: OldPath(exe), staged: staged, fs: fs}
	if _, err := os.Lstat(s.old); err == nil {
		if err := fs.Remove(s.old); err != nil {
			return nil, fmt.Errorf("update: could not remove the previous backup: %w", err)
		}
	}
	if err := fs.Rename(exe, s.old); err != nil {
		return nil, fmt.Errorf("update: could not move the current program aside: %w", err)
	}
	if err := fs.Rename(staged, exe); err != nil {
		if rerr := fs.Rename(s.old, exe); rerr != nil {
			return nil, fmt.Errorf("update: could not install (%v) and could not restore: %w; the old program is %s", err, rerr, s.old)
		}
		return nil, fmt.Errorf("update: could not install the new program: %w", err)
	}
	s.swapped = true
	return s, nil
}

// Rollback puts the previous executable back. The new one is kept as the
// staged file name (it is not running).
func (s *Swap) Rollback() error {
	if !s.swapped {
		return nil
	}
	if err := s.fs.Rename(s.exe, s.staged); err != nil {
		return fmt.Errorf("update: could not undo the update: %w (the previous program is %s)", err, s.old)
	}
	if err := s.fs.Rename(s.old, s.exe); err != nil {
		return fmt.Errorf("update: could not restore the previous program: %w (it is %s)", err, s.old)
	}
	s.swapped = false
	return nil
}

func verifyFile(path string, size int64, sum string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, MaxExeSize+1))
	if err != nil {
		return err
	}
	if n != size || hex.EncodeToString(h.Sum(nil)) != sum {
		return errors.New("update: staged file does not match the signed manifest")
	}
	return nil
}

// Launch starts exe with args, detached from this process.
func Launch(exe string, args []string) (*exec.Cmd, error) {
	cmd := exec.Command(exe, args...)
	cmd.Dir = filepath.Dir(exe)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

// StillRunningAfter waits d and reports an error if the started process has
// already exited (a crash on start).
func StillRunningAfter(cmd *exec.Cmd, d time.Duration) error {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			return errors.New("update: the new version exited right after starting")
		}
		return fmt.Errorf("update: the new version exited right after starting: %w", err)
	case <-time.After(d):
		return nil
	}
}

// DirWritable reports whether files can be created in dir (a probe file is
// created and removed).
func DirWritable(dir string) bool {
	var b [6]byte
	_, _ = rand.Read(b[:])
	p := filepath.Join(dir, ".squadvoice-write-test-"+hex.EncodeToString(b[:]))
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false
	}
	f.Close()
	return os.Remove(p) == nil
}

// CleanStale removes a leftover staged download. The previous executable
// (exe.old) is kept for a while; see ScheduleOldCleanup.
func CleanStale(exe string) { _ = os.Remove(TempPath(exe)) }

// OldKeepTime is how long the previous executable stays after the new one
// started, so a new version that crashes on every start can be recovered.
const OldKeepTime = 60 * time.Second

// ScheduleOldCleanup deletes exe.old once this process has run for
// OldKeepTime, retrying briefly if it is locked. The returned function
// cancels the timer.
func ScheduleOldCleanup(exe string) (cancel func()) {
	old := OldPath(exe)
	if _, err := os.Lstat(old); err != nil {
		return func() {}
	}
	t := time.AfterFunc(OldKeepTime, func() {
		for i := 0; i < 10; i++ {
			if err := os.Remove(old); err == nil || errors.Is(err, os.ErrNotExist) {
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
	})
	return func() { t.Stop() }
}

// ExePath is the absolute, symlink-resolved path of the running program.
func ExePath() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return filepath.Abs(p)
}

// ReleasePageURL is where the user can download a version by hand.
func ReleasePageURL(tag string) string {
	if !tagRE.MatchString(tag) || strings.Contains(tag, "..") {
		return ReleasesURL
	}
	return ReleasesURL + "/tag/" + tag
}
