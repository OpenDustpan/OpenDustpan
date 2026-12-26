//go:build !linux

package run

import "time"

// processStart is the zero of bootClock.
var processStart = time.Now()

// bootClock returns the time since the start of the launcher on the monotonic
// clock of Go.
func bootClock() (time.Duration, error) {
	return time.Since(processStart), nil
}
