package sqlite

import (
	"path/filepath"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/store/profilecarry"
)

// TestRestoreCopiesEveryRetractionColumn checks that the columns of a retraction
// that a restore copies are the columns of the table in the schema. A column
// that the list does not name would be lost at a restore.
func TestRestoreCopiesEveryRetractionColumn(t *testing.T) {
	t.Parallel()

	s := openTestStore(t, filepath.Join(t.TempDir(), "dustpan.db"))

	listed := profilecarry.Columns()
	slices.Sort(listed)

	if got := schemaColumns(t, s, "profile_retractions"); !slices.Equal(got, listed) {
		t.Errorf("columns of profile_retractions: the schema has %q, the restore copies %q", got, listed)
	}
}
