package stack_test

import (
	"bytes"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/stack"
)

// resourcesDoc returns a deployment with the entries as its resources.
func resourcesDoc(entries ...string) string {
	return `{"manifest":{},"resources":[` + strings.Join(entries, ",") + `]}`
}

// errFull is the error of a budget that has no room.
var errFull = errors.New("full")

// TestStoredState proves that StoredState reads one version, or the last saved
// state for the version 0, and serves the deployment that an export serves.
func TestStoredState(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)

	if _, err := f.svc.StoredState(t.Context(), f.ref, 0, nil); !errors.Is(err, stack.ErrNoState) {
		t.Errorf("state of a stack with none = %v, want ErrNoState", err)
	}

	s := f.started(t, stack.KindUpdate)
	in := checkpoint(1, envelope(`{"n":1}`))

	if err := f.svc.SaveCheckpoint(t.Context(), f.ref, s.Update.ID, s.Token, in); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.Complete(t.Context(), f.ref, s.Update.ID, s.Token, stack.StatusSucceeded); err != nil {
		t.Fatal(err)
	}

	finishVersion(t, f, `{"n":2}`)

	for version, want := range map[int64]string{1: `{"n":1}`, 2: `{"n":2}`, 0: `{"n":2}`} {
		if cp, err := f.svc.StoredState(t.Context(), f.ref, version, nil); err != nil || string(cp.Deployment) != want {
			t.Errorf("state of version %d = %s, %v, want %s", version, cp.Deployment, err, want)
		}
	}

	for _, version := range []int64{-1, 3} {
		if _, err := f.svc.StoredState(t.Context(), f.ref, version, nil); !errors.Is(err, stack.ErrNoState) {
			t.Errorf("state of version %d = %v, want ErrNoState", version, err)
		}
	}
}

// TestStoredStateReservesBeforeTheRead proves that the read asks for memory
// first, never for less than the deployment has, and stops on a refusal.
func TestStoredStateReservesBeforeTheRead(t *testing.T) {
	t.Parallel()

	const body = `{"n":1}`

	f := newUpdates(t)
	finishVersion(t, f, body)

	var got int64

	keep := func(n int64) error {
		got = n

		return nil
	}

	if _, err := f.svc.StoredState(t.Context(), f.ref, 0, keep); err != nil || got < int64(len(body)) {
		t.Errorf("reserved %d bytes, %v, want %d or more", got, err, len(body))
	}

	cp, err := f.svc.StoredState(t.Context(), f.ref, 0, func(int64) error { return errFull })
	if !errors.Is(err, errFull) || cp.Deployment != nil {
		t.Errorf("state with a full budget = %+v, %v, want the error of the budget", cp, err)
	}
}

