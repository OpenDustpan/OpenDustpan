package sqlite

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestHousekeepingInstallWrites proves that a new store holds exactly one
// grant and one audit entry for each housekeeping purpose that acts on the
// installation.
func TestHousekeepingInstallWrites(t *testing.T) {
	t.Parallel()

	serverPurposes := installServerPurposes(t)

	s := openTestStore(t, filepath.Join(t.TempDir(), "dustpan.db"))

	if got := countInstallationHousekeepingGrants(t, s); got != len(serverPurposes) {
		t.Fatalf("installation housekeeping grants = %d, want %d", got, len(serverPurposes))
	}
	if got := countServerAuditEntries(t, s); got != len(serverPurposes) {
		t.Fatalf("server audit entries = %d, want %d", got, len(serverPurposes))
	}

	roles := installationHousekeepingRoles(t, s)

	for _, purpose := range serverPurposes {
		if roles[purpose.InstallationRole()] != 1 {
			t.Errorf("installation grants with role %q = %d, want 1",
				purpose.InstallationRole(), roles[purpose.InstallationRole()])
		}
	}

	if len(roles) != len(serverPurposes) {
		t.Fatalf("installation grant roles = %d, want %d: %v", len(roles), len(serverPurposes), roles)
	}
}

// TestHousekeepingInstallSecondOpenWritesNothing proves that a second Open of
// the same database writes no grant and no entry.
func TestHousekeepingInstallSecondOpenWritesNothing(t *testing.T) {
	t.Parallel()

	serverPurposes := installServerPurposes(t)

	path := filepath.Join(t.TempDir(), "dustpan.db")
	s := openTestStore(t, path)
	beforeGrants := countHousekeepingGrants(t, s)
	beforeEntries := countServerAuditEntries(t, s)
	closeStore(t, s)

	s2 := reopenTestStore(t, path)

	if got := countHousekeepingGrants(t, s2); got != beforeGrants {
		t.Fatalf("grants after reopen = %d, want %d", got, beforeGrants)
	}
	if got := countServerAuditEntries(t, s2); got != beforeEntries {
		t.Fatalf("server audit entries after reopen = %d, want %d", got, beforeEntries)
	}
	if got := countHousekeepingGrants(t, s2); got != len(serverPurposes) {
		t.Fatalf("housekeeping grants after reopen = %d, want %d", got, len(serverPurposes))
	}
}

// TestHousekeepingInstallRevokedStaysRevoked proves that a grant that an
// operator revoked is not written again by a second Open.
func TestHousekeepingInstallRevokedStaysRevoked(t *testing.T) {
	t.Parallel()

	serverPurposes := installServerPurposes(t)

	path := filepath.Join(t.TempDir(), "dustpan.db")
	s := openTestStore(t, path)
	revokedID := seededHousekeepingGrantID(t, s, serverPurposes[0].InstallationRole())
	revokeGrant(t, s, revokedID, 1, "alice")
	before := countHousekeepingGrants(t, s)
	closeStore(t, s)

	s2 := reopenTestStore(t, path)

	revokedBy, revokedAt := readGrantRevocation(t, s2, revokedID, before)
	if !revokedAt.Valid || revokedAt.Int64 != 1 || revokedBy != "alice" {
		t.Fatalf("revoked grant changed: revoked_at=%v revoked_by=%q", revokedAt, revokedBy)
	}
	if got := countHousekeepingGrants(t, s2); got != len(serverPurposes) {
		t.Fatalf("grant count = %d, want %d (before grants=%d)", got, len(serverPurposes), before)
	}
}

// TestHousekeepingInstallMarkerSetWritesNone proves that a store whose marker
// is set but whose grants are gone writes no grant and no entry on Open.
func TestHousekeepingInstallMarkerSetWritesNone(t *testing.T) {
	t.Parallel()

	serverPurposes := installServerPurposes(t)

	path := filepath.Join(t.TempDir(), "dustpan.db")
	s := openTestStore(t, path)
	execTestSQL(t, s, `DELETE FROM grants WHERE role LIKE 'housekeeping-%'`)
	beforeEntries := countServerAuditEntries(t, s)
	closeStore(t, s)

	s2 := reopenTestStore(t, path)

	if got := countHousekeepingGrants(t, s2); got != 0 {
		t.Fatalf("grants after reopen = %d, want 0", got)
	}
	if got := countServerAuditEntries(t, s2); got != beforeEntries {
		t.Fatalf("audit entries after reopen = %d, want %d", got, beforeEntries)
	}
	if n := len(serverPurposes); n == 0 {
		t.Fatal("no housekeeping purpose acts on the installation")
	}
}

