//go:build windows

package relay

// On Windows there is no root and no owner to hand files to, and a directory
// needs no sync after a rename: the relay is written for Unix servers, and this
// only has to build and let the tests run.
type realSystem struct{}

func (realSystem) Euid() int                               { return -1 }
func (realSystem) DirOwner(string) (uid, gid int, ok bool) { return 0, 0, false }
func (realSystem) Chown(string, int, int) error            { return nil }
func (realSystem) SyncDir(string) error                    { return nil }
