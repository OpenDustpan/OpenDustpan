package postgres

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestHousekeepingInstallWrites proves that a new store holds exactly one
// grant and one audit entry for each housekeeping purpose that acts on the
// installation.
func TestHousekeepingInstallWrites(t *testing.T) {
	t.Parallel()

	serverPurposes := installServerPurposesPG(t)

	s, _ := openHousekeepingStore(t)

	if got := countInstallationHousekeepingGrantsPG(t, s); got != len(serverPurposes) {
		t.Fatalf("installation housekeeping grants = %d, want %d", got, len(serverPurposes))
	}
	if got := countServerAuditEntriesPG(t, s); got != len(serverPurposes) {
		t.Fatalf("server audit entries = %d, want %d", got, len(serverPurposes))
	}

	roles := installationHousekeepingRolesPG(t, s)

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
// one database writes no grant and no entry.
func TestHousekeepingInstallSecondOpenWritesNothing(t *testing.T) {
	t.Parallel()

	serverPurposes := installServerPurposesPG(t)

	s, dsn := openHousekeepingStore(t)
	beforeGrants := countHousekeepingGrantsPG(t, s)
	beforeEntries := countServerAuditEntriesPG(t, s)
	closeHousekeepingStore(t, s)

	s2 := reopenHousekeepingStore(t, dsn)

	if got := countHousekeepingGrantsPG(t, s2); got != beforeGrants {
		t.Fatalf("grants after reopen = %d, want %d", got, beforeGrants)
	}
	if got := countServerAuditEntriesPG(t, s2); got != beforeEntries {
		t.Fatalf("server audit entries after reopen = %d, want %d", got, beforeEntries)
	}
	if got := countHousekeepingGrantsPG(t, s2); got != len(serverPurposes) {
		t.Fatalf("housekeeping grants after reopen = %d, want %d", got, len(serverPurposes))
	}
}

// TestHousekeepingInstallRevokedStaysRevoked proves that a grant that an
// operator revoked is not written again by a second Open.
func TestHousekeepingInstallRevokedStaysRevoked(t *testing.T) {
	t.Parallel()

	serverPurposes := installServerPurposesPG(t)

	s, dsn := openHousekeepingStore(t)
	revokedID := seededHousekeepingGrantIDPG(t, s, serverPurposes[0].InstallationRole())
	revokeGrantPG(t, s, revokedID, 1, "alice")
	closeHousekeepingStore(t, s)

	s2 := reopenHousekeepingStore(t, dsn)

	revokedBy, revokedAt := readGrantRevocationPG(t, s2, revokedID)
	if !revokedAt.Valid || revokedAt.Int64 != 1 || revokedBy != "alice" {
		t.Fatalf("revoked grant changed: revoked_at=%v revoked_by=%q", revokedAt, revokedBy)
	}
}

// TestHousekeepingInstallMarkerSetWritesNone proves that a store whose marker
// is set but whose grants are gone writes no grant and no entry on Open.
func TestHousekeepingInstallMarkerSetWritesNone(t *testing.T) {
	t.Parallel()

	serverPurposes := installServerPurposesPG(t)

	s, dsn := openHousekeepingStore(t)
	execHousekeepingSQL(t, s, `DELETE FROM grants WHERE role LIKE 'housekeeping-%'`)
	beforeEntries := countServerAuditEntriesPG(t, s)
	closeHousekeepingStore(t, s)

	s2 := reopenHousekeepingStore(t, dsn)

	if got := countHousekeepingGrantsPG(t, s2); got != 0 {
		t.Fatalf("grants after reopen = %d, want 0", got)
	}
	if got := countServerAuditEntriesPG(t, s2); got != beforeEntries {
		t.Fatalf("audit entries after reopen = %d, want %d", got, beforeEntries)
	}
	if n := len(serverPurposes); n == 0 {
		t.Fatal("no housekeeping purpose acts on the installation")
	}
}

// TestHousekeepingInstallRollback proves that a forced failure of the audit
// append rolls back the grants and the marker, and that the step reports
// ErrHousekeepingInstall.
func TestHousekeepingInstallRollback(t *testing.T) {
	t.Parallel()

	s, _ := openHousekeepingStore(t)
	execHousekeepingSQL(t, s, `DELETE FROM audit_entries WHERE namespace = $1`, audit.ServerScope.String())
	execHousekeepingSQL(t, s, `DELETE FROM grants WHERE role LIKE 'housekeeping-%'`)
	execHousekeepingSQL(t, s, `UPDATE installation SET housekeeping_installed_at_ms = NULL WHERE id = 1`)
	armHousekeepingAuditFault(t, s)

	err := s.installHousekeepingGrants(t.Context())
	if err == nil {
		t.Fatal("install succeeded, want error")
	}
	if !errors.Is(err, access.ErrHousekeepingInstall) {
		t.Fatalf("err = %v, want ErrHousekeepingInstall", err)
	}
	disarmHousekeepingAuditFault(t, s)

	if got := countHousekeepingGrantsPG(t, s); got != 0 {
		t.Fatalf("grants after failure = %d, want 0", got)
	}

	marker := readInstallMarkerPG(t, s)
	if marker.Valid {
		t.Fatalf("marker = %d, want NULL", marker.Int64)
	}
}

// TestHousekeepingInstallStepWithMarkerWritesNonePG calls the step directly
// with the marker set to a value: the conditional update changes no row and
// the step writes no grant and no entry.
func TestHousekeepingInstallStepWithMarkerWritesNonePG(t *testing.T) {
	t.Parallel()

	s, _ := openHousekeepingStore(t)

	execHousekeepingSQL(t, s, `UPDATE installation SET housekeeping_installed_at_ms = $1 WHERE id = 1`, int64(1234))
	beforeGrants := countHousekeepingGrantsPG(t, s)
	beforeEntries := countServerAuditEntriesPG(t, s)

	if err := s.installHousekeepingGrants(t.Context()); err != nil {
		t.Fatalf("install with the marker set: %v", err)
	}

	got := readInstallMarkerPG(t, s)
	if !got.Valid || got.Int64 != 1234 {
		t.Fatalf("marker after the step = %v, want 1234", got)
	}
	if got := countHousekeepingGrantsPG(t, s); got != beforeGrants {
		t.Fatalf("grants after the step = %d, want %d", got, beforeGrants)
	}
	if got := countServerAuditEntriesPG(t, s); got != beforeEntries {
		t.Fatalf("audit entries after the step = %d, want %d", got, beforeEntries)
	}
}

// TestHousekeepingInstallOpenFailsClosedPG proves that an Open whose install
// step fails returns the error that wraps ErrHousekeepingInstall and the
// server does not start.
func TestHousekeepingInstallOpenFailsClosedPG(t *testing.T) {
	t.Parallel()

	s, dsn := openHousekeepingStore(t)
	execHousekeepingSQL(t, s, `DELETE FROM audit_entries WHERE namespace = $1`, audit.ServerScope.String())
	execHousekeepingSQL(t, s, `DELETE FROM grants WHERE role LIKE 'housekeeping-%'`)
	execHousekeepingSQL(t, s, `UPDATE installation SET housekeeping_installed_at_ms = NULL WHERE id = 1`)
	armHousekeepingAuditFault(t, s)
	closeHousekeepingStore(t, s)

	if _, err := Open(t.Context(), dsn); !errors.Is(err, access.ErrHousekeepingInstall) {
		t.Fatalf("open with a failing install = %v, want ErrHousekeepingInstall", err)
	}
}

// TestHousekeepingInstallConcurrentOpens proves that two opens at the same
// time on one database write the grants of the install once, seven in total.
func TestHousekeepingInstallConcurrentOpens(t *testing.T) {
	t.Parallel()

	serverPurposes := installServerPurposesPG(t)

	s, dsn := openHousekeepingStore(t)
	execHousekeepingSQL(t, s, `DELETE FROM audit_entries WHERE namespace = $1`, audit.ServerScope.String())
	execHousekeepingSQL(t, s, `DELETE FROM grants WHERE role LIKE 'housekeeping-%'`)
	execHousekeepingSQL(t, s, `UPDATE installation SET housekeeping_installed_at_ms = NULL WHERE id = 1`)
	closeHousekeepingStore(t, s)

	stores := openConcurrently(t, dsn, 2)

	if got := countHousekeepingGrantsPG(t, stores[0]); got != len(serverPurposes) {
		t.Fatalf("grants after concurrent opens = %d, want %d", got, len(serverPurposes))
	}
	if got := countServerAuditEntriesPG(t, stores[0]); got != len(serverPurposes) {
		t.Fatalf("server audit entries after concurrent opens = %d, want %d", got, len(serverPurposes))
	}
}

// installServerPurposesPG answers the housekeeping purposes that act on the
// installation, and fails the test when there are none.
func installServerPurposesPG(t *testing.T) []principal.HousekeepingPurpose {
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

// openHousekeepingStore opens a store on a migrated database and answers it
// with its DSN. It skips the test when no database is set.
func openHousekeepingStore(t *testing.T) (*Store, string) {
	t.Helper()

	base := os.Getenv("DUSTPAN_TEST_POSTGRES_URL")
	if base == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run")
	}

	dsn := pgtest.MigratedURL(t, base)

	s := openStoreURL(t, dsn)

	return s, dsn
}

// openStoreURL opens a store on the database at dsn and closes it at the end
// of the test.
func openStoreURL(t *testing.T, dsn string) *Store {
	t.Helper()

	s, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(s.Close)

	return s
}

// reopenHousekeepingStore opens a second handle on the database at dsn and
// closes it at the end of the test.
func reopenHousekeepingStore(t *testing.T, dsn string) *Store {
	t.Helper()

	s, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}

	t.Cleanup(s.Close)

	return s
}

