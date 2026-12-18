package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestAppliedRestoreLeavesNoStagingFiles proves that a restore that stages,
// applies and discards its staging area leaves only the live database and
// its own sidecar files in the directory.
//
// Mutation: remove the call of removeFreeGuard after the rename in
// swapStaged. The guard file of the staged file then stays, and the test
// fails.
func TestAppliedRestoreLeavesNoStagingFiles(t *testing.T) {
	t.Parallel()

	ps, dir := stagedRestore(t)

	if err := ps.ApplyStaging(t.Context()); err != nil {
		t.Fatalf("apply staged backup: %v", err)
	}

	discardAndCheck(t, ps, dir)
}

// TestCheckOnlyRestoreLeavesNoStagingFiles proves the same for a restore
// that stages and discards its staging area with no apply.
//
// Mutation: remove the call of removeFreeGuard in removeSnapshotErr. The
// guard file of the staged file then stays, and the test fails.
func TestCheckOnlyRestoreLeavesNoStagingFiles(t *testing.T) {
	t.Parallel()

	ps, dir := stagedRestore(t)

	discardAndCheck(t, ps, dir)
}

// stagedRestore opens a store in a new directory, stages a portable backup of
// it, and returns the store and the directory.
//
//nolint:ireturn // The suite names the stage methods by this interface only.
func stagedRestore(t *testing.T) (storetest.PortableRestoreStore, string) {
	t.Helper()

	dir := t.TempDir()
	ctx := t.Context()

	s, err := sqlite.Open(ctx, filepath.Join(dir, "d.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	ps, ok := any(s).(storetest.PortableRestoreStore)
	if !ok {
		t.Fatal("the SQLite store does not export and stage the portable format")
	}

	files, sum, descs := storetest.PortableFiles(t, ps)

	_, err = ps.StagePortable(ctx, storetest.PortableOpener(files), sum, descs, storetest.StageAs(t, ps))
	if err != nil {
		t.Fatalf("stage portable backup: %v", err)
	}

	return ps, dir
}

// discardAndCheck discards the staging area of ps and fails t when a file
// other than the live database and its sidecars stays in dir.
func discardAndCheck(t *testing.T, ps storetest.PortableRestoreStore, dir string) {
	t.Helper()

	if err := ps.DiscardStaging(context.WithoutCancel(t.Context())); err != nil {
		t.Fatalf("discard staging: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read directory: %v", err)
	}

	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "d.db") || strings.Contains(e.Name(), ".stage") {
			t.Errorf("file %q stays after the restore", e.Name())
		}
	}
}
