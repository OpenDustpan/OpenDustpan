package run

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// bootClock returns the time since the start of the machine. It also counts the
// time that the machine was suspended, which the monotonic clock of Go does not:
// the server gives a claim away also while the machine sleeps.
func bootClock() (time.Duration, error) {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &ts); err != nil {
		return 0, fmt.Errorf("read the clock of the machine: %w", err)
	}

	return time.Duration(ts.Nano()), nil
}
