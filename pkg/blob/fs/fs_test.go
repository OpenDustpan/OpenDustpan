package fs_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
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
// the prune waits for the directory steps of the Put, and the Put makes the
// directory again when it is gone.
//
// Mutation: remove the read lock in linkKey and make linkKey try once, with
// no second MkdirAll. A Put then fails with a missing directory in some
// rounds, and the test fails.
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

// TestPutWhenDeleteOfItsKeyPrunesTheDirectory proves that a Put succeeds when
// a Delete of the same key lands after the link and removes the directory
// that is then empty: the Put linked the object before the Delete, and the
// sync of the directory must not fail because the directory is gone.
//
// Mutation: in syncDir, return the error of a missing directory. The sync
// then fails after the Delete, and the test fails.
func TestPutWhenDeleteOfItsKeyPrunesTheDirectory(t *testing.T) {
	t.Parallel()

	s, dir := openIn(t)
	ctx := t.Context()
	key := mustKey(t, "namespaces/ns/tofu/ws/sv/attempt-1")

	var hookErr error

	fs.SetAfterLink(s, func() {
		fs.SetAfterLink(s, nil)

		hookErr = s.Delete(ctx, key)
	})

	if err := s.Put(ctx, key, strings.NewReader("x")); err != nil {
		t.Fatalf("put while a delete of the key prunes its directory: %v, want nil", err)
	}

	if hookErr != nil {
		t.Fatalf("delete in the hook: %v", hookErr)
	}

	if _, err := s.Get(ctx, key); !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("get after the delete: %v, want blob.ErrNotFound", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "namespaces")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory of the deleted key: %v, want it removed", err)
	}

	assertTempEmpty(t, dir)
}

// TestPutWhenTheDirectoryGoesBeforeTheOpen proves that a Put succeeds when
// another process removes the directory of the key after the Put made the
// directory and before the Put opened it: the Put makes the directory again
// and links the key.
//
// Mutation: in openDir, report a missing directory with again false. The Put
// then fails with a missing directory, and the test fails.
func TestPutWhenTheDirectoryGoesBeforeTheOpen(t *testing.T) {
	t.Parallel()

	s, dir := openIn(t)
	ctx := t.Context()
	key := mustKey(t, "namespaces/ns/tofu/ws/sv/attempt-2")
	keyDir := filepath.Join(dir, "namespaces", "ns", "tofu", "ws", "sv")

	var hookErr error

	fs.SetAfterMakeDir(s, func() {
		fs.SetAfterMakeDir(s, nil)

		// Another process prunes the empty directory: a Delete of this
		// Store would wait for the Put.
		hookErr = os.Remove(keyDir)
	})

	if err := s.Put(ctx, key, strings.NewReader("x")); err != nil {
		t.Fatalf("put while its directory goes before the open: %v, want nil", err)
	}

	if hookErr != nil {
		t.Fatalf("remove the directory in the hook: %v", hookErr)
	}

	assertHolds(t, s, key, "x")
	assertTempEmpty(t, dir)
}

// TestPruneWaitsForTheDirectoryStepsOfAPut proves that the prune of a Delete
// of the same Store cannot run between the MkdirAll of the directory of a key
// and the link of the key, and can run again after the Put.
//
// Mutation: remove the read lock in linkKey. The prune can then run in the
// window, and the test fails.
func TestPruneWaitsForTheDirectoryStepsOfAPut(t *testing.T) {
	t.Parallel()

	s, _ := openIn(t)
	ctx := t.Context()
	key := mustKey(t, "namespaces/ns/tofu/ws/sv/attempt-1")

	steps := map[string]bool{}

	fs.SetAfterMakeDir(s, func() { steps["after the directory is made"] = fs.PruneWaits(s) })
	fs.SetAfterOpenDir(s, func() { steps["after the directory is opened"] = fs.PruneWaits(s) })

	if err := s.Put(ctx, key, strings.NewReader("x")); err != nil {
		t.Fatalf("put: %v", err)
	}

	for _, step := range []string{"after the directory is made", "after the directory is opened"} {
		if waits, ran := steps[step]; !ran || !waits {
			t.Errorf("prune %s: waits %v (hook ran %v), want it to wait", step, waits, ran)
		}
	}

	if fs.PruneWaits(s) {
		t.Fatal("prune after the put: waits, want it to run")
	}
}

