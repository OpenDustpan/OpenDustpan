package sqlite

import (
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/serviceclass/serviceclasstest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/installation"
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

			for _, live := range []installation.Kind{installation.KindProduction, installation.KindDev} {
				err := checkStagedClassifications(t.Context(), s.conn, live)
				if !errors.Is(err, want) {
					t.Errorf("check on a %s installation = %v, want %v", live, err, want)
				}
			}
		})
	}
}
