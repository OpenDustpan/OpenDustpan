package postgres

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/store/profilecarry"
)

// TestRestoreCopiesEveryRetractionColumn checks that the columns of a retraction
// that a restore copies are the columns of the table in the schema. A column
// that the list does not name would be lost at a restore.
func TestRestoreCopiesEveryRetractionColumn(t *testing.T) {
	t.Parallel()

	s := openStoreURL(t, testPostgresURL(t))

	got := keptPairs(t, s, `SELECT column_name::text, '' FROM information_schema.columns
WHERE table_schema = current_schema() AND table_name = $1`, "profile_retractions",
		func(name, _ string) string { return name })
	listed := profilecarry.Columns()

	slices.Sort(got)
	slices.Sort(listed)

	if !slices.Equal(got, listed) {
		t.Errorf("columns of profile_retractions: the schema has %q, the restore copies %q", got, listed)
	}
}
