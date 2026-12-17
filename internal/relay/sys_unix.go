//go:build !windows

package relay

import (
	"os"
	"syscall"
)

type realSystem struct{}

func (realSystem) Euid() int { return os.Geteuid() }

func (realSystem) DirOwner(dir string) (uid, gid int, ok bool) {
	fi, err := os.Stat(dir)
	if err != nil {
		return 0, 0, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}

func (realSystem) Chown(path string, uid, gid int) error { return os.Chown(path, uid, gid) }

func (realSystem) SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
