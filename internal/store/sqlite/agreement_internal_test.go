package sqlite

import (
	"os"
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestRestoreKeepsAgreement proves that a restore keeps the live record of the
// signing keys, the admin tokens and the salt.
func TestRestoreKeepsAgreement(t *testing.T) {
	t.Parallel()

	s := openTestStore(t, filepath.Join(t.TempDir(), "dustpan.db"))

	storetest.CheckAgreementRestore(t, s, func() { stageExport(t, s) }, func() {
		if err := s.ApplyStaging(t.Context()); err != nil {
			t.Fatalf("apply the staged restore: %v", err)
		}
	})
}

// TestAgreementConstraints sends rows past every check of the store. The
// constraints of the tables refuse them alone.
func TestAgreementConstraints(t *testing.T) {
	t.Parallel()

	s := openTestStore(t, filepath.Join(t.TempDir(), "dustpan.db"))

	for _, tc := range storetest.AgreementRowCases() {
		if _, err := s.conn.ExecContext(t.Context(), tc.Insert); (err == nil) != tc.OK {
			t.Errorf("insert %s = %v, want success: %t", tc.Name, err, tc.OK)
		}
	}
}

// agreementGuide is the guide with the statements that repair the record.
const agreementGuide = "../../../docs/guides/several-instances.md"

// TestAgreementRepair damages the record in the database and repairs it with
// the statements of the guide.
func TestAgreementRepair(t *testing.T) {
	t.Parallel()

	guide, err := os.ReadFile(agreementGuide)
	if err != nil {
		t.Fatalf("read the guide: %v", err)
	}

	storetest.CheckAgreementGuide(t, string(guide), "")

	s := openTestStore(t, filepath.Join(t.TempDir(), "dustpan.db"))

	storetest.CheckAgreementRepair(t, s, "", func(statement string) {
		if _, err := s.conn.ExecContext(t.Context(), statement); err != nil {
			t.Fatalf("run %q: %v", statement, err)
		}
	})
}
