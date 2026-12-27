//go:build linux

package stepchild

import (
	"fmt"
	"os"
	"strconv"
	"syscall"
)

// oPath is O_PATH of open(2): the std syscall package has no name for it.
const oPath = 0o10000000

// Process-wide constants of prctl(2).
const (
	prSetDumpable   = 4
	prSetNoNewPrivs = 38
)

// Real returns the calls of the Linux kernel. Harden sets no_new_privs and not
// dumpable before any other call.
func Real() System {
	return System{Harden: harden, Umask: syscall.Umask, Kill: syscall.Kill, Euid: syscall.Geteuid, File: os.NewFile}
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

// openParent opens dir for the resolution of a path only. O_PATH needs no read
// permission, so the child can use a directory with mode 1733 that gives write
// and search to the step user and no read: the step root. It returns a path
// that names the descriptor and a function that closes it. The descriptor
// holds the directory, so a swap of dir after the open changes nothing.
func openParent(dir string) (string, func() error, error) {
	fd, err := syscall.Open(dir, oPath|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", nil, fmt.Errorf("open the directory: %w", err)
	}

	closeFn := func() error {
		if cerr := syscall.Close(fd); cerr != nil {
			return fmt.Errorf("close the directory: %w", cerr)
		}

		return nil
	}

	return "/proc/self/fd/" + strconv.Itoa(fd), closeFn, nil
}

// devIno returns the device and the inode of a node.
func devIno(st *syscall.Stat_t) [2]uint64 { return [2]uint64{st.Dev, st.Ino} }
