//go:build unix

package sqlite

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// snapshotRemovers are the two cleanups of a staged file or a snapshot. Each
// case of the guard file runs through both.
func snapshotRemovers() map[string]func(path string) error {
	return map[string]func(path string) error{
		"removeSnapshot": func(path string) error {
			removeSnapshot(path)

			return nil
		},
		"removeSnapshotErr": removeSnapshotErr,
	}
}

// TestRemoveSnapshotRemovesAReleasedGuard proves that the cleanup of a staged
// file or a snapshot removes its guard file when no store holds it.
//
// Mutation: remove the call of removeFreeGuard in removeSnapshotErr or in
// removeSnapshot. The guard file then stays, and the test fails.
func TestRemoveSnapshotRemovesAReleasedGuard(t *testing.T) {
	t.Parallel()

	for name, remove := range snapshotRemovers() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			path := stagedFile(t)

			guard, err := acquireGuard(path)
			if err != nil {
				t.Fatalf("acquire guard: %v", err)
			}

			if err = guard.release(); err != nil {
				t.Fatalf("release guard: %v", err)
			}

			if err = remove(path); err != nil {
				t.Fatalf("remove snapshot: %v", err)
			}

			requireGone(t, path)
			requireGone(t, path+guardSuffix)
		})
	}
}

// TestRemoveSnapshotKeepsAHeldGuard proves that the cleanup keeps a guard
// file that a store holds: a store still uses that path.
//
// Mutation: make removeFreeGuard remove the file when acquireGuard fails. The
// held guard file is then removed, and the test fails.
func TestRemoveSnapshotKeepsAHeldGuard(t *testing.T) {
	t.Parallel()

	for name, remove := range snapshotRemovers() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			path := stagedFile(t)

			guard, err := acquireGuard(path)
			if err != nil {
				t.Fatalf("acquire guard: %v", err)
			}

			t.Cleanup(func() {
				if releaseErr := guard.release(); releaseErr != nil {
					t.Errorf("release guard: %v", releaseErr)
				}
			})

			if err = remove(path); err != nil {
				t.Fatalf("remove snapshot with a held guard: %v", err)
			}

			if _, statErr := os.Lstat(path + guardSuffix); statErr != nil {
				t.Fatalf("held guard file after the cleanup: %v, want it kept", statErr)
			}
		})
	}
}

// TestRemoveSnapshotKeepsAPlantedLink proves that the cleanup never opens or
// removes a guard name that is not a regular file, and that its target stays.
//
// Mutation: remove the check of the file kind in removeFreeGuard. The open
// with no link follow then refuses the link with another error, and the
// removeSnapshotErr case fails.
func TestRemoveSnapshotKeepsAPlantedLink(t *testing.T) {
	t.Parallel()

	for name, remove := range snapshotRemovers() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			planted := plantedGuardLink(t)
			path, target := planted.path, planted.target

			err := remove(path)
			if name == "removeSnapshotErr" && !errors.Is(err, ErrInUse) {
				t.Fatalf("remove snapshot with a planted link: err = %v, want ErrInUse", err)
			}

			if _, statErr := os.Lstat(path + guardSuffix); statErr != nil {
				t.Fatalf("planted link after the cleanup: %v, want it kept", statErr)
			}

			info, statErr := os.Lstat(target)
			if statErr != nil || info.Size() != int64(len("keep")) {
				t.Fatalf("link target after the cleanup: %v, want it unchanged", statErr)
			}
		})
	}
}

// plantedLink names a staged file whose guard name is a link, and the target
// of the link.
type plantedLink struct {
	path   string
	target string
}

// plantedGuardLink makes a staged file name whose guard name is a link to a
// file with the text keep.
func plantedGuardLink(t *testing.T) plantedLink {
	t.Helper()

	dir := t.TempDir()
	path := filepath.Join(dir, "d.db.stage-rst-x-1")
	target := filepath.Join(dir, "keep")

	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write link target: %v", err)
	}

	if err := os.Symlink(target, path+guardSuffix); err != nil {
		t.Fatalf("plant link: %v", err)
	}

	return plantedLink{path: path, target: target}
}

// stagedFile writes an empty scratch database file in a new directory and
// returns its path. The test takes the guard itself.
func stagedFile(t *testing.T) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "d.db.stage-rst-x-1")

	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("write staged file: %v", err)
	}

	return path
}

// requireGone fails t when name still exists.
func requireGone(t *testing.T, name string) {
	t.Helper()

	if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s after the cleanup: %v, want it removed", filepath.Base(name), err)
	}
}