// assertHolds fails t when key does not hold want.
func assertHolds(t *testing.T, s *fs.Store, key blob.Key, want string) {
	t.Helper()

	r, err := s.Get(t.Context(), key)
	if err != nil {
		t.Fatalf("get %s: %v", key, err)
	}

	got, readErr := io.ReadAll(r)
	if closeErr := r.Close(); closeErr != nil {
		t.Fatalf("close %s: %v", key, closeErr)
	}

	if readErr != nil {
		t.Fatalf("read %s: %v", key, readErr)
	}

	if string(got) != want {
		t.Fatalf("%s holds %q, want %q", key, got, want)
	}
}

// assertTempEmpty fails t when the temporary directory of the store in dir
// holds an entry.
func assertTempEmpty(t *testing.T, dir string) {
	t.Helper()

	entries, err := os.ReadDir(filepath.Join(dir, ".tmp"))
	if err != nil {
		t.Fatalf("read the temporary directory: %v", err)
	}

	if len(entries) != 0 {
		t.Fatalf("temporary directory holds %d entries, want 0", len(entries))
	}
}

// TestPutSyncsTheDirectoryThatHoldsTheLink proves that a Put syncs the
// directory that holds its link when another process removes the directory
// that the Put opened and makes it again before the link: the link lands in
// the new directory, so the sync of the old handle alone is not enough.
//
// Mutation: in syncLinked, return after the sync of the handle with no check
// of the directory at the name. The new directory is then never synced, and
// the test fails.
func TestPutSyncsTheDirectoryThatHoldsTheLink(t *testing.T) {
	t.Parallel()

	s, dir := openIn(t)
	ctx := t.Context()
	sibling := mustKey(t, "namespaces/ns/tofu/ws/sv/attempt-1")
	other := mustKey(t, "namespaces/ns/tofu/ws/sv/attempt-2")
	key := mustKey(t, "namespaces/ns/tofu/ws/sv/attempt-3")

	put(t, s, sibling.String())

	var (
		hookErr error
		synced  []os.FileInfo
	)

	keyDir := filepath.Join(dir, "namespaces", "ns", "tofu", "ws", "sv")

	fs.SetAfterOpenDir(s, func() {
		fs.SetAfterOpenDir(s, nil)

		// Another process deletes the sibling and prunes the directory that
		// the Put holds open, and then makes a new directory under the same
		// name with a second object in it.
		hookErr = errors.Join(
			os.Remove(filepath.Join(keyDir, "attempt-1")),
			os.Remove(keyDir),
			os.Mkdir(keyDir, 0o750),
			os.WriteFile(filepath.Join(keyDir, "attempt-2"), []byte("y"), 0o600),
		)
		synced = nil
	})
	fs.SetSyncedDir(s, func(info os.FileInfo) { synced = append(synced, info) })

	if err := s.Put(ctx, key, strings.NewReader("x")); err != nil {
		t.Fatalf("put while its directory is made again: %v, want nil", err)
	}

	if hookErr != nil {
		t.Fatalf("replace the directory in the hook: %v", hookErr)
	}

	current, err := os.Lstat(filepath.Join(dir, "namespaces", "ns", "tofu", "ws", "sv"))
	if err != nil {
		t.Fatalf("stat the directory of the key: %v", err)
	}

	if !slices.ContainsFunc(synced, func(info os.FileInfo) bool { return os.SameFile(info, current) }) {
		t.Fatalf("put synced %d directories, none of them the directory that holds the link", len(synced))
	}

	assertHolds(t, s, key, "x")
	assertHolds(t, s, other, "y")
	assertTempEmpty(t, dir)
}

// TestPutRefusesAFileInPlaceOfItsDirectory proves that a Put fails, and
// leaves no file behind, when a file takes the place of the directory of the
// key after the Put made the directory and before it opened it.
//
// Mutation: remove the check of the directory type in openDir. The Put then
// fails at the link and not at the open, and the test fails.
func TestPutRefusesAFileInPlaceOfItsDirectory(t *testing.T) {
	t.Parallel()

	s, dir := openIn(t)
	ctx := t.Context()
	key := mustKey(t, "namespaces/ns/sv/attempt-1")
	keyDir := filepath.Join(dir, "namespaces", "ns", "sv")

	var hookErr error

	fs.SetAfterMakeDir(s, func() {
		fs.SetAfterMakeDir(s, nil)

		hookErr = errors.Join(os.Remove(keyDir), os.WriteFile(keyDir, []byte("planted"), 0o600))
	})

	err := s.Put(ctx, key, strings.NewReader("x"))
	if hookErr != nil {
		t.Fatalf("plant a file in the hook: %v", hookErr)
	}

	if err == nil || !strings.Contains(err.Error(), "open directory: not a directory") {
		t.Fatalf("put with a file in place of its directory: %v, want the open of the directory to refuse it", err)
	}

	assertTempEmpty(t, dir)
}
