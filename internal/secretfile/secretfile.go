// Package secretfile reads a small file that holds one secret. It refuses a
// file that other users of the host can read, a file that is not a regular
// file, a link that leaves the directory of the file, and a large file.
package secretfile

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// MaxBytes is the largest file that Read reads.
const MaxBytes = 64 << 10

// sharedBits are the permission bits that a secret file must not have: each
// access of the group and of others.
const sharedBits = 0o077

// Errors of Read.
var (
	// ErrPermissions reports a file that the group or others can access.
	ErrPermissions = errors.New("secret file allows group or other access")
	// ErrNotRegular reports a file that is not a regular file.
	ErrNotRegular = errors.New("secret file is not a regular file")
	// ErrTooLarge reports a file over MaxBytes.
	ErrTooLarge = errors.New("secret file is too large")
)

// Read reads the secret file path. The name of the setting that gives the
// path starts each error. Read opens the directory of the file as a root and
// opens the file inside it, so a link in the name cannot leave that directory.
// It checks the mode of the opened file, not of the name, so the file cannot
// change between the check and the read. It refuses a file that is not a
// regular file (also a named pipe, without a wait for a writer), a file that
// the group or others can access, and a file over MaxBytes. No error holds
// text of the file.
func Read(path, setting string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("%s: open the directory of the file: %w", setting, cause(err))
	}

	// O_NONBLOCK: the open of a named pipe returns at once, and the mode
	// check below refuses it. It changes nothing for a regular file.
	f, err := root.OpenFile(filepath.Base(path), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("%s: open file: %w", setting, cause(err)), root.Close())
	}

	raw, err := readOpen(f, path, setting)
	closeErr := errors.Join(f.Close(), root.Close())

	if err != nil {
		return nil, errors.Join(err, closeErr)
	}

	if closeErr != nil {
		return nil, fmt.Errorf("%s: close file: %w", setting, closeErr)
	}

	return raw, nil
}

// readOpen reads the opened secret file f for Read.
func readOpen(f *os.File, path, setting string) ([]byte, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%s: stat file: %w", setting, err)
	}

	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w %q", setting, ErrNotRegular, path)
	}

	if perm := info.Mode().Perm(); perm&sharedBits != 0 {
		return nil, fmt.Errorf("%s: %w %q (mode %04o): run chmod 600 on the file", setting, ErrPermissions, path, perm)
	}

	raw, err := readLimited(f)
	if err != nil {
		return nil, fmt.Errorf("%s: read file: %w", setting, err)
	}

	// Defense in depth: the limit reader stops the read; this check stays so
	// that a file over the limit is refused and never cut to a shorter
	// secret.
	if len(raw) > MaxBytes {
		return nil, fmt.Errorf("%s: %w: %q holds more than %d bytes", setting, ErrTooLarge, path, MaxBytes)
	}

	return raw, nil
}

// readLimited reads at most one byte over MaxBytes from r, so that a file of any
// length uses a limited part of the memory.
func readLimited(r io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, MaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}

	return raw, nil
}

// TrimLineEnd returns text without one line ending at its end (the editor
// case): LF or CR LF. A lone final CR is not a line ending, so it stays, and a
// check for control characters then refuses it. Each other character stays,
// spaces included.
func TrimLineEnd(text string) string {
	if s, ok := strings.CutSuffix(text, "\n"); ok {
		return strings.TrimSuffix(s, "\r")
	}

	return text
}

// cause returns the cause of a path error. The path error holds only the last
// element of the path.
func cause(err error) error {
	if pathErr, ok := errors.AsType[*os.PathError](err); ok {
		return pathErr.Err
	}

	return err
}
