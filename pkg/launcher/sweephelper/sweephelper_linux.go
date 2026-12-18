//go:build linux

package sweephelper

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"

	"opendustpan.org/opendustpan/pkg/launcher/procwalk"
)

// The constants of the calls that the syscall package does not define. They
// are the same on amd64 and arm64.
const (
	prSetDumpable      = 4
	prSetNoNewPrivs    = 38
	sysPidfdOpen       = 434
	sysPidfdSendSignal = 424
)

// Real returns the calls of the Linux kernel. It reads only /proc, through an
// *os.Root.
func Real() (System, error) {
	root, err := os.OpenRoot("/proc")
	if err != nil {
		return System{}, fmt.Errorf("open /proc: %w", err)
	}

	return System{
		SetNoNewPrivs:  func() error { return prctl(prSetNoNewPrivs, 1, "no_new_privs") },
		SetNotDumpable: func() error { return prctl(prSetDumpable, 0, "dumpable") },
		Getpid:         os.Getpid,
		Getppid:        os.Getppid,
		Getsid: func() (int, error) {
			sid, _, errno := syscall.RawSyscall(syscall.SYS_GETSID, 0, 0, 0)
			if errno != 0 {
				return 0, fmt.Errorf("getsid: %w", errno)
			}

			return int(sid), nil
		},
		KillAll: func() error {
			if err := syscall.Kill(-1, syscall.SIGKILL); err != nil {
				return fmt.Errorf("kill -1: %w", err)
			}

			return nil
		},
		ReadFile: func(name string) ([]byte, error) {
			data, err := fs.ReadFile(root.FS(), name)
			if err != nil {
				return nil, fmt.Errorf("read /proc/%s: %w", name, err)
			}

			return data, nil
		},
		ReadDir: func(name string) ([]string, error) {
			entries, err := fs.ReadDir(root.FS(), name)
			if err != nil {
				return nil, fmt.Errorf("read /proc/%s: %w", name, err)
			}

			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
			}

			return names, nil
		},
		PidfdOpen: pidfdOpen,
	}, nil
}

func prctl(option, arg uintptr, what string) error {
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, option, arg, 0); errno != 0 {
		return fmt.Errorf("set %s: %w", what, errno)
	}

	return nil
}

func pidfdOpen(pid int) (procwalk.Pidfd, error) {
	fd, _, errno := syscall.Syscall(sysPidfdOpen, uintptr(pid), 0, 0)
	if errno != 0 {
		return procwalk.Pidfd{Signal: nil, Close: nil}, fmt.Errorf("pidfd_open %d: %w", pid, errno)
	}

	return procwalk.Pidfd{
		Signal: func(sig syscall.Signal) error {
			_, _, serr := syscall.Syscall6(sysPidfdSendSignal, fd, uintptr(sig), 0, 0, 0, 0)
			if serr != 0 {
				return fmt.Errorf("pidfd_send_signal: %w", serr)
			}

			return nil
		},
		Close: func() error { return syscall.Close(int(fd)) },
	}, nil
}
