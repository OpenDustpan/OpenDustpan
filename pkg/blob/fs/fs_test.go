package fs_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/blob/blobtest"
	"opendustpan.org/opendustpan/pkg/blob/fs"
)

func TestConformance(t *testing.T) {
	t.Parallel()

	blobtest.Run(t, func(t *testing.T) blob.Store {
		t.Helper()

		s, err := fs.Open(t.TempDir())
		if err != nil {
			t.Fatalf("open store: %v", err)
		}

		t.Cleanup(func() {
			if err := s.Close(); err != nil {
				t.Errorf("close store: %v", err)
			}
		})

		return s
	})
}

// TestPingLeavesNoFile proves Ping removes its probe file.
func TestPingLeavesNoFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	s, err := fs.Open(dir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	if err := s.Ping(t.Context()); err != nil {
		t.Fatalf("ping: %v", err)
	}

	var files []string

	walkErr := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if !entry.IsDir() {
			files = append(files, path)
		}

		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk blob directory: %v", walkErr)
	}

	if len(files) != 0 {
		t.Fatalf("ping left files behind: %v", files)
	}
}

// failReader returns data until failAfter bytes, then fails, as a reader the
// test closes early would.
type failReader struct {
	data      []byte
	failAfter int
	off       int
}

// errReadFailed is the failure failReader reports once it passes failAfter.
var errReadFailed = errors.New("simulated read failure")

func newFailReader(data []byte, failAfter int) *failReader {
	return &failReader{data: data, failAfter: failAfter, off: 0}
}

func (r *failReader) Read(p []byte) (int, error) {
	if r.off >= r.failAfter {
		return 0, errReadFailed
	}

	if r.off >= len(r.data) {
		return 0, io.EOF
	}

	n := copy(p, r.data[r.off:min(r.failAfter, len(r.data))])
	r.off += n

	return n, nil
}

// TestFailedPutLeavesNoFile proves a Put whose reader fails leaves no
// temporary file behind, leaves the key absent and lets a later Put succeed.
func TestFailedPutLeavesNoFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	s := openFSStore(t, dir)
	key := mustFSKey(t, "failed/put")
	data := []byte(strings.Repeat("partial-", 256))

	if err := s.Put(t.Context(), key, newFailReader(data, 16)); err == nil {
		t.Fatal("put with a failing reader = nil, want an error")
	}

	if _, err := s.Get(t.Context(), key); !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("get after failed put: err = %v, want ErrNotFound", err)
	}

	if files := listDirFiles(t, dir); len(files) != 0 {
		t.Fatalf("failed put left files behind: %v", files)
	}

	putFSBytes(t, s, key, []byte("second"))

	if got := getFSBytes(t, s, key); string(got) != "second" {
		t.Fatalf("get after second put = %q, want %q", got, "second")
	}
}

func openFSStore(t *testing.T, dir string) *fs.Store {
	t.Helper()

	s, err := fs.Open(dir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	return s
}

func mustFSKey(t *testing.T, name string) blob.Key {
	t.Helper()

	key, err := blob.ParseKey(name)
	if err != nil {
		t.Fatalf("parse key %q: %v", name, err)
	}

	return key
}

func listDirFiles(t *testing.T, dir string) []string {
	t.Helper()

	var files []string

	walkErr := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if !entry.IsDir() {
			files = append(files, path)
		}

		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk blob directory: %v", walkErr)
	}

	return files
}

func putFSBytes(t *testing.T, s *fs.Store, key blob.Key, data []byte) {
	t.Helper()

	if err := s.Put(t.Context(), key, bytes.NewReader(data)); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
}

func getFSBytes(t *testing.T, s *fs.Store, key blob.Key) []byte {
	t.Helper()

	rc, err := s.Get(t.Context(), key)
	if err != nil {
		t.Fatalf("get %s: %v", key, err)
	}

	data, err := io.ReadAll(rc)
	if closeErr := rc.Close(); closeErr != nil {
		t.Fatalf("close %s: %v", key, closeErr)
	}

	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}

	return data
}

// openIn opens a store in a new directory and returns it with the directory.
func openIn(t *testing.T) (*fs.Store, string) {
	t.Helper()

	dir := t.TempDir()

	s, err := fs.Open(dir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	return s, dir
}

// put writes body under key and fails t on an error.
func put(t *testing.T, s *fs.Store, key string) {
	t.Helper()

	if err := s.Put(t.Context(), mustKey(t, key), strings.NewReader("body")); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
}

// TestDeleteRemovesEmptyDirectories proves that a delete removes each parent
// directory that it leaves empty, keeps a directory that still holds an
// entry, and never removes the root or the temporary directory.
//
// Mutation: remove the call of pruneEmptyParents in Delete. The tree of the
// deleted key then stays, and the test fails. Remove the check of the
// temporary directory in pruneEmptyParents: the delete of a key under it
// removes it, and the test fails.
func TestDeleteRemovesEmptyDirectories(t *testing.T) {
	t.Parallel()

	s, dir := openIn(t)
	ctx := t.Context()

	gone := "restore-tmp/rst-1/1/namespaces/ns/tofu/ws/sv"
	kept := "restore-tmp/rst-2/1/key"

	put(t, s, gone)
	put(t, s, kept)
	put(t, s, ".tmp/planted")

	for _, key := range []string{gone, ".tmp/planted"} {
		if err := s.Delete(ctx, mustKey(t, key)); err != nil {
			t.Fatalf("delete %s: %v", key, err)
		}
	}

	if _, err := os.Stat(filepath.Join(dir, "restore-tmp", "rst-1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory of the deleted key: %v, want it removed", err)
	}

	for _, name := range []string{filepath.Join("restore-tmp", "rst-2", "1", "key"), ".tmp", "."} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("%s after the delete: %v, want it kept", name, err)
		}
	}

	// The store still writes after the prune.
	put(t, s, gone)
}

// TestPutDuringDeleteOfItsDirectory proves that a Put succeeds while a
// Delete in the same directory removes the directory that the Put made:
// the Put makes the directory again before its link.
//
// Mutation: make linkKey link once, with no second MkdirAll. A Put then fails
// with a missing directory in some rounds, and the test fails.
func TestPutDuringDeleteOfItsDirectory(t *testing.T) {
	t.Parallel()

	s, _ := openIn(t)
	ctx := t.Context()

	const rounds = 300

	errs := make(chan error, 2*rounds)
	done := make(chan struct{})

	go func() {
		defer close(done)

		for i := range rounds {
			key := mustKey(t, "shared/dir/churn-"+strconv.Itoa(i))
			if err := s.Put(ctx, key, strings.NewReader("x")); err != nil {
				errs <- err

				continue
			}

			if err := s.Delete(ctx, key); err != nil {
				errs <- err
			}
		}
	}()

	for i := range rounds {
		key := mustKey(t, "shared/dir/put-"+strconv.Itoa(i))
		if err := s.Put(ctx, key, strings.NewReader("x")); err != nil {
			errs <- err
		}

		if err := s.Delete(ctx, key); err != nil {
			errs <- err
		}
	}

	<-done
	close(errs)

	for err := range errs {
		t.Errorf("put or delete during a delete of the directory: %v", err)
	}
}

// mustKey parses s as a key and fails t when it is not valid.
func mustKey(t *testing.T, s string) blob.Key {
	t.Helper()

	key, err := blob.ParseKey(s)
	if err != nil {
		t.Fatalf("parse key %q: %v", s, err)
	}

	return key
}
