package postgres

import (
	"strings"
	"testing"
)

// TestTempAdminsRefuseAPrincipalThatDoesNotExist proves that the schema holds
// a temporary administrator only for a principal that exists. Remove the
// foreign key from the baseline and the insert of the dangling row passes,
// so this test fails.
func TestTempAdminsRefuseAPrincipalThatDoesNotExist(t *testing.T) {
	t.Parallel()

	s := openUnmanagedScansInternalStore(t)

	_, err := s.pool.Exec(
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
