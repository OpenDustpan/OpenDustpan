package launcher

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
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

	t.Run("open refuses a parent directory that is a link out of the root", func(t *testing.T) {
		t.Parallel()
		checkOpenParentLink(t)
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

	t.Run("open of a FIFO does not block", func(t *testing.T) {
		t.Parallel()
		checkOpenFIFO(t)
	})

	t.Run("read stops after the limit and one byte", func(t *testing.T) {
		t.Parallel()

		r := &limitedReader{left: MaxSharedRead + 1}
		if _, got := readCapped(r, "endless.json"); !sharedCheckIs(got, SharedTooLarge) {
			t.Fatalf("readCapped(endless) = %v, want %s", got, SharedTooLarge)
		}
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

// checkOpenParentLink checks that openShared refuses a name whose parent
// directory is a link out of the root, as if the Lstat before it failed.
func checkOpenParentLink(t *testing.T) {
	t.Helper()

	base := t.TempDir()
	checkout, private := filepath.Join(base, "checkout"), filepath.Join(base, "private")

	for _, d := range []string{checkout, private} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(private, "claim.key"), []byte("private key"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(private, filepath.Join(checkout, "logs")); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(checkout)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	})

	f, err := openShared(root, "logs/claim.key")
	if err == nil {
		t.Errorf("openShared(parent link out of the root) opened %s, want a refusal", f.Name())

		if closeErr := f.Close(); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}

		return
	}

	if !errors.Is(err, ErrSharedRefused) {
		t.Fatalf("openShared(parent link out of the root) = %v, want ErrSharedRefused", err)
	}
}

// errPastLimit is the error of a read past the limit of the read.
var errPastLimit = errors.New("read past the limit of the shared read")

// limitedReader gives left zero bytes, then fails each read: a read that does
// not stop at the limit gets errPastLimit, not a refusal.
type limitedReader struct{ left int }

func (r *limitedReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, errPastLimit
	}

	n := min(len(p), r.left)
	clear(p[:n])
	r.left -= n

	return n, nil
}

var _ io.Reader = (*limitedReader)(nil)

// checkOpenFIFO checks that openShared does not block on a FIFO with no
// writer, as if the Lstat before it failed.
func checkOpenFIFO(t *testing.T) {
	t.Helper()

	dir := t.TempDir()
	fifoPath := filepath.Join(dir, "result.json")

	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	})

	done := make(chan error, 1)

	go func() {
		f, openErr := openShared(root, "result.json")
		if openErr == nil {
			openErr = f.Close()
		}

		done <- openErr
	}()

	select {
	case openErr := <-done:
		if openErr != nil {
			t.Fatalf("openShared(FIFO) = %v, want an open file", openErr)
		}
	case <-time.After(10 * time.Second):
		unblockFIFO(t, root, done)
		t.Fatal("openShared(FIFO) blocked, want an open that does not block")
	}
}

// unblockFIFO opens the FIFO result.json for writing, so that a blocked open
// returns and its goroutine ends.
func unblockFIFO(t *testing.T, root *os.Root, done <-chan error) {
	t.Helper()

	w, err := root.OpenFile("result.json", os.O_WRONLY, 0)
	if err != nil {
		return
	}

	if doneErr := <-done; doneErr != nil {
		t.Errorf("openShared(FIFO) after the writer = %v", doneErr)
	}

	if closeErr := w.Close(); closeErr != nil {
		t.Errorf("close: %v", closeErr)
	}
}
