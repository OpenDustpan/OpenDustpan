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
