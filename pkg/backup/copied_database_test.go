package backup_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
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

	waitRow(t, copied.reg, id, backup.StateFailed)

	assertCompleteBackup(t, original.target, id)
}
