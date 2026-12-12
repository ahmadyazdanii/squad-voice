//go:build !race

package client_test

import "time"

// raceEnabled reports whether the tests run under the race detector (see
// race_test.go).
const raceEnabled = false

// raceFactor is how much slow stretches a deadline (1 without the race detector).
const raceFactor = 1

// slow returns the deadline d unchanged: without the race detector no
// stretching is needed (see race_test.go).
func slow(d time.Duration) time.Duration { return d * raceFactor }
