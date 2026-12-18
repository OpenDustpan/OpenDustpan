//go:build unix

package sqlite

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// errLocked reports that another open file holds the lock.
var errLocked = errors.New("file is locked")

// guardFileMode lets only the owner read and write the guard file.
const guardFileMode = 0o600

// lockAttempts bounds the opens of one lockFile call. The cleanup of a
// scratch database removes a free guard file, so an open can find the file
// that it locked gone from the path. lockFile then opens the path again.
const lockAttempts = 8

// lockFile opens path and takes an exclusive flock on it without waiting.
// A flock belongs to the open file, so two opens in one process conflict
// as well as two processes. It returns the file only when the path still
// names the file that it locked: see lockOpened.
func lockFile(path string) (*os.File, error) {
	path = filepath.Clean(path)

	for range lockAttempts {
		file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, guardFileMode)
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", path, err)
		}

		err = lockOpened(file, path)
		if err == nil {
			return file, nil
		}

		if closeErr := file.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close %s: %w", path, closeErr))
		}

		if !errors.Is(err, errGuardReplaced) {
			return nil, err
		}
	}

	return nil, fmt.Errorf("lock %s: %w", path, errLocked)
}

// errGuardReplaced reports a locked guard file that is no longer the file at
// its path.
var errGuardReplaced = errors.New("guard file was removed or replaced")

// lockOpened takes the exclusive flock on file, which lockFile opened at
// path, and then checks that path still names file. The cleanup of a scratch
// database takes the lock, removes the guard file and releases the lock. A
// store that opened the file before the remove can take the lock after the
// release, on a file that no path names, while a third store makes a new
// file at path and locks it too. The check refuses that lock with
// errGuardReplaced and releases it, so two stores never hold a guard of one
// path.
func lockOpened(file *os.File, path string) error {
	conn, err := file.SyscallConn()
	if err != nil {
		return fmt.Errorf("lock %s: %w", path, err)
	}

	var lockErr error

	controlErr := conn.Control(func(fd uintptr) {
		lockErr = syscall.Flock(int(fd), syscall.LOCK_EX|syscall.LOCK_NB)
	})
	if controlErr != nil {
		return fmt.Errorf("lock %s: %w", path, controlErr)
	}

	if lockErr != nil {
		if errors.Is(lockErr, syscall.EWOULDBLOCK) {
			return errLocked
		}

		return fmt.Errorf("lock %s: %w", path, lockErr)
	}

	if err := sameGuardFile(file, path); err != nil {
		return errors.Join(err, unlockFile(file))
	}

	return nil
}

// sameGuardFile returns errGuardReplaced unless path names file. It reads
// path without following a link.
func sameGuardFile(file *os.File, path string) error {
	held, err := file.Stat()
	if err != nil {
		return fmt.Errorf("lock %s: read the locked file: %w", path, err)
	}

	named, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("lock %s: %w", path, errGuardReplaced)
	}

	if err != nil {
		return fmt.Errorf("lock %s: read the guard file: %w", path, err)
	}

	if !os.SameFile(held, named) {
		return fmt.Errorf("lock %s: %w", path, errGuardReplaced)
	}

	return nil
}

// unlockFile releases the lock that lockFile took. LOCK_UN releases the lock
// of the open file description for every copy of the descriptor, so a copy
// that a forked child holds before exec does not keep it.
func unlockFile(file *os.File) error {
	conn, err := file.SyscallConn()
	if err != nil {
		return fmt.Errorf("unlock %s: %w", file.Name(), err)
	}

	var unlockErr error

	controlErr := conn.Control(func(fd uintptr) {
		unlockErr = syscall.Flock(int(fd), syscall.LOCK_UN)
	})
	if controlErr != nil {
		return fmt.Errorf("unlock %s: %w", file.Name(), controlErr)
	}

	if unlockErr != nil {
		return fmt.Errorf("unlock %s: %w", file.Name(), unlockErr)
	}

	return nil
}