// reservesOf returns the size of each reserve of a read of the last state.
func reservesOf(t *testing.T, f updatesFixture) []int64 {
	t.Helper()

	got := []int64{}

	_, err := f.svc.StoredState(t.Context(), f.ref, 0, func(n int64) error {
		got = append(got, n)

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return got
}

// TestStoredStateReservesWhatItHolds proves that a read reserves the stored bytes
// and the content, also for a state that compresses well, that a size that no save
// can have reserves the largest size, and that a size that is too small refuses the
// read, so that the read never holds more than its reserve.
func TestStoredStateReservesWhatItHolds(t *testing.T) {
	t.Parallel()

	const largest = 1024

	body := `{"n":"` + strings.Repeat("a", 900) + `"}`

	f := newUpdates(t)
	finishVersion(t, f, body)

	row, err := f.store.LatestCheckpoint(t.Context(), f.ref)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ size, want int64 }{
		{row.Size, row.BlobSize + int64(len(body))},
		{0, row.BlobSize + largest},
		{-1, row.BlobSize + largest},
		{1 << 40, row.BlobSize + largest},
	} {
		f.store.setLatestSize(f.ref, row.BlobSize, tc.size)

		if got := reservesOf(t, f); !slices.Equal(got, []int64{tc.want}) {
			t.Errorf("reserves with the size %d in the row = %v, want %d", tc.size, got, tc.want)
		}
	}

	for name, sizes := range map[string][2]int64{
		"content": {row.BlobSize, row.Size - 1}, "stored bytes": {row.BlobSize - 1, row.Size},
	} {
		f.store.setLatestSize(f.ref, sizes[0], sizes[1])

		cp, err := f.svc.StoredState(t.Context(), f.ref, 0, nil)
		if !errors.Is(err, stack.ErrCheckpointMismatch) || cp.Deployment != nil {
			t.Errorf("%s above the size in the row: %v, want ErrCheckpointMismatch", name, err)
		}
	}
}

// TestStoredStateLogsTheLostFile proves that the log names the key of a stored file
// that the server cannot read, so that an operator can put the file back, and that
// the error, which can reach the caller, does not name it.
func TestStoredStateLogsTheLostFile(t *testing.T) {
	t.Parallel()

	var log bytes.Buffer

	clk := newClock()
	blobs := newMemBlob(clk)

	f := newUpdatesWith(t, clk, blobs, slog.New(slog.NewTextHandler(&log, nil)))
	finishVersion(t, f, resourcesDoc(`{"urn":"urn:a"}`))

	row, err := f.store.LatestCheckpoint(t.Context(), f.ref)
	if err != nil {
		t.Fatal(err)
	}

	if err = blobs.Delete(t.Context(), row.BlobKey); err != nil {
		t.Fatal(err)
	}

	_, err = f.svc.StoredState(t.Context(), f.ref, 0, nil)
	if !errors.Is(err, stack.ErrCheckpointUnavailable) || strings.Contains(err.Error(), row.BlobKey.String()) {
		t.Errorf("read of a lost file = %v, want ErrCheckpointUnavailable without the key", err)
	}

	if !strings.Contains(log.String(), "blob_key="+row.BlobKey.String()) {
		t.Errorf("log = %q, want the key %s", log.String(), row.BlobKey)
	}
}

// TestStoredStateReservesTheEnvelope proves that a sequenced save reserves the
// memory of its envelope and of the deployment in it.
func TestStoredStateReservesTheEnvelope(t *testing.T) {
	t.Parallel()

	body := envelope(`{"n":1}`)

	f := newUpdates(t)
	s := f.started(t, stack.KindUpdate)

	if err := f.svc.SaveCheckpoint(t.Context(), f.ref, s.Update.ID, s.Token, checkpoint(1, body)); err != nil {
		t.Fatal(err)
	}

	row, err := f.store.LatestCheckpoint(t.Context(), f.ref)
	if err != nil {
		t.Fatal(err)
	}

	if got, want := reservesOf(t, f), []int64{row.BlobSize + 2*int64(len(body))}; !slices.Equal(got, want) {
		t.Errorf("reserves = %v, want %v", got, want)
	}
}

// TestCheckImportIsTheCheckOfTheImport proves that CheckImport refuses each
// input that an import refuses.
func TestCheckImportIsTheCheckOfTheImport(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)

	for _, body := range []string{``, `null`, `[]`, `{"resources":{}}`, `{"resources":[{}]}`, `{} {}`} {
		in := checkpoint(0, body)

		if err := f.svc.CheckImport(in); !errors.Is(err, stack.ErrInvalidUpdate) {
			t.Errorf("CheckImport(%q) = %v, want ErrInvalidUpdate", body, err)
		}

		if _, err := f.svc.Import(t.Context(), f.ref, "bob", in); !errors.Is(err, stack.ErrInvalidUpdate) {
			t.Errorf("Import(%q) = %v, want ErrInvalidUpdate", body, err)
		}
	}

	if err := f.svc.CheckImport(checkpoint(0, `{}`)); err != nil {
		t.Errorf("CheckImport({}) = %v, want nil", err)
	}
}

