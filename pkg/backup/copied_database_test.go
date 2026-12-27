package backup_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
)

// errCopyExport ends the export of the copy.
var errCopyExport = errors.New("the export of the copy fails")

// TestCopiedDatabaseKeepsFinishedBackup gives one backup target to two
// databases that both hold the same waiting backup, as a copy of a database
// does that somebody made while the backup waited. The original finishes the
// backup. The copy then runs its own row of this backup. The backup of the
// original must stay complete.
func TestCopiedDatabaseKeepsFinishedBackup(t *testing.T) {
	t.Parallel()

	id := backup.ID("bkp-copied-database")
	original := newDurableSetup()

	copied := newDurableSetup()
	copied.target = original.target

	good := &stubExporter{sum: testSummary(), data: tableData, err: nil}
	originalService := original.service(t, good, original.reg.ops, 0, "original")
	startWorker(t, originalService)

	if err := originalService.Start(t.Context(), id); err != nil {
		t.Fatalf("start the backup of the original: %v", err)
	}

	waitRow(t, original.reg, id, backup.StateSucceeded)

	assertCompleteBackup(t, original.target, id)

	bad := &stubExporter{sum: testSummary(), data: tableData, err: errCopyExport}
	copyService := copied.service(t, bad, copied.reg.ops, 0, "copy")
	startWorker(t, copyService)

	if err := copyService.Start(t.Context(), id); err != nil {
		t.Fatalf("start the backup of the copy: %v", err)
	}

	failed := waitRow(t, copied.reg, id, backup.StateFailed)
	if !strings.Contains(failed.Error, backup.ErrFinishedElsewhere.Error()) {
		t.Fatalf("error of the backup of the copy = %q, want it to hold %q", failed.Error, backup.ErrFinishedElsewhere)
	}

	assertCompleteBackup(t, original.target, id)
}

// pointerFaultStore fails each read of a live pointer.
type pointerFaultStore struct {
	*memStore
}

func (p *pointerFaultStore) Get(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	if strings.HasSuffix(key.String(), "/live.json") {
		return nil, errTargetUnavailable
	}

	return p.memStore.Get(ctx, key)
}

// TestClearPartialRefusesAFinishedBackup sends the clear of the write step to
// a target that already holds a live pointer, or one that it cannot read. The
// files of the attempt stay in each case.
func TestClearPartialRefusesAFinishedBackup(t *testing.T) {
	t.Parallel()

	id := backup.ID("bkp-finished-elsewhere")
	manifest := "backups/" + id.String() + "/1/manifest.json"

	held := func(context.Context) error { return nil }

	for _, tc := range []struct {
		name    string
		pointer string
		fault   bool
		want    error
	}{
		{name: "the same attempt", pointer: `{"attempt":"1"}`, fault: false, want: backup.ErrFinishedElsewhere},
		{name: "another attempt", pointer: `{"attempt":"2"}`, fault: false, want: backup.ErrFinishedElsewhere},
		{name: "a pointer that does not parse", pointer: `{`, fault: false, want: backup.ErrFinishedElsewhere},
		{name: "a hostile attempt", pointer: `{"attempt":"../1"}`, fault: false, want: backup.ErrFinishedElsewhere},
		{name: "a failed read", pointer: `{"attempt":"1"}`, fault: true, want: errTargetUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			target := newMemStore()
			target.storeObject(t, manifest, []byte("{}"))
			target.storeObject(t, livePointerKeyOf(id), []byte(tc.pointer))

			var store blob.Store = target
			if tc.fault {
				store = &pointerFaultStore{memStore: target}
			}

			svc := backup.NewFencedServiceForTest(store, held)

			if err := svc.ClearPartialForTest(t.Context(), id, "1"); !errors.Is(err, tc.want) {
				t.Fatalf("clear = %v, want %v", err, tc.want)
			}

			if !target.has(manifest) {
				t.Fatal("the clear deleted the manifest of a finished backup")
			}
		})
	}
}
