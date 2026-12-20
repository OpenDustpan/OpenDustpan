package jobstore_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestSweepCursorFailsClosedWithoutARunnerThatKeepsIt shows that a store
// whose Runner keeps no place of the walk refuses both calls with
// job.ErrUnsupported: the sweep then stores no place and starts no walk.
func TestSweepCursorFailsClosedWithoutARunnerThatKeepsIt(t *testing.T) {
	t.Parallel()

	store := jobstore.New(rowsRunner{tx: nil}, idempotency.JobStartRetention())

	if place, err := store.ArtifactSweepCursor(t.Context()); !errors.Is(err, job.ErrUnsupported) || place != "" {
		t.Fatalf("ArtifactSweepCursor = %q, %v; want ErrUnsupported", place, err)
	}

	if err := store.SetArtifactSweepCursor(t.Context(), "job-1"); !errors.Is(err, job.ErrUnsupported) {
		t.Fatalf("SetArtifactSweepCursor = %v, want ErrUnsupported", err)
	}
}
