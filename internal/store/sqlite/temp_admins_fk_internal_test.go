package sqlite

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// TestTempAdminsRefuseAPrincipalThatDoesNotExist proves that the schema holds
// a temporary administrator only for a principal that exists. Remove the
// foreign key from the baseline and the insert of the dangling row passes,
// so this test fails.
func TestTempAdminsRefuseAPrincipalThatDoesNotExist(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)

	err := s.ExecForTest(
		t.Context(),
		`INSERT INTO temp_admins (principal_id, subject, expires_at_ms, created_at_ms, created_by, reason)
		 VALUES ('prn-gone', 'user:gone', 2, 1, 'user:host', 'test')`,
	)
	if err == nil {
		t.Fatal("insert of a temp_admins row of a principal that does not exist: got nil, want a foreign key failure")
	}

	if !strings.Contains(strings.ToLower(err.Error()), "foreign key") {
		t.Fatalf("insert of a dangling temp_admins row = %v, want a foreign key failure", err)
	}
}

// TestStagedBackupRefusesADanglingTempAdmin proves that the restore check of
// the staged database refuses a backup with a temp_admins row whose principal
// is not in the backup. Remove the foreign key from the baseline and the
// check passes, so this test fails.
func TestStagedBackupRefusesADanglingTempAdmin(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)

	execWithoutForeignKeys(
		t, s,
		`INSERT INTO temp_admins (principal_id, subject, expires_at_ms, created_at_ms, created_by, reason)
		 VALUES ('prn-gone', 'user:gone', 2, 1, 'user:host', 'test')`,
	)

	err := checkForeignKeys(t.Context(), s.conn)
	if err == nil {
		t.Fatal("check of a dangling temp_admins row: got nil, want ErrCorrupt")
	}

	if !errors.Is(err, backup.ErrCorrupt) || !strings.Contains(err.Error(), "temp_admins") {
		t.Fatalf("check of a dangling temp_admins row = %v, want ErrCorrupt that names temp_admins", err)
	}
}
