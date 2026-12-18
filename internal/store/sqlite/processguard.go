package sqlite

import (
	"errors"
	"fmt"
	"os"
)

// guardSuffix names the guard file next to the database file. SQLite names
// its own sidecar files the same way: "-wal", "-shm".
const guardSuffix = "-lock"

// processGuard holds the guard file of one open store. The operating system
// releases the lock when the file closes or the process ends, so a crash
// leaves no stale lock. The release unlocks the file before it closes it, so
// a copy of the descriptor in a child process that has not yet run exec does
// not keep the lock.
type processGuard struct {
	file *os.File
}

// acquireGuard takes the lock on the guard file of the database at abs. It
// returns ErrInUse when another store holds the lock, in this process or in
// another one.
func acquireGuard(abs string) (*processGuard, error) {
	path := abs + guardSuffix

	file, err := lockFile(path)
	if err != nil {
		if errors.Is(err, errLocked) {
			return nil, fmt.Errorf("%w: %s: stop the other server that uses this database file", ErrInUse, abs)
		}

		return nil, fmt.Errorf("lock database file %s: %w", abs, err)
	}

	return &processGuard{file: file}, nil
}

// release unlocks the guard file and closes it. The unlock runs first, so a
// copy of the descriptor in a child process that has not yet run exec does
// not keep the lock. The file stays on disk, so a later store locks the same
// file.
func (g *processGuard) release() error {
	if g == nil || g.file == nil {
		return nil
	}

	file := g.file
	g.file = nil

	unlockErr := unlockFile(file)
	closeErr := file.Close()

	if unlockErr != nil {
		unlockErr = fmt.Errorf("release database lock: %w", unlockErr)
	}

	if closeErr != nil {
		closeErr = fmt.Errorf("release database lock: %w", closeErr)
	}

	return errors.Join(unlockErr, closeErr)
}

// removeFreeGuard removes the guard file of the scratch database at path,
// when it exists, is a regular file and no store holds its lock. A staging
// area or a snapshot that a store opened leaves its guard file behind, and
// each restore would add one more. A guard file that a store holds stays: a
// store still uses that path. The lock is taken before the remove and
// released after it, so no store can take the lock between the check and the
// remove.
func removeFreeGuard(path string) error {
	name := path + guardSuffix

	info, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read guard file: %w", err)
	}

	// Defense in depth: only the store makes these files, and it makes
	// regular files. This check stays so that a link or a directory planted
	// at the name is never opened or removed.
	if !info.Mode().IsRegular() {
		return fmt.Errorf("guard file %q is not a regular file: %w", name, ErrInUse)
	}

	guard, err := acquireGuard(path)
	if errors.Is(err, ErrInUse) {
		return nil
	}

	if err != nil {
		return err
	}

	removeErr := os.Remove(name)
	if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		removeErr = fmt.Errorf("remove guard file: %w", removeErr)
	} else {
		removeErr = nil
	}

	return errors.Join(removeErr, guard.release())
}
