package sqlite

import (
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/serviceclass/serviceclasstest"
	"opendustpan.org/opendustpan/pkg/backup"
)

// TestCheckStagedClassifications proves the check of a restore: the rows that
// the store wrote pass, and each hostile row gives backup.ErrCorrupt.
func TestCheckStagedClassifications(t *testing.T) {
	t.Parallel()

	pass := serviceclasstest.Tamper{Name: "the rows that the store wrote", Statement: ""}

	for _, tc := range slices.Concat(
		[]serviceclasstest.Tamper{pass}, serviceclasstest.UncheckedTampers(), serviceclasstest.CheckedTampers(),
	) {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			s := openInternalTemplated(t)
			serviceclasstest.SeedTamper(t, classificationHarness(s))

			var want error
			if tc != pass {
				tamperTrustStage(t, s, tc.Statement)

				want = backup.ErrCorrupt
			}

			if err := checkStagedClassifications(t.Context(), s.conn); !errors.Is(err, want) {
				t.Fatalf("check = %v, want %v", err, want)
			}
		})
	}
}
