package fs_test

import (
	"errors"
	iofs "io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob/blobtest"
	"opendustpan.org/opendustpan/pkg/blob/fs"
)

// TestListWhileDeleteRemovesTheDirectory proves that a list that meets a
// directory that a Delete just removed goes on, and still returns
// each object that stays.
//
// Mutation: remove one of the two calls of removed in
// readDirEntries. The case of that step then fails.
func TestListWhileDeleteRemovesTheDirectory(t *testing.T) {
	t.Parallel()

	for _, at := range []string{fs.StepOpen, fs.StepRead} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()

			s, _ := openIn(t)

			for _, key := range []string{"a/before/key", "a/gone/key", "a/next/key"} {
				put(t, s, key)
			}

			onceAtListStep(s, at, "a/gone", func() {
				if err := s.Delete(t.Context(), mustKey(t, "a/gone/key")); err != nil {
					t.Errorf("delete in the list: %v", err)
				}
			})

			if got, want := listKeys(t, s, "a/"), []string{"a/before/key", "a/next/key"}; !slices.Equal(got, want) {
				t.Fatalf("list = %v, want %v", got, want)
			}
		})
	}
}

// onceAtListStep makes s call f one time, when a list reaches the step at for
// the directory dir.
func onceAtListStep(s *fs.Store, at, dir string, f func()) {
	var once sync.Once

	fs.SetListStep(s, func(step, name string) {
		if step == at && name == dir {
			once.Do(f)
		}
	})
}

// listKeys returns the keys under prefix and fails t on an error.
func listKeys(t *testing.T, s *fs.Store, prefix string) []string {
	t.Helper()

	got, err := blobtest.ListAll(t.Context(), s, prefix)
	if err != nil {
		t.Fatalf("list %s: %v", prefix, err)
	}

	keys := make([]string, 0, len(got))
	for i := range got {
		keys = append(keys, got[i].Key.String())
	}

	return keys
}

// TestListFailsOnAFileInPlaceOfADirectory proves that only a missing directory
// counts as empty.
//
// Mutation: return no entries for each error of readDirEntries. The list then
// hides the error, and the test fails.
func TestListFailsOnAFileInPlaceOfADirectory(t *testing.T) {
	t.Parallel()

	s, dir := openIn(t)
	put(t, s, "a/b/key")

	onceAtListStep(s, fs.StepOpen, "a/b", func() {
		sub := filepath.Join(dir, "a", "b")
		if err := errors.Join(os.RemoveAll(sub), os.WriteFile(sub, []byte("x"), 0o600)); err != nil {
			t.Errorf("put a file in place of the directory: %v", err)
		}
	})

	if got, err := blobtest.ListAll(t.Context(), s, "a/"); !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("list = %v, %v; want ENOTDIR", got, err)
	}
}

// TestListFailsOnAnUnreadableDirectory proves that a list does not hide the
// objects of a directory that the server may not read.
//
// Mutation: return no entries for each error of readDirEntries. The list is
// then empty, and the test fails.
func TestListFailsOnAnUnreadableDirectory(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("root reads each directory")
	}

	s, dir := openIn(t)
	put(t, s, "a/b/key")

	sub := filepath.Join(dir, "a", "b")

	info, err := os.Stat(sub)
	if err != nil {
		t.Fatalf("stat the directory: %v", err)
	}

	if err := os.Chmod(sub, 0); err != nil {
		t.Fatalf("remove the permissions: %v", err)
	}

	t.Cleanup(func() {
		if err := os.Chmod(sub, info.Mode()); err != nil {
			t.Errorf("restore the permissions: %v", err)
		}
	})

	if got, err := blobtest.ListAll(t.Context(), s, "a/"); !errors.Is(err, iofs.ErrPermission) {
		t.Fatalf("list = %v, %v; want ErrPermission", got, err)
	}
}

// TestDeleteKeepsTheTemporaryDirectory proves that a delete of the key that
// names the temporary directory removes nothing, so the store still answers.
//
// Mutation: remove the check of the temporary directory in Delete. The delete
// then removes the empty directory, and the test fails.
func TestDeleteKeepsTheTemporaryDirectory(t *testing.T) {
	t.Parallel()

	s, _ := openIn(t)

	if err := s.Delete(t.Context(), mustKey(t, ".tmp")); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if got := listKeys(t, s, "missing/"); len(got) != 0 {
		t.Fatalf("list of a missing prefix = %v, want empty", got)
	}

	put(t, s, "a/key")
}

// TestListFailsWhenTheStorageIsGone proves that a list fails when the directory
// of the store goes before the list or during it. An empty answer would tell
// the caller that the store holds no object.
//
// Mutation: remove the check of the temporary directory in removed. Each list
// is then empty, and the test fails.
func TestListFailsWhenTheStorageIsGone(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ name, prefix, step, dir string }{
		{"before the list of a prefix", "a/", "", ""},
		{"before the read of the root", "", fs.StepOpen, "."},
		{"before the open of a directory", "", fs.StepOpen, "a/b"},
		{"before the read of a directory", "a/", fs.StepRead, "a/b"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s, dir := openIn(t)
			put(t, s, "a/b/key")

			remove := func() {
				if err := os.RemoveAll(dir); err != nil {
					t.Errorf("remove the directory of the store: %v", err)
				}
			}

			if tt.step == "" {
				remove()
			}

			onceAtListStep(s, tt.step, tt.dir, remove)

			if got, err := blobtest.ListAll(t.Context(), s, tt.prefix); !errors.Is(err, iofs.ErrNotExist) {
				t.Fatalf("list = %v, %v; want ErrNotExist", got, err)
			}
		})
	}
}
