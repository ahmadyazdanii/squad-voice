package engine

import (
	"runtime"
	"runtime/debug"
)

// Runtime limits chosen to keep the process light next to a game.
const (
	gcPercent   = 200
	memoryLimit = 256 << 20
	maxProcs    = 4
)

// TuneRuntime lowers the GC frequency (trading a little memory for less CPU),
// sets a soft memory limit, and caps GOMAXPROCS. It does not touch the process
// priority.
func TuneRuntime() {
	debug.SetGCPercent(gcPercent)
	debug.SetMemoryLimit(memoryLimit)
	if runtime.GOMAXPROCS(0) > maxProcs {
		runtime.GOMAXPROCS(maxProcs)
	}
}
