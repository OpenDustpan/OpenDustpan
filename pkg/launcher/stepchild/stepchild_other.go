//go:build !linux

package stepchild

import (
	"errors"
	"syscall"
)

// errUnsupported reports a platform that runs no steps.
var errUnsupported = errors.New("the step child runs on Linux only")

// Real returns calls that refuse: the launcher runs steps on Linux only.
func Real() System {
	return System{
		Harden: func() error { return errUnsupported },
		Umask:  func(int) int { return 0 },
		Kill:   func(int, syscall.Signal) error { return errUnsupported },
		Euid:   func() int { return -1 },
	}
}

// openParent returns dir itself: the step child runs steps with a step user on
// Linux only, and this path of a build for another system only lets the tests
// of the argument list run.
func openParent(dir string) (string, func() error, error) {
	return dir, func() error { return nil }, nil
}

// devIno returns the device and the inode of a node.
func devIno(st *syscall.Stat_t) [2]uint64 {
	return [2]uint64{uint64(st.Dev), uint64(st.Ino)} //nolint:gosec // G115: a bit pattern.
}
