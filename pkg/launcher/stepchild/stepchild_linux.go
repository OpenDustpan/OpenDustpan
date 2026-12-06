//go:build linux

package stepchild

import (
	"fmt"
	"syscall"
)

// Process-wide constants of prctl(2).
const (
	prSetDumpable   = 4
	prSetNoNewPrivs = 38
)

// Real returns the calls of the Linux kernel. Harden sets no_new_privs and not
// dumpable before any other call.
func Real() System {
	return System{Harden: harden, Umask: syscall.Umask, Kill: syscall.Kill, Euid: syscall.Geteuid}
}

func harden() error {
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0); errno != 0 {
		return fmt.Errorf("set no_new_privs: %w", errno)
	}

	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetDumpable, 0, 0); errno != 0 {
		return fmt.Errorf("set not dumpable: %w", errno)
	}

	return nil
}
