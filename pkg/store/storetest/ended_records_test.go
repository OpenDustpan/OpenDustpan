package storetest_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/store/endedrecords"
	"opendustpan.org/opendustpan/pkg/backup/backuptest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestEachCarryHasACase proves that a conformance suite proves each step that
// endedrecords.All names. Without it, a row could name a step that no swap
// runs.
func TestEachCarryHasACase(t *testing.T) {
	t.Parallel()

	proven := slices.Concat(storetest.CarriedEnds(), backuptest.CarriedEnds())
	slices.Sort(proven)

	want := make([]string, 0, len(proven))
	for _, step := range endedrecords.Steps() {
		want = append(want, string(step))
	}

	slices.Sort(want)

	if !slices.Equal(proven, want) {
		t.Fatalf("steps with a conformance case = %q, want each step once %q", proven, want)
	}
}
