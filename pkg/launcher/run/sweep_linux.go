//go:build linux

package run

import (
	"errors"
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
	if err := syscall.Kill(pid, sig); err != nil {
		return fmt.Errorf("kill %d: %w", pid, err)
	}

	return nil
}

func (l *linuxSys) reap(pid int) error {
	var status syscall.WaitStatus

	got, err := syscall.Wait4(pid, &status, syscall.WNOHANG, nil)
	if err != nil {
		return fmt.Errorf("wait4 %d: %w", pid, err)
	}

	// WNOHANG gives 0 for a process that the wait call does not collect yet,
	// for example one that the kernel just gave to the launcher.
	if got != pid {
		return errNotReaped
	}

	return nil
}

// waitEnd waits on a pidfd until process pid ends. A pidfd is readable when
// its process ends, and the wait does not reap the process. The wait is a
// blocking epoll_wait on its own descriptor: the runtime poller of the os
// package missed the event of a process that ended at once.
func (l *linuxSys) waitEnd(pid int) error {
	fd, _, errno := syscall.Syscall(sysPidfdOpen, uintptr(pid), 0, 0)
	if errno != 0 {
		return fmt.Errorf("open a handle of process %d: %w", pid, errno)
	}

	pidfd := int(fd)

	ep, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		return errors.Join(fmt.Errorf("make the wait of process %d: %w", pid, err), syscall.Close(pidfd))
	}

	// The event carries no data: the wait has one descriptor only.
	ev := syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: 0, Pad: 0}

	err = syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, pidfd, &ev)
	if err == nil {
		err = epollWaitOne(ep)
	}

	if err != nil {
		err = fmt.Errorf("wait for process %d: %w", pid, err)
	}

	return errors.Join(err, syscall.Close(ep), syscall.Close(pidfd))
}

// epollWaitOne blocks until the epoll descriptor ep reports one event. A
// signal that interrupts the call does not end the wait.
func epollWaitOne(ep int) error {
	events := make([]syscall.EpollEvent, 1)

	for {
		n, err := syscall.EpollWait(ep, events, -1)
		switch {
		case errors.Is(err, syscall.EINTR):
			continue
		case err != nil:
			return fmt.Errorf("epoll_wait: %w", err)
		case n > 0:
			return nil
		default:
			// No event and no error: wait again.
		}
	}
}

func (l *linuxSys) setChildSubreaper() error {
	_, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0)
	if errno != 0 {
		return fmt.Errorf("prctl PR_SET_CHILD_SUBREAPER: %w", errno)
	}

	return nil
}

func (l *linuxSys) pidfdOpen(pid int) (procwalk.Pidfd, error) {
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

// defaultSweepSys returns the system calls of this platform.
func defaultSweepSys() (*linuxSys, error) {
	return newLinuxSys()
}
