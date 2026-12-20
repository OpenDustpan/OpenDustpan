//go:build e2e

package e2e_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	pulumiapi "opendustpan.org/opendustpan/internal/api/pulumi"
)

// journalMatrixHoldsRange reports whether the list holds the oldest and the
// newest version of the verified range.
func journalMatrixHoldsRange(list []string, verified pulumiapi.VerifiedRange) bool {
	return slices.Contains(list, verified.Oldest) && slices.Contains(list, verified.Newest)
}

// TestJournalMatrixCoversGateBounds checks that the journal label of the
// Pulumi tool holds both ends of the range that the journaling gate lets
// through, so the journal tests run the oldest and the newest verified CLI.
func TestJournalMatrixCoversGateBounds(t *testing.T) {
	t.Parallel()

	verified := pulumiapi.VerifiedJournalCLIRange()
	list := e2e.ExpandVersions(e2e.Pulumi(), e2e.Journal)

	if !journalMatrixHoldsRange(list, verified) {
		t.Fatalf("journal label lists %v, want both %s and %s", list, verified.Oldest, verified.Newest)
	}

	// Negative control: a list without the newest value must fail.
	withoutNewest := slices.DeleteFunc(slices.Clone(list), func(v string) bool { return v == verified.Newest })
	if journalMatrixHoldsRange(withoutNewest, verified) {
		t.Fatalf("list %v without %s passes the range check", withoutNewest, verified.Newest)
	}
}
