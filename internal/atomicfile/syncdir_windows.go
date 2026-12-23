//go:build windows

package atomicfile

// SyncDir makes the renames made in dir durable. Windows has no such call for a
// directory and does not need one here.
func SyncDir(string) error { return nil }
