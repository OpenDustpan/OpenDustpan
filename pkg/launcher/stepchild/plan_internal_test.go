package stepchild

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestPlanFileLimit checks the limit of a plan file on both sides of it.
func TestPlanFileLimit(t *testing.T) {
	t.Parallel()

	const limit = 8

	dir := t.TempDir()

	for _, size := range []int{limit, limit + 1} {
		content := strings.Repeat("x", size)
		sum := sha256.Sum256([]byte(content))

		var want error
		if size > limit {
			want = ErrPlanTooLarge
		}

		err := writePlanUpTo(dir, "new", hex.EncodeToString(sum[:]), strings.NewReader(content), limit)
		if !errors.Is(err, want) {
			t.Fatalf("write of %d bytes = %v, want %v", size, err, want)
		}

		path := filepath.Join(dir, "new")
		if _, err = os.Lstat(path); errors.Is(err, os.ErrNotExist) != (want != nil) {
			t.Fatalf("the file after a write of %d bytes: %v", size, err)
		}

		if err = os.WriteFile(path, []byte(content), ownFileMode); err != nil {
			t.Fatalf("write: %v", err)
		}

		// The size at the open refuses the file before the copy starts.
		var out bytes.Buffer
		if err = readPlanUpTo(dir, "new", &out, limit); !errors.Is(err, want) || (want != nil && out.Len() != 0) {
			t.Fatalf("read of %d bytes = %v with %d bytes of output, want %v", size, err, out.Len(), want)
		}

		if err = os.Remove(path); err != nil {
			t.Fatalf("remove: %v", err)
		}
	}
}

// growingWriter appends to the file at path when it gets the first bytes.
type growingWriter struct {
	path string
	n    int
}

func (w *growingWriter) Write(p []byte) (int, error) {
	if w.n += len(p); w.n > len(p) {
		return len(p), nil
	}

	return len(p), os.WriteFile(w.path, bytes.Repeat([]byte("x"), 1<<20), ownFileMode)
}

// TestAPlanFileThatGrowsStaysInTheLimit checks the limit of the copy alone:
// the file has a valid size at the open and grows during the copy.
func TestAPlanFileThatGrowsStaysInTheLimit(t *testing.T) {
	t.Parallel()

	const limit = 100 << 10

	dir := t.TempDir()
	path := filepath.Join(dir, "plan")

	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), limit), ownFileMode); err != nil {
		t.Fatalf("write: %v", err)
	}

	w := &growingWriter{path: path, n: 0}
	if err := readPlanUpTo(dir, "plan", w, limit); !errors.Is(err, ErrPlanTooLarge) || w.n > limit+1 {
		t.Fatalf("read = %v after %d bytes, want ErrPlanTooLarge after at most %d", err, w.n, limit+1)
	}
}

// TestCopyPlanRefusesAnotherFile checks the check of the open descriptor
// alone: the entry changed between the check and the open.
func TestCopyPlanRefusesAnotherFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	for _, name := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), ownFileMode); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	entry, err := os.Lstat(filepath.Join(dir, "a"))
	if err != nil {
		t.Fatalf("lstat: %v", err)
	}

	// A directory with its own entry has the right identity and the wrong type.
	dirEntry, err := os.Lstat(dir)
	if err != nil {
		t.Fatalf("lstat: %v", err)
	}

	for path, checked := range map[string]os.FileInfo{filepath.Join(dir, "b"): entry, dir: dirEntry} {
		f, err := os.Open(filepath.Clean(path))
		if err != nil {
			t.Fatalf("open: %v", err)
		}

		var out bytes.Buffer
		if err = copyPlan(f, checked, &out, 1<<20); !errors.Is(err, ErrPlanFile) || out.Len() != 0 {
			t.Errorf("copyPlan of %s = %v with %d bytes, want ErrPlanFile", path, err, out.Len())
		}

		if err = f.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	}
}

// TestOpenPlanDoesNotBlock checks the flag of the open alone: a FIFO with no
// writer does not block.
func TestOpenPlanDoesNotBlock(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	if err := syscall.Mkfifo(filepath.Join(dir, "fifo"), ownFileMode); err != nil {
		t.Fatalf("make the FIFO: %v", err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open the directory: %v", err)
	}

	t.Cleanup(func() {
		if cerr := root.Close(); cerr != nil {
			t.Errorf("close the directory: %v", cerr)
		}
	})

	opened := make(chan error, 1)

	go func() {
		f, openErr := openPlan(root, "fifo")
		if openErr == nil {
			openErr = f.Close()
		}

		opened <- openErr
	}()

	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()

	select {
	case openErr := <-opened:
		if openErr != nil {
			t.Errorf("openPlan of a FIFO = %v, want an open that does not block", openErr)
		}
	case <-timer.C:
		t.Error("openPlan of a FIFO blocks")
	}
}