// TestHousekeepingInstallRollback proves that a forced failure of the audit
// append rolls back the grants and the marker, and that Open reports
// ErrHousekeepingInstall.
func TestHousekeepingInstallRollback(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "dustpan.db")
	s := openTestStore(t, path)
	execTestSQL(t, s, `DELETE FROM audit_entries WHERE namespace = ?`, audit.ServerScope.String())
	execTestSQL(t, s, `DELETE FROM grants WHERE role LIKE 'housekeeping-%'`)
	execTestSQL(t, s, `UPDATE installation SET housekeeping_installed_at_ms = NULL WHERE id = 1`)
	armAuditFault(t, s)

	err := s.installHousekeepingGrants(t.Context())
	if err == nil {
		t.Fatal("install succeeded, want error")
	}
	if !errors.Is(err, access.ErrHousekeepingInstall) {
		t.Fatalf("err = %v, want ErrHousekeepingInstall", err)
	}
	disarmAuditFault(t, s)

	if got := countHousekeepingGrants(t, s); got != 0 {
		t.Fatalf("grants after failure = %d, want 0", got)
	}

	marker := readInstallMarker(t, s)
	if marker.Valid {
		t.Fatalf("marker = %d, want NULL", marker.Int64)
	}
}

// TestHousekeepingInstallStepWithMarkerWritesNone calls the step directly
// with the marker set to a value: the conditional update changes no row and
// the step writes no grant and no entry.
func TestHousekeepingInstallStepWithMarkerWritesNone(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "dustpan.db")
	s := openTestStore(t, path)

	execTestSQL(t, s, `UPDATE installation SET housekeeping_installed_at_ms = ? WHERE id = 1`, int64(1234))
	beforeGrants := countHousekeepingGrants(t, s)
	beforeEntries := countServerAuditEntries(t, s)

	if err := s.installHousekeepingGrants(t.Context()); err != nil {
		t.Fatalf("install with the marker set: %v", err)
	}

	if got := readInstallMarker(t, s); !got.Valid || got.Int64 != 1234 {
		t.Fatalf("marker after the step = %v, want 1234", got)
	}
	if got := countHousekeepingGrants(t, s); got != beforeGrants {
		t.Fatalf("grants after the step = %d, want %d", got, beforeGrants)
	}
	if got := countServerAuditEntries(t, s); got != beforeEntries {
		t.Fatalf("audit entries after the step = %d, want %d", got, beforeEntries)
	}
}

// TestHousekeepingInstallOpenFailsClosed proves that an Open whose install
// step fails returns the error that wraps ErrHousekeepingInstall and the
// server does not start.
func TestHousekeepingInstallOpenFailsClosed(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "dustpan.db")
	s := openTestStore(t, path)
	execTestSQL(t, s, `DELETE FROM audit_entries WHERE namespace = ?`, audit.ServerScope.String())
	execTestSQL(t, s, `DELETE FROM grants WHERE role LIKE 'housekeeping-%'`)
	execTestSQL(t, s, `UPDATE installation SET housekeeping_installed_at_ms = NULL WHERE id = 1`)
	armAuditFault(t, s)
	closeStore(t, s)

	if _, err := Open(t.Context(), path); !errors.Is(err, access.ErrHousekeepingInstall) {
		t.Fatalf("open with a failing install = %v, want ErrHousekeepingInstall", err)
	}
}

// installServerPurposes answers the housekeeping purposes that act on the
// installation, and fails the test when there are none.
func installServerPurposes(t *testing.T) []principal.HousekeepingPurpose {
	t.Helper()

	var out []principal.HousekeepingPurpose

	for _, p := range principal.HousekeepingPurposes() {
		if p.ActsOnInstallation() {
			out = append(out, p)
		}
	}

	if len(out) == 0 {
		t.Fatal("no housekeeping purpose acts on the installation")
	}

	return out
}

// reopenTestStore opens a second handle on the database at path and closes it
// at the end of the test.
func reopenTestStore(t *testing.T, path string) *Store {
	t.Helper()

	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Errorf("close reopened store: %v", closeErr)
		}
	})

	return s
}

