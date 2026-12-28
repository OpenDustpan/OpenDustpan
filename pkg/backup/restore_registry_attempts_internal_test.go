package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/durable"
)

var errConnectionLost = errors.New("connection lost")

// brokenReads is a backup target whose read number failAt of key gives one byte
// and then errConnectionLost.
type brokenReads struct {
	*mapStore

	key    string
	failAt int
	reads  int
}

func (s *brokenReads) Get(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	object, err := s.mapStore.Get(ctx, key)
	if err != nil || key.String() != s.key {
		return object, err
	}

	s.reads++

	if s.reads != s.failAt {
		return object, nil
	}

	return io.NopCloser(io.MultiReader(io.LimitReader(object, 1), lostConnection{})), nil
}

// lostConnection is a reader that fails.
type lostConnection struct{}

func (lostConnection) Read([]byte) (int, error) { return 0, errConnectionLost }

// putCounter counts the successful writes of each key of a store.
type putCounter struct {
	blob.Store

	puts map[string]int
}

func (s putCounter) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	err := s.Store.Put(ctx, key, r)
	if err == nil {
		s.puts[key.String()]++
	}

	return err
}

// storedText returns the bytes of key in store, or an empty text when store
// does not hold it.
func storedText(t *testing.T, store blob.Store, key string) string {
	t.Helper()

	object, err := store.Get(t.Context(), blob.Key(key))
	if errors.Is(err, blob.ErrNotFound) {
		return ""
	}

	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}

	data, err := io.ReadAll(object)
	if closeErr := object.Close(); err != nil || closeErr != nil {
		t.Fatalf("read %s: %v, %v", key, err, closeErr)
	}

	return string(data)
}

// TestRegistryRestoreGoesOnAfterABrokenRead breaks the read of the last file in
// the second pass. The error does not end the restore, so the complete file of
// the first attempt stays, and the second attempt copies only the rest.
func TestRegistryRestoreGoesOnAfterABrokenRead(t *testing.T) {
	t.Parallel()

	for name, open := range map[string]func(t *testing.T) blob.Store{
		"memory": func(*testing.T) blob.Store { return newMapStore(true, nil) },
		"files": func(t *testing.T) blob.Store {
			t.Helper()

			store, err := fs.Open(t.TempDir())
			if err != nil {
				t.Fatalf("open the store: %v", err)
			}

			return store
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testGoesOnAfterABrokenRead(t, open(t))
		})
	}
}

func testGoesOnAfterABrokenRead(t *testing.T, store blob.Store) {
	t.Helper()

	u, manifest, keys := registryRollbackSetup(t)

	if err := store.Put(t.Context(), blob.Key(keys.kept), strings.NewReader("existing")); err != nil {
		t.Fatalf("write the file from before: %v", err)
	}

	live := putCounter{Store: store, puts: map[string]int{}}
	u.svc.blobs = live
	u.svc.target = &brokenReads{mapStore: u.target, key: "blobs/" + keys.last, failAt: 2, reads: 0}

	err := u.svc.restoreRegistryFiles(t.Context(), registryTry(1), keyInput(), checkedManifest{Manifest: manifest})
	if !errors.Is(err, errConnectionLost) || errors.Is(err, ErrCorrupt) {
		t.Fatalf("first attempt = %v, want the lost connection", err)
	}

	mustHoldRegistryFiles(t, live, map[string]string{keys.kept: "existing", keys.first: "first", keys.last: ""})

	checked := checkedManifest{Manifest: manifest}
	if err := u.svc.restoreRegistryFiles(t.Context(), registryTry(2), keyInput(), checked); err != nil {
		t.Fatalf("second attempt = %v", err)
	}

	mustHoldRegistryFiles(t, live, map[string]string{keys.kept: "existing", keys.first: "first", keys.last: "second"})

	if want := map[string]int{keys.first: 1, keys.last: 1}; !maps.Equal(live.puts, want) {
		t.Fatalf("writes = %v, want one of each absent file", live.puts)
	}
}

// mustHoldRegistryFiles fails t unless store holds each text of want under its
// key. An empty text is a key that store does not hold.
func mustHoldRegistryFiles(t *testing.T, store blob.Store, want map[string]string) {
	t.Helper()

	for key, text := range want {
		if got := storedText(t, store, key); got != text {
			t.Fatalf("file %s = %q, want %q", key, got, text)
		}
	}
}

// TestRegistryRestoreStopKeepsFiles cancels the context during the last attempt.
// A stop does not end the restore, so the complete file stays.
func TestRegistryRestoreStopKeepsFiles(t *testing.T) {
	t.Parallel()

	u, manifest, keys := registryRollbackSetup(t)
	u.svc.blobs = &failingRegistryBlobs{mapStore: u.blobs, failKey: keys.last}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	checks := 0
	u.live.onFence = func() {
		checks++
		if checks == 2 {
			cancel()
		}
	}

	err := u.svc.restoreRegistryFiles(
		ctx,
		registryTry(durable.DefaultMaxAttempts),
		keyInput(),
		checkedManifest{Manifest: manifest},
	)
	if !errors.Is(err, errRegistryWrite) || string(u.blobs.objects[keys.first]) != "first" {
		t.Fatalf("stopped attempt = %v with the files %v, want the complete file kept", err, u.blobs.objects)
	}
}

