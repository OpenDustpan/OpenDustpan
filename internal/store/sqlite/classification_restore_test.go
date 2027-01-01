package sqlite_test

import (
	"bytes"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// These statements seed one rule and one account of a sign-in provider, and
// classify the account. The kind and the classification are in two tables.
const (
	classificationRestoreRule = `INSERT INTO service_classification_rules
		(id, glob, existing_principals, owner_id, created_by, created_at_ms, updated_at_ms, revision)
		VALUES ('scr-a', 'svc-*', 'refuse', '', 'ana', 1, 1, 1)`
	classificationRestorePerson = `INSERT INTO principals (id, subject, kind, source, created_at_ms, updated_at_ms)
		VALUES ('prn-a', 'corp:a', 'person', 'oidc', 1, 1)`
	classificationRestoreValues = `INSERT INTO external_principals
		(principal_id, username, classification_rule_id, classified_at_ms, classified_by, owner_id)
		VALUES ('prn-a', 'svc-a', '', 0, '', '')`
	classificationRestoreMark = `UPDATE external_principals
		SET classification_rule_id = 'scr-a', classified_at_ms = 1, classified_by = 'system:sign-in'`
	classificationRestoreKind = `UPDATE principals SET kind = 'service' WHERE id = 'prn-a'`
)

// TestRestoreClassification proves that a restore with server:restore-access
// brings back the rules, the kind and the classification of the backup, and that
// a restore without it keeps the current ones.
func TestRestoreClassification(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		apply faRestoreApply
		name  string
		want  int
	}{
		{name: "with server:restore-access", apply: faApplyAll, want: 0},
		{name: "without server:restore-access", apply: faApplyKeepingAccess, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s, conn := faRestoreStore(t)
			faRestoreExec(t, conn, classificationRestorePerson)
			faRestoreExec(t, conn, classificationRestoreValues)

			// The rows change after the backup.
			restoreFirstAdministrator(t, s, tc.apply, func() {
				faRestoreExec(t, conn, classificationRestoreRule)
				faRestoreExec(t, conn, classificationRestoreMark)
				faRestoreExec(t, conn, classificationRestoreKind)
			})

			for name, query := range map[string]string{
				"rules":              `SELECT COUNT(*) FROM service_classification_rules`,
				"classifications":    `SELECT COUNT(*) FROM external_principals WHERE classification_rule_id = 'scr-a'`,
				"service principals": `SELECT COUNT(*) FROM principals WHERE id = 'prn-a' AND kind = 'service'`,
			} {
				var n int
				if err := sqlite.DB(s).QueryRowContext(t.Context(), query).Scan(&n); err != nil || n != tc.want {
					t.Errorf("%s after the restore = %d, %v; want %d", name, n, err, tc.want)
				}
			}
		})
	}
}

// TestRestoreRefusesClassifiedPerson stages a backup that classifies a person.
// The stage fails.
func TestRestoreRefusesClassifiedPerson(t *testing.T) {
	t.Parallel()

	s, conn := faRestoreStore(t)
	for _, statement := range []string{
		classificationRestoreRule, classificationRestorePerson, classificationRestoreValues, classificationRestoreMark,
	} {
		faRestoreExec(t, conn, statement)
	}

	sink := &faRestoreSink{files: map[string]*bytes.Buffer{}}

	sum, files, err := s.ExportPortable(t.Context(), sink.open)
	if err != nil {
		t.Fatalf("export: %v", err)
	}

	_, err = s.StagePortable(t.Context(), sink.read, backup.WantOf(sum), files, storetest.StageAs(t, s))
	if !errors.Is(err, backup.ErrCorrupt) {
		t.Errorf("stage = %v, want backup.ErrCorrupt", err)
	}
}
