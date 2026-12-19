package launcher

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestOperationSharedVolumeLayers sends hostile input straight to each layer
// of the read, as if the layers before it failed.
func TestOperationSharedVolumeLayers(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	})

	for _, n := range []string{"a.json", "b.json"} {
		if err = os.WriteFile(filepath.Join(dir, n), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err = os.Symlink("a.json", filepath.Join(dir, "link.json")); err != nil {
		t.Fatal(err)
	}

	t.Run("open refuses a symbolic link", func(t *testing.T) {
		t.Parallel()

		if _, got := openShared(root, "link.json"); !sharedCheckIs(got, SharedSymlink) {
			t.Fatalf("openShared(link) = %v, want %s", got, SharedSymlink)
		}
	})

	t.Run("open file differs from the checked entry", func(t *testing.T) {
		t.Parallel()
		checkChangedFile(t, root)
	})

	t.Run("check of the open file refuses a hard link", func(t *testing.T) {
		t.Parallel()
		checkOpenHardLink(t, root, dir)
	})

	t.Run("check of the entry refuses an oversized file", func(t *testing.T) {
		t.Parallel()
		checkOversizedInfo(t, dir)
	})

	t.Run("read refuses a file that grows", func(t *testing.T) {
		t.Parallel()

		big := bytes.NewReader(make([]byte, MaxSharedRead+1))
		if _, got := readCapped(big, "grown.json"); !sharedCheckIs(got, SharedTooLarge) {
			t.Fatalf("readCapped(16 MiB + 1) = %v, want %s", got, SharedTooLarge)
		}
	})
}

// checkChangedFile checks that readOpenShared refuses an open file that is not
// the entry that the first check read.
func checkChangedFile(t *testing.T, root *os.Root) {
	t.Helper()

	before, err := root.Lstat("a.json")
	if err != nil {
		t.Fatal(err)
	}

	f, err := root.Open("b.json")
	if err != nil {
		t.Fatal(err)
	}

	_, err = readOpenShared(f, before, "a.json")
	if closeErr := f.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}

	if !sharedCheckIs(err, SharedChanged) {
		t.Fatalf("readOpenShared(other file) = %v, want %s", err, SharedChanged)
	}
}

// checkOpenHardLink sends an open file with two links straight to the check of
// the open file, as if the check of the entry failed.
func checkOpenHardLink(t *testing.T, root *os.Root, dir string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(dir, "linked.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Link(filepath.Join(dir, "linked.json"), filepath.Join(dir, "second.json")); err != nil {
		t.Fatal(err)
	}

	f, err := root.Open("linked.json")
	if err != nil {
		t.Fatal(err)
	}

	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}

	_, err = readOpenShared(f, info, "linked.json")
	if closeErr := f.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}

	if !sharedCheckIs(err, SharedHardLink) {
		t.Fatalf("readOpenShared(hard link) = %v, want %s", err, SharedHardLink)
	}
}

// checkOversizedInfo sends the entry of an oversized file straight to
// checkSharedInfo.
func checkOversizedInfo(t *testing.T, dir string) {
	t.Helper()

	path := filepath.Join(dir, "big.json")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Truncate(path, MaxSharedRead+1); err != nil {
		t.Fatal(err)
	}

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}

	if err = checkSharedInfo(info, "big.json"); !sharedCheckIs(err, SharedTooLarge) {
		t.Fatalf("checkSharedInfo(16 MiB + 1) = %v, want %s", err, SharedTooLarge)
	}
}

func sharedCheckIs(err error, want SharedCheck) bool {
	got, ok := SharedCheckOf(err)

	return ok && got == want && errors.Is(err, ErrSharedRefused)
}
