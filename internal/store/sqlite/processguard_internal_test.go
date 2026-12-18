//go:build unix

package sqlite

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// guardReleaseCase names one case of TestReleaseUnlocksTheGuardFile.
type guardReleaseCase struct {
	name      string
	duplicate bool
}

// TestReleaseUnlocksTheGuardFile proves that release unlocks the guard file
// before it closes it: a copy of the descriptor, which a forked child holds
// before its exec, does not keep the lock, so acquireGuard of the same
// database path succeeds after the release.
func TestReleaseUnlocksTheGuardFile(t *testing.T) {
	t.Parallel()

	cases := []guardReleaseCase{
		{name: "no copy", duplicate: false},
		{name: "descriptor copy", duplicate: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkReleaseUnlocks(t, tc)
		})
	}
}

// checkReleaseUnlocks releases a guard of a fresh database path, with a copy
// of the descriptor when the case asks for it, and fails unless the release
// closed the file and a new guard of the path follows.
func checkReleaseUnlocks(t *testing.T, tc guardReleaseCase) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "dustpan.db")

	guard, err := acquireGuard(path)
	if err != nil {
		t.Fatalf("acquire guard: %v", err)
	}

	if tc.duplicate {
		fd, dupErr := syscall.Dup(int(guard.file.Fd()))
		if dupErr != nil {
			t.Fatalf("dup guard descriptor: %v", dupErr)
		}

		t.Cleanup(func() {
			if closeErr := syscall.Close(fd); closeErr != nil {
				t.Errorf("close descriptor copy: %v", closeErr)
			}
		})
	}

	file := guard.file

	if err = guard.release(); err != nil {
		t.Fatalf("release guard: %v", err)
	}

	// The release must close the file too, not only unlock it: a second
	// close reports that the file is already closed.
	if closeErr := file.Close(); !errors.Is(closeErr, os.ErrClosed) {
		t.Fatalf("close after release = %v, want os.ErrClosed", closeErr)
	}

	second, err := acquireGuard(path)
	if err != nil {
		t.Fatalf("acquire guard after release: %v", err)
	}

	t.Cleanup(func() {
		if releaseErr := second.release(); releaseErr != nil {
			t.Errorf("release second guard: %v", releaseErr)
		}
	})
}

// TestLockRefusesARemovedGuardFile proves that a lock of a guard file that
// the cleanup removed after the open does not count. The cleanup of a scratch
// database removes a free guard file; a store that opened the file before the
// remove locks a file that no path names, and a later store makes a new file
// at the path. Both would hold a guard of one path. The test opens the file,
// removes or replaces its name, and sends the open file to the lock step.
func TestLockRefusesARemovedGuardFile(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		// after runs after the remove of the guard file name.
		after func(t *testing.T, root *os.Root, name string)
	}{
		{name: "removed", after: func(*testing.T, *os.Root, string) {}},
		{name: "replaced", after: func(t *testing.T, root *os.Root, name string) {
			t.Helper()

			closeForTest(t, openForTest(t, root, name))
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkLockRefusesRemovedGuard(t, tc.after)
		})
	}
}

// checkLockRefusesRemovedGuard opens a guard file twice, removes its name,
// runs after, and fails unless the lock step through the first open refuses
// with errGuardReplaced and leaves the file unlocked for the second open.
func checkLockRefusesRemovedGuard(t *testing.T, after func(t *testing.T, root *os.Root, name string)) {
	t.Helper()

	const name = "dustpan.db" + guardSuffix

	dir := t.TempDir()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}

	t.Cleanup(func() { closeForTest(t, root) })

	file := openForTest(t, root, name)
	// A second open of the same file. A flock belongs to the open file, so a
	// lock through it conflicts with a lock that the first open keeps.
	other := openForTest(t, root, name)

	if err := root.Remove(name); err != nil {
		t.Fatalf("remove guard file: %v", err)
	}

	after(t, root, name)

	if err := lockOpened(file, filepath.Join(dir, name)); !errors.Is(err, errGuardReplaced) {
		t.Fatalf("lock of a removed guard file = %v, want errGuardReplaced", err)
	}

	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("lock through the other open after the refusal: %v", err)
	}
}

// openForTest opens name in root for read and write, makes it when it is
// missing, and closes it when the test ends.
func openForTest(t *testing.T, root *os.Root, name string) *os.File {
	t.Helper()

	file, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE, guardFileMode)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}

	t.Cleanup(func() { closeForTest(t, file) })

	return file
}

// closeForTest closes c and reports an error other than an earlier close.
func closeForTest(t *testing.T, c interface{ Close() error }) {
	t.Helper()

	if err := c.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		t.Errorf("close: %v", err)
	}
}

// TestLockFileTakesTheGuardAtThePath proves that lockFile locks the file that
// the path names, and that a second lockFile of the path reports errLocked.
func TestLockFileTakesTheGuardAtThePath(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "dustpan.db"+guardSuffix)

	file, err := lockFile(path)
	if err != nil {
		t.Fatalf("lock guard file: %v", err)
	}

	t.Cleanup(func() { closeForTest(t, file) })

	if err = sameGuardFile(file, path); err != nil {
		t.Fatalf("locked file is not the file at the path: %v", err)
	}

	second, err := lockFile(path)
	if second != nil {
		closeForTest(t, second)
	}

	if !errors.Is(err, errLocked) {
		t.Fatalf("second lock = %v, want errLocked", err)
	}
}
