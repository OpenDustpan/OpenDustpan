package postgres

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

			s := openChangeOrderStore(t)
			serviceclasstest.SeedTamper(t, classificationHarness(s))

			var want error
			if tc != pass {
				tamperStagedTrust(t, s, append(dropClassificationConstraints(), tc.Statement))

				want = backup.ErrCorrupt
			}

			for _, live := range []installation.Kind{installation.KindProduction, installation.KindDev} {
				err := checkStagedClassifications(t.Context(), s.pool, currentSchema(t, s), live)
				if !errors.Is(err, want) {
					t.Errorf("check on a %s installation = %v, want %v", live, err, want)
				}
			}
		})
	}
}

// dropClassificationConstraints returns the statements that remove each check of
// the two tables, so that a hostile row reaches the check of a restore.
func dropClassificationConstraints() []string {
	return []string{
		`ALTER TABLE service_classification_rules DROP CONSTRAINT service_classification_rules_id_check`,
		`ALTER TABLE service_classification_rules DROP CONSTRAINT service_classification_rules_revision_check`,
		`ALTER TABLE service_classification_rules
			DROP CONSTRAINT service_classification_rules_existing_principals_check`,
		`ALTER TABLE external_principals DROP CONSTRAINT external_principals_username_check`,
		`ALTER TABLE external_principals DROP CONSTRAINT external_principals_classification_check`,
		`ALTER TABLE external_principals DROP CONSTRAINT external_principals_principal_id_fkey`,
	}
}
