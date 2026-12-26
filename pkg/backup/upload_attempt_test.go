package backup_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// TestPlanUploadAttemptsAreEmptied proves that a restore does not bring back
// the reservation of an upload that ran before it.
func TestPlanUploadAttemptsAreEmptied(t *testing.T) {
	t.Parallel()

	const table = "plan_upload_attempts"

	if !slices.Contains(backup.EmptiedTables, table) {
		t.Errorf("a restore must empty %s", table)
	}

	for _, portable := range backup.PortableTables() {
		if portable.Table == table {
			t.Errorf("a backup must omit %s", table)
		}
	}
}