// openConcurrently opens n stores on one database at the same time, closes
// them at the end of the test, and fails the test when one open fails.
func openConcurrently(t *testing.T, dsn string, n int) []*Store {
	t.Helper()

	type opened struct {
		store *Store
		err   error
	}

	start := make(chan struct{})
	results := make(chan opened, n)

	var wg sync.WaitGroup

	for range n {
		wg.Go(func() {
			<-start

			store, err := Open(context.Background(), dsn)
			results <- opened{store: store, err: err}
		})
	}

	close(start)
	wg.Wait()

	stores := make([]*Store, 0, n)

	for range n {
		result := <-results
		if result.err != nil {
			t.Fatalf("open: %v", result.err)
		}

		stores = append(stores, result.store)
	}

	t.Cleanup(func() {
		for _, store := range stores {
			store.Close()
		}
	})

	return stores
}

// closeHousekeepingStore closes s.
func closeHousekeepingStore(t *testing.T, s *Store) {
	t.Helper()

	s.Close()
}

// execHousekeepingSQL runs the statement with args on the pool of s and fails
// the test on an error.
func execHousekeepingSQL(t *testing.T, s *Store, statement string, args ...any) {
	t.Helper()

	if _, err := s.pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("run %q: %v", statement, err)
	}
}

// revokeGrantPG revokes the grant id as alice at the time at, behind the back
// of the store.
func revokeGrantPG(t *testing.T, s *Store, id string, at int64, by string) {
	t.Helper()

	execHousekeepingSQL(t, s,
		`UPDATE grants SET revoked_at_ms = $1, revoked_by = $2 WHERE id = $3`, at, by, id)
}