// closeStore closes s and fails the test on an error.
func closeStore(t *testing.T, s *Store) {
	t.Helper()

	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// execTestSQL runs the statement with args on the connection of s and fails
// the test on an error.
func execTestSQL(t *testing.T, s *Store, statement string, args ...any) {
	t.Helper()

	if _, err := s.conn.ExecContext(t.Context(), statement, args...); err != nil {
		t.Fatalf("run %q: %v", statement, err)
	}
}

// revokeGrant revokes the grant id as alice at the time at, behind the back of
// the store.
func revokeGrant(t *testing.T, s *Store, id string, at int64, by string) {
	t.Helper()

	_, err := s.conn.ExecContext(t.Context(),
		`UPDATE grants SET revoked_at_ms = ?, revoked_by = ? WHERE id = ?`, at, by, id)
	if err != nil {
		t.Fatalf("revoke: %v", err)
	}
}

// readGrantRevocation answers the revocation of the grant id, and fails the
// test with context when the read fails.
func readGrantRevocation(t *testing.T, s *Store, id string, before int) (string, sql.NullInt64) {
	t.Helper()

	var revokedBy string

	var revokedAt sql.NullInt64

	err := s.conn.QueryRowContext(t.Context(),
		`SELECT revoked_by, revoked_at_ms FROM grants WHERE id = ?`, id).Scan(&revokedBy, &revokedAt)
	if err != nil {
		t.Fatalf("select revoked grant: %v (before grants=%d)", err, before)
	}

	return revokedBy, revokedAt
}

// armAuditFault makes the next insert into audit_entries fail.
func armAuditFault(t *testing.T, s *Store) {
	t.Helper()

	_, err := s.conn.ExecContext(t.Context(),
		`CREATE TRIGGER inject_audit_fault BEFORE INSERT ON audit_entries
		BEGIN SELECT RAISE(ABORT, 'injected fault'); END`)
	if err != nil {
		t.Fatalf("arm audit fault: %v", err)
	}
}

// disarmAuditFault removes the fault that armAuditFault armed.
func disarmAuditFault(t *testing.T, s *Store) {
	t.Helper()

	if _, err := s.conn.ExecContext(t.Context(), `DROP TRIGGER IF EXISTS inject_audit_fault`); err != nil {
		t.Fatalf("disarm audit fault: %v", err)
	}
}

func countHousekeepingGrants(t *testing.T, s *Store) int {
	t.Helper()

	var n int

	err := s.conn.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM grants WHERE role LIKE 'housekeeping-%'`).Scan(&n)
	if err != nil {
		t.Fatalf("count grants: %v", err)
	}

	return n
}

func countInstallationHousekeepingGrants(t *testing.T, s *Store) int {
	t.Helper()

	var n int

	err := s.conn.QueryRowContext(
		t.Context(),
		`SELECT COUNT(*) FROM grants g JOIN principals p ON p.id = g.subject_id
		WHERE p.source = 'builtin' AND g.object = '@server'`,
	).Scan(&n)
	if err != nil {
		t.Fatalf("count installation grants: %v", err)
	}

	return n
}

func installationHousekeepingRoles(t *testing.T, s *Store) map[string]int {
	t.Helper()

	rows, err := s.conn.QueryContext(
		t.Context(),
		`SELECT g.role FROM grants g JOIN principals p ON p.id = g.subject_id
		WHERE p.source = 'builtin' AND g.object = '@server'`,
	)
	if err != nil {
		t.Fatalf("list installation grant roles: %v", err)
	}

	return scanGrantRoles(t, rows)
}

// scanGrantRoles reads the role column of rows into a count per role, and
// closes rows.
func scanGrantRoles(t *testing.T, rows *sql.Rows) map[string]int {
	t.Helper()

	defer func() {
		if err := rows.Close(); err != nil {
			t.Errorf("close roles rows: %v", err)
		}
	}()

	roles := map[string]int{}

	for rows.Next() {
		var role string
		if err := rows.Scan(&role); err != nil {
			t.Fatalf("scan installation grant role: %v", err)
		}
		roles[role]++
	}

	if err := rows.Err(); err != nil {
		t.Fatalf("installation grant roles rows: %v", err)
	}

	return roles
}

func readInstallMarker(t *testing.T, s *Store) sql.NullInt64 {
	t.Helper()

	var v sql.NullInt64

	err := s.conn.QueryRowContext(t.Context(),
		`SELECT housekeeping_installed_at_ms FROM installation WHERE id = 1`).Scan(&v)
	if err != nil {
		t.Fatalf("read marker: %v", err)
	}

	return v
}

func countServerAuditEntries(t *testing.T, s *Store) int {
	t.Helper()

	listing, err := s.List(t.Context(), audit.ServerScope, audit.Page{Size: 200, Before: 0})
	if err != nil {
		t.Fatalf("list server audit: %v", err)
	}

	return len(listing.Entries)
}
