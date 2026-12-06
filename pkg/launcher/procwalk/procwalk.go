// Package procwalk signals a process of the launcher's PID namespace by its
// process handle, after it checked that the process is the one that the scan
// of /proc listed.
//
// A process ID can be used again after its process ends. A signal that goes
// to a number can then reach a process that is not the target. This package
// opens a pidfd, reads the start time of the process again, and signals only
// through the descriptor. The descriptor names one process for its whole
// life, so a reused number gets no signal.
//
// This package never calls kill(2). Mode pid1 in pkg/launcher/run does: its
// pid1Sweeper calls kill(-1) itself, behind two checks of its process ID. That
// call does not go through this package.
package procwalk

import (
	"errors"
	"fmt"
	"io/fs"
	"syscall"
)

var (
	// ErrBadPID is returned for a process ID that no process has: 0 or a
	// negative number. A signal to 0 or to a negative number reaches a group
	// or every process, never one process.
	ErrBadPID = errors.New("procwalk: the process ID is not above 0")
	// ErrGone is returned when the process ended before the signal. The caller
	// treats it as success: the next scan proves the result.
	ErrGone = errors.New("procwalk: the process is gone")
	// ErrIdentity is returned when the start time of the process is not the
	// start time of the scan. The number names another process now.
	ErrIdentity = errors.New("procwalk: the start time of the process changed")
)

// Pidfd is an open handle of one process. It is a struct of functions, so
// that a fake needs no interface type.
type Pidfd struct {
	// Signal sends sig to the process of the handle. It returns ESRCH when
	// the process ended.
	Signal func(sig syscall.Signal) error
	// Close releases the handle.
	Close func() error
}

// Sys holds the system calls of the walk. The tests give a fake.
type Sys interface {
	// StartTime returns the start time of process pid from /proc/<pid>/stat.
	// It wraps fs.ErrNotExist or syscall.ESRCH when the process is gone.
	StartTime(pid int) (uint64, error)
	// Open returns a handle of process pid (pidfd_open). It wraps
	// syscall.ESRCH when the process is gone.
	Open(pid int) (Pidfd, error)
}

// Walker is the only code that signals a process of a sweep. It never calls
// kill(2).
type Walker struct {
	sys Sys
}

// New returns a Walker that uses sys.
func New(sys Sys) *Walker {
	return &Walker{sys: sys}
}

// Kill sends SIGKILL to process pid, which the scan read with start time
// start. It sends no signal when the process is gone or when its start time
// is not start.
func (w *Walker) Kill(pid int, start uint64) error {
	// Defense in depth: the scan accepts only a decimal name above 0; this
	// check stays so that a new caller cannot make a signal to a group or to
	// every process.
	if pid <= 0 {
		return fmt.Errorf("%w: %d", ErrBadPID, pid)
	}

	fd, err := w.sys.Open(pid)
	if err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return ErrGone
		}

		return fmt.Errorf("open a handle of process %d: %w", pid, err)
	}

	err = w.signalChecked(fd, pid, start)

	if closeErr := fd.Close(); closeErr != nil {
		err = errors.Join(err, fmt.Errorf("close the handle of process %d: %w", pid, closeErr))
	}

	return err
}

// signalChecked signals the process of fd when its start time is start.
func (w *Walker) signalChecked(fd Pidfd, pid int, start uint64) error {
	// The handle names one process. The second read of the start time proves
	// that this process is the one of the scan.
	now, err := w.sys.StartTime(pid)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return ErrGone
		}

		return fmt.Errorf("read the start time of process %d: %w", pid, err)
	}

	if now != start {
		return ErrIdentity
	}

	if err := fd.Signal(syscall.SIGKILL); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return ErrGone
		}

		return fmt.Errorf("signal process %d: %w", pid, err)
	}

	return nil
}
