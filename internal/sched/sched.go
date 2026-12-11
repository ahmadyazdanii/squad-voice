// Package sched keeps SquadVoice's threads running on time while a game is
// hogging the CPU. While the user is in a room the process runs at
// ABOVE_NORMAL priority and is opted out of Windows power throttling (the
// "efficiency mode" that parks background-looking processes on slow cores);
// leaving the room puts both back as they were.
//
// Both are best effort: a failure is ignored, because voice still works
// without them.
package sched

import "sync"

// Boost raises the scheduling of the process (see the package comment). It
// is safe to call repeatedly and from any goroutine.
func Boost() {
	mu.Lock()
	defer mu.Unlock()
	if boosted {
		return
	}
	boosted = true
	boost()
}

// Restore undoes Boost. It does nothing if Boost was not called.
func Restore() {
	mu.Lock()
	defer mu.Unlock()
	if !boosted {
		return
	}
	boosted = false
	restore()
}

// Boosted reports whether Boost is in effect.
func Boosted() bool {
	mu.Lock()
	defer mu.Unlock()
	return boosted
}

var (
	mu      sync.Mutex
	boosted bool
)
