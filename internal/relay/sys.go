package relay

import (
	"errors"
	"fmt"
	"os/user"
	"strconv"
)

// System is what the state directory needs from the operating system beyond
// plain files: who runs this program, who owns the directory, handing a file to
// that owner and making a directory change durable. The real one is
// platform-specific (sys_unix.go, sys_windows.go); tests give another so that
// the rules for a command run as root can be checked without being root.
type System interface {
	// Euid is the effective user of the process (-1: the system has no such thing).
	Euid() int
	// DirOwner is the owner and group of a directory (ok false: unknown).
	DirOwner(dir string) (uid, gid int, ok bool)
	// Chown hands a file to uid and gid.
	Chown(path string, uid, gid int) error
	// SyncDir makes the creation, rename or removal of entries in dir durable.
	SyncDir(dir string) error
}

// ErrNotDirOwner is returned by the commands that write when the user who runs
// them is neither root nor the owner of the data directory: whatever they wrote
// would be unreadable by the service that uses the directory.
var ErrNotDirOwner = errors.New("relay: wrong user for this data directory")

// checkWriter refuses a user that must not write to dir: not root and not the
// directory's owner. Root is let through (its files are handed to the owner).
func checkWriter(sys System, dir string) error {
	euid := sys.Euid()
	if euid < 0 || euid == 0 {
		return nil
	}
	uid, _, ok := sys.DirOwner(dir)
	if !ok || uid == euid {
		return nil
	}
	name := strconv.Itoa(uid)
	if u, err := user.LookupId(name); err == nil && u.Username != "" {
		name = u.Username
	}
	return fmt.Errorf("%w: %s belongs to the user %q, and this command was run as another user: "+
		"run it as that user, for example `sudo -u %s squadvoice-relay ...`", ErrNotDirOwner, dir, name, name)
}
