//go:build linux

package run

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"
)

// The constants of waitid(2) and of the siginfo_t of Linux on 64-bit systems.
const (
	// pPidfd is P_PIDFD: the id is a pidfd.
	pPidfd = 3
	// wExited and wNoWait wait for an end and leave the zombie.
	wExited = 0x4
	wNoWait = 0x01000000
	// siginfoBytes is the size of siginfo_t.
	siginfoBytes = 128
	// The offsets of si_code and si_status in siginfo_t.
	siCodeOffset   = 8
	siStatusOffset = 24
	// The values of si_code for a child.
	cldExited = 1
)

// newHelperProc makes the handle of a started helper. Wait uses a pidfd and
// waitid with WNOWAIT, so the helper stays a zombie child.
func newHelperProc(pid int, start uint64, cmd *exec.Cmd) *helperProc {
	return &helperProc{
		PID: pid, Start: start,
		Wait: func() (helperExit, error) { return waitNoReap(pid) },
		Done: func() error {
			// The launcher reaps the helper with wait4. The Process of the
			// exec.Cmd only holds a handle, so release it.
			if cmd.Process == nil {
				return nil
			}

			if err := cmd.Process.Release(); err != nil {
				return fmt.Errorf("release the handle of the sweep helper: %w", err)
			}

			return nil
		},
	}
}

// waitNoReap waits for the end of process pid and returns how it ended,
// without reaping it. It uses a pidfd, so a reused process ID cannot be
// waited for.
func waitNoReap(pid int) (helperExit, error) {
	fd, _, errno := syscall.Syscall(sysPidfdOpen, uintptr(pid), 0, 0)
	if errno != 0 {
		return helperExit{}, fmt.Errorf("open a handle of process %d: %w", pid, errno)
	}

	exit, err := waitidPidfd(pid, fd)
	if cerr := syscall.Close(int(fd)); cerr != nil {
		err = errors.Join(err, fmt.Errorf("close the handle of process %d: %w", pid, cerr))
	}

	return exit, err
}

// waitidPidfd waits on the pidfd fd of process pid, without a reap.
func waitidPidfd(pid int, fd uintptr) (helperExit, error) {
	var errno syscall.Errno

	var info [siginfoBytes]byte

	for {
		_, _, errno = syscall.Syscall6(
			syscall.SYS_WAITID,
			pPidfd,
			fd,
			uintptr(unsafe.Pointer(&info[0])), // #nosec G103 // Buffer holds a full siginfo_t.
			wExited|wNoWait,
			0,
			0,
		)
		if errno == 0 {
			break
		}

		if !errors.Is(errno, syscall.EINTR) {
			return helperExit{}, fmt.Errorf("waitid %d: %w", pid, errno)
		}
	}

	code := binary.NativeEndian.Uint32(info[siCodeOffset:])
	status := binary.NativeEndian.Uint32(info[siStatusOffset:])

	if code == cldExited {
		return helperExit{Code: int(status), Signal: 0}, nil
	}

	return helperExit{Code: 0, Signal: syscall.Signal(status)}, nil
}