// readGrantRevocationPG answers the revocation of the grant id.
func readGrantRevocationPG(t *testing.T, s *Store, id string) (string, sql.NullInt64) {
	t.Helper()

	var revokedBy string

	var revokedAt sql.NullInt64

	err := s.pool.QueryRow(t.Context(),
		`SELECT revoked_by, revoked_at_ms FROM grants WHERE id = $1`, id).Scan(&revokedBy, &revokedAt)
	if err != nil {
		t.Fatalf("select revoked grant: %v", err)
	}

	return revokedBy, revokedAt
}

func countHousekeepingGrantsPG(t *testing.T, s *Store) int {
	t.Helper()

	var n int

	err := s.pool.QueryRow(t.Context(), `SELECT COUNT(*) FROM grants WHERE role LIKE 'housekeeping-%'`).Scan(&n)
	if err != nil {
		t.Fatalf("count grants: %v", err)
	}

	return n
}

func countInstallationHousekeepingGrantsPG(t *testing.T, s *Store) int {
	t.Helper()

	var n int

	err := s.pool.QueryRow(
		t.Context(),
		`SELECT COUNT(*) FROM grants g JOIN principals p ON p.id = g.subject_id
		WHERE p.source = 'builtin' AND g.object = '@server'`,
	).Scan(&n)
	if err != nil {
		t.Fatalf("count installation grants: %v", err)
	}

	return n
}

func installationHousekeepingRolesPG(t *testing.T, s *Store) map[string]int {
	t.Helper()

	rows, err := s.pool.Query(
		t.Context(),
		`SELECT g.role FROM grants g JOIN principals p ON p.id = g.subject_id
		WHERE p.source = 'builtin' AND g.object = '@server'`,
	)
	if err != nil {
		t.Fatalf("list installation grant roles: %v", err)
	}

	defer rows.Close()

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

func countServerAuditEntriesPG(t *testing.T, s *Store) int {
	t.Helper()

	listing, err := s.List(t.Context(), audit.ServerScope, audit.Page{Size: 200, Before: 0})
	if err != nil {
		t.Fatalf("list server audit: %v", err)
	}

	return len(listing.Entries)
}

func seededHousekeepingGrantIDPG(t *testing.T, s *Store, role string) string {
	t.Helper()

	var id string

	err := s.pool.QueryRow(t.Context(),
		`SELECT id FROM grants WHERE role = $1 AND revoked_at_ms IS NULL`, role).Scan(&id)
	if err != nil {
		t.Fatalf("read grant: %v", err)
	}

	return id
}

// readInstallMarkerPG answers the install marker of s.
func readInstallMarkerPG(t *testing.T, s *Store) pgtype.Int8 {
	t.Helper()

	var marker pgtype.Int8

	err := s.pool.QueryRow(t.Context(),
		`SELECT housekeeping_installed_at_ms FROM installation WHERE id = 1`).Scan(&marker)
	if err != nil {
		t.Fatalf("read marker: %v", err)
	}

	return marker
}

func armHousekeepingAuditFault(t *testing.T, s *Store) {
	t.Helper()

	const arm = `CREATE FUNCTION hk_audit_fault() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'injected fault'; END $$;
		CREATE TRIGGER hk_audit_fault BEFORE INSERT ON audit_entries
		FOR EACH ROW EXECUTE FUNCTION hk_audit_fault()`

	execHousekeepingSQL(t, s, arm)
}

func disarmHousekeepingAuditFault(t *testing.T, s *Store) {
	t.Helper()

	execHousekeepingSQL(t, s,
		`DROP TRIGGER IF EXISTS hk_audit_fault ON audit_entries; DROP FUNCTION IF EXISTS hk_audit_fault()`)
}