// TestImportExpecting proves that an import saves its state only over the state
// that the caller read. The refused import ends failed and frees the stack.
func TestImportExpecting(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)
	in := checkpoint(0, resourcesDoc(`{"urn":"urn:b"}`))

	finishVersion(t, f, resourcesDoc(`{"urn":"urn:a"}`))

	stored := blobKeysOf(t, f.blobs)

	done, err := f.svc.ImportExpecting(t.Context(), f.ref, "bob", in, "")
	if !errors.Is(err, stack.ErrStateChanged) || done.Status != stack.StatusFailed {
		t.Fatalf("import over another state = %s, %v, want a failed update and ErrStateChanged", done.Status, err)
	}

	if got := blobKeysOf(t, f.blobs); !slices.Equal(got, stored) {
		t.Errorf("blobs after a refused import = %q, want %q", got, stored)
	}

	checkRestoreExport(t, f, resourcesDoc(`{"urn":"urn:a"}`))
	checkLockFree(t, f)

	now, err := f.svc.StoredState(t.Context(), f.ref, 0, nil)
	if err != nil {
		t.Fatalf("read the current state: %v", err)
	}

	if done, err = f.svc.ImportExpecting(t.Context(), f.ref, "bob", in, stack.StateDigestOf(now.Digest)); err != nil {
		t.Fatalf("import over the state that the caller read = %s, %v", done.Status, err)
	}

	checkRestoreExport(t, f, string(in.Deployment))
}

// TestRestoreExpecting proves that a restore writes only the checkpoint and only
// over the state that the caller read.
func TestRestoreExpecting(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)
	finishVersion(t, f, resourcesDoc(`{"urn":"urn:a"}`))
	finishVersion(t, f, resourcesDoc(`{"urn":"urn:b"}`))

	source, err := f.svc.StoredState(t.Context(), f.ref, 1, nil)
	if err != nil {
		t.Fatal(err)
	}

	now, err := f.svc.StoredState(t.Context(), f.ref, 0, nil)
	if err != nil {
		t.Fatal(err)
	}

	current := stack.StateDigestOf(now.Digest)

	other := source
	other.Digest = now.Digest

	done, err := f.svc.RestoreExpecting(t.Context(), other, "bob", current, restoreTemplate(f.ref))
	if !errors.Is(err, stack.ErrStateChanged) || done.ID != "" {
		t.Errorf("restore of another checkpoint = %q, %v, want no update and ErrStateChanged", done.ID, err)
	}

	done, err = f.svc.RestoreExpecting(
		t.Context(), source, "bob", stack.StateDigestOf(source.Digest), restoreTemplate(f.ref),
	)
	if !errors.Is(err, stack.ErrStateChanged) || done.Status != stack.StatusFailed {
		t.Errorf("restore over another state = %s, %v, want a failed update and ErrStateChanged", done.Status, err)
	}

	checkRestoreExport(t, f, resourcesDoc(`{"urn":"urn:b"}`))
	checkLockFree(t, f)

	done, err = f.svc.RestoreExpecting(t.Context(), source, "bob", current, restoreTemplate(f.ref))
	if err != nil || done.RestoredFrom != 1 {
		t.Errorf("restore of what the caller read = version %d, %v, want version 1", done.RestoredFrom, err)
	}

	checkRestoreExport(t, f, resourcesDoc(`{"urn":"urn:a"}`))
}

// TestRestoreReadsItsSourceWithinTheReserve proves that the second read of the source
// stays in the reserve of the first one, when the stored size says less than the
// content holds.
func TestRestoreReadsItsSourceWithinTheReserve(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)
	finishVersion(t, f, resourcesDoc(`{"urn":"urn:a"}`))

	source, err := f.svc.StoredState(t.Context(), f.ref, 1, nil)
	if err != nil {
		t.Fatal(err)
	}

	row, err := f.store.LatestCheckpoint(t.Context(), f.ref)
	if err != nil {
		t.Fatal(err)
	}

	f.store.setLatestSize(f.ref, row.BlobSize, row.Size-1)

	done, err := f.svc.RestoreExpecting(
		t.Context(), source, "bob", stack.StateDigestOf(source.Digest), restoreTemplate(f.ref),
	)
	if !errors.Is(err, stack.ErrCheckpointMismatch) {
		t.Errorf("restore of a source above its size = %s, %v, want ErrCheckpointMismatch", done.Status, err)
	}
}
