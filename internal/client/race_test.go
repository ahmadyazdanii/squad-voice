//go:build race

package client_test

import "time"

// raceEnabled reports whether the tests run under the race detector, which
// slows the code down by roughly 5 to 10 times (more on a runner with few
// cores while tests run in parallel).
const raceEnabled = true

// raceFactor is how much slow stretches a deadline under the race detector.
const raceFactor = 5

// slow stretches the deadline d ("wait at most d") for the race detector. Use
// it for timeouts and polling limits only, never for a duration whose exact
// value a test asserts.
func slow(d time.Duration) time.Duration { return d * raceFactor }
