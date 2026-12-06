//go:build linux

package run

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
	// prSetChildSubreaper is PR_SET_CHILD_SUBREAPER of prctl(2).
	prSetChildSubreaper = 36
	// sysPidfdOpen is pidfd_open(2).
	sysPidfdOpen = 434
	// sysPidfdSendSignal is pidfd_send_signal(2).
	sysPidfdSendSignal = 424
)

// linuxSys is the procSys of the Linux kernel.
type linuxSys struct {
	root *os.Root
}

// newLinuxSys opens /proc and returns the system calls of the sweep.
func newLinuxSys() (*linuxSys, error) {
	root, err := os.OpenRoot("/proc")
	if err != nil {
		return nil, fmt.Errorf("open /proc: %w", err)
	}

	return &linuxSys{root: root}, nil
}

func (l *linuxSys) getpid() int { return os.Getpid() }

func (l *linuxSys) kill(pid int, sig syscall.Signal) error {
	return syscall.Kill(pid, sig)
}

func (l *linuxSys) reap(pid int) error {
	var status syscall.WaitStatus

	_, err := syscall.Wait4(pid, &status, syscall.WNOHANG, nil)
	if err != nil {
		return fmt.Errorf("wait4 %d: %w", pid, err)
	}

	return nil
}

func (l *linuxSys) setChildSubreaper() error {
	_, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0)
	if errno != 0 {
		return errno
	}

	return nil
}

func (l *linuxSys) pidfdOpen(pid int) (procwalk.Pidfd, error) {
	fd, _, errno := syscall.Syscall(sysPidfdOpen, uintptr(pid), 0, 0)
	if errno != 0 {
		return procwalk.Pidfd{Signal: nil, Close: nil}, errno
	}

	return procwalk.Pidfd{
		Signal: func(sig syscall.Signal) error {
			_, _, serr := syscall.Syscall6(sysPidfdSendSignal, fd, uintptr(sig), 0, 0, 0, 0)
			if serr != 0 {
				return serr
			}

			return nil
		},
		Close: func() error { return syscall.Close(int(fd)) },
	}, nil
}

func (l *linuxSys) proc() procFiles {
	return procFiles{ReadFile: l.readFile, ReadDir: l.readDir, Readlink: l.readlink}
}

func (l *linuxSys) readFile(name string) ([]byte, error) {
	data, err := fs.ReadFile(l.root.FS(), name)
	if err != nil {
		return nil, fmt.Errorf("read /proc/%s: %w", name, err)
	}

	return data, nil
}

func (l *linuxSys) readDir(name string) ([]string, error) {
	entries, err := fs.ReadDir(l.root.FS(), name)
	if err != nil {
		return nil, fmt.Errorf("read /proc/%s: %w", name, err)
	}

	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}

	return names, nil
}

func (l *linuxSys) readlink(name string) (string, error) {
	target, err := l.root.Readlink(name)
	if err != nil {
		return "", fmt.Errorf("read the link /proc/%s: %w", name, err)
	}

	return target, nil
}
