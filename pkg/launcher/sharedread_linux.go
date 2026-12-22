package launcher

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// openShared opens name in root with O_NOFOLLOW and O_NONBLOCK on the last
// element: it opens the parent directory through root, then the file with
// openat on that directory. A FIFO cannot block the open.
//
// Defense in depth: ReadShared refuses a symbolic link with an Lstat first.
// This refusal stays so that a link that user code puts in place after the
// Lstat is refused too. It does not rely on the Lstat.
func openShared(root *os.Root, name string) (*os.File, error) {
	dir, err := root.Open(filepath.Dir(name))
	if err != nil {
		return nil, refuseShared(SharedMissing, name)
	}

	fd, err := syscall.Openat(int(dir.Fd()), filepath.Base(name),
		syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	closeErr := dir.Close()

	switch {
	case errors.Is(err, syscall.ELOOP):
		return nil, refuseShared(SharedSymlink, name)
	case err != nil:
		return nil, refuseShared(SharedMissing, name)
	}

	f := os.NewFile(uintptr(fd), name)
	if closeErr != nil {
		return nil, errors.Join(refuseShared(SharedMissing, name), f.Close())
	}

	return f, nil
}