// TestRegistryRestoreDoneStepKeepsFiles finds during the last attempt that the
// step is done. The restore goes on, so the complete file stays, and the log does
// not name a failed restore.
func TestRegistryRestoreDoneStepKeepsFiles(t *testing.T) {
	t.Parallel()

	var log bytes.Buffer

	u, manifest, keys := registryRollbackSetup(t)
	u.svc.logger = slog.New(slog.NewTextHandler(&log, nil))

	checks := 0
	u.live.onFence = func() {
		// Only the second check fails, so that a wrong delete could go on.
		u.live.fenceErr = nil
		checks++
		if checks == 2 {
			u.live.fenceErr = durable.ErrStepDone
		}
	}

	err := u.svc.restoreRegistryFiles(
		t.Context(),
		registryTry(durable.DefaultMaxAttempts),
		keyInput(),
		checkedManifest{Manifest: manifest},
	)
	if !errors.Is(err, durable.ErrStepDone) || string(u.blobs.objects[keys.first]) != "first" {
		t.Fatalf("done step = %v with the files %v, want the complete file kept", err, u.blobs.objects)
	}

	if log.Len() != 0 {
		t.Fatalf("log = %q, want no line", log.String())
	}
}

// swallowBlobs is a live store that breaks its contract: it stores what it read
// before an error and reports success.
type swallowBlobs struct {
	*mapStore
}

func (s swallowBlobs) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	var data bytes.Buffer
	if _, err := io.Copy(&data, r); err != nil && !errors.Is(err, errConnectionLost) {
		return fmt.Errorf("read the object: %w", err)
	}

	return s.mapStore.Put(ctx, key, &data)
}

// TestRegistryRestoreRemovesAnIncompleteFile proves that an attempt that the
// runner tries again keeps complete files only.
func TestRegistryRestoreRemovesAnIncompleteFile(t *testing.T) {
	t.Parallel()

	u, manifest, keys := registryRollbackSetup(t)
	u.svc.blobs = swallowBlobs{u.blobs}
	u.svc.target = &brokenReads{mapStore: u.target, key: "blobs/" + keys.last, failAt: 2, reads: 0}

	err := u.svc.restoreRegistryFiles(t.Context(), registryTry(1), keyInput(), checkedManifest{Manifest: manifest})
	if !errors.Is(err, errConnectionLost) || u.blobs.puts[keys.last] != 1 {
		t.Fatalf("restore = %v with the writes %v, want the lost connection after one write", err, u.blobs.puts)
	}

	if _, ok := u.blobs.objects[keys.last]; ok || string(u.blobs.objects[keys.first]) != "first" {
		t.Fatalf("files = %v, want the complete files only", u.blobs.objects)
	}
}

// TestRegistryRestoreLogsTheFilesThatStay ends the restore in the second pass
// and in the first pass. When an earlier attempt ran, the log gives the count of
// the files that the live store held before this attempt.
func TestRegistryRestoreLogsTheFilesThatStay(t *testing.T) {
	t.Parallel()

	const line = "leaves registry files in the live store"

	tests := []struct {
		name    string
		attempt int
		// lost removes the last file from the backup, so that the first pass
		// ends the restore.
		lost bool
		want bool
	}{
		{name: "the last attempt", attempt: durable.DefaultMaxAttempts, lost: false, want: true},
		{name: "a missing file at the second attempt", attempt: 2, lost: true, want: true},
		{name: "a missing file at the first attempt", attempt: 1, lost: true, want: false},
		{name: "an attempt that the runner tries again", attempt: 2, lost: false, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var log bytes.Buffer

			u, manifest, keys := registryRollbackSetup(t)
			u.svc.logger = slog.New(slog.NewTextHandler(&log, nil))
			u.svc.blobs = &failingRegistryBlobs{mapStore: u.blobs, failKey: keys.last}

			if tc.lost {
				delete(u.target.objects, "blobs/"+keys.last)
			}

			err := u.svc.restoreRegistryFiles(
				t.Context(),
				registryTry(tc.attempt),
				keyInput(),
				checkedManifest{Manifest: manifest},
			)
			if err == nil {
				t.Fatal("restore = nil, want an error")
			}

			got := strings.Contains(log.String(), line) && strings.Contains(log.String(), "files_at_least=1")
			if got != tc.want {
				t.Fatalf("log = %q, want the count of the files that stay: %v", log.String(), tc.want)
			}

			if string(u.blobs.objects[keys.kept]) != "existing" {
				t.Fatal("the restore removed a file that it did not write")
			}
		})
	}
}

// TestRegistryRestoreNamesTheLiveFile proves that the stored text of a restore
// names a live file with other bytes as the cause, and not the backup.
func TestRegistryRestoreNamesTheLiveFile(t *testing.T) {
	t.Parallel()

	u, manifest, keys := registryRollbackSetup(t)
	u.blobs.objects[keys.last] = []byte("SECOND")

	err := u.svc.restoreRegistryFiles(t.Context(), registryTry(1), keyInput(), checkedManifest{Manifest: manifest})
	if err == nil {
		t.Fatal("restore = nil, want the live file as the cause")
	}

	text := stableRestoreText(err)
	if !strings.Contains(text, keys.last) || !strings.Contains(text, "Move the live file away") ||
		strings.Contains(text, ErrCorrupt.Error()) {
		t.Fatalf("stored text = %q, want the live file and the next step", text)
	}

	if !permanentRestoreError(err) {
		t.Fatalf("restore = %v, want an error that no retry follows", err)
	}
}
