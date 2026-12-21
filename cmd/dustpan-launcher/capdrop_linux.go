package main

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// dropCapabilities empties the permitted, effective, inheritable and ambient
// sets of every thread of the runtime. The sets belong to a thread, and a step
// forks from the thread that runs its goroutine, so a drop on one thread is
// not enough. Threads that the runtime makes later inherit the empty sets.
//
// It leaves the bounding set: a change of it needs CAP_SETPCAP, and with an
// empty permitted set and no_new_privs, execve gives no capability.
//
// AllThreadsSyscall fails with ENOTSUP in a binary with cgo. The launcher then
// stops.
func dropCapabilities() error {
	if _, _, errno := syscall.AllThreadsSyscall6(
		unix.SYS_PRCTL, unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0, 0,
	); errno != 0 {
		return fmt.Errorf("clear the ambient set on each thread: %w", errno)
	}

	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3, Pid: 0}

	// Version 3 of the call takes two elements for the 64 bits of each set.
	var empty [2]unix.CapUserData

	if _, _, errno := syscall.AllThreadsSyscall(
		unix.SYS_CAPSET,
		uintptr(unsafe.Pointer(&header)),   //nolint:gosec // capset takes the address of its header.
		uintptr(unsafe.Pointer(&empty[0])), //nolint:gosec // capset takes the address of its data.
		0,
	); errno != 0 {
		return fmt.Errorf("empty the capability sets on each thread: %w", errno)
	}

	return nil
}
