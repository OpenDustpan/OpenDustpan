package postgres

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

func TestHousekeepingInstall(t *testing.T) {
	t.Parallel()

	serverPurposes := installServerPurposesPG(t)
	if len(serverPurposes) != 7 {
		t.Fatalf("server housekeeping purposes = %d, want 7", len(serverPurposes))
	}

	t.Run("second open writes nothing", func(t *testing.T) {
		t.Parallel()

		s, dsn := openHousekeepingStore(t)
		beforeGrants := countHousekeepingGrantsPG(t, s)
		beforeEntries := countServerAuditEntriesPG(t, s)
		s.Close()

		s2, err := Open(context.Background(), dsn)
		if err != nil {
			t.Fatalf("reopen: %v", err)
		}
		t.Cleanup(s2.Close)

		if got := countHousekeepingGrantsPG(t, s2); got != beforeGrants {
			t.Fatalf("grants after reopen = %d, want %d", got, beforeGrants)
		}
		if got := countServerAuditEntriesPG(t, s2); got != beforeEntries {
			t.Fatalf("server audit entries after reopen = %d, want %d", got, beforeEntries)
		}
	})

	t.Run("revoked grant is not written again", func(t *testing.T) {
		t.Parallel()

		s, dsn := openHousekeepingStore(t)
		revokedID := seededHousekeepingGrantIDPG(t, s, serverPurposes[0].InstallationRole())
		if _, err := s.pool.Exec(context.Background(), `UPDATE grants SET revoked_at_ms = $1, revoked_by = $2 WHERE id = $3`, int64(1), "alice", revokedID); err != nil {
			t.Fatalf("revoke: %v", err)
		}
		s.Close()

		s2, err := Open(context.Background(), dsn)
		if err != nil {
			t.Fatalf("reopen: %v", err)
		}
		t.Cleanup(s2.Close)

		var revokedBy string
		var revokedAt sql.NullInt64
		err = s2.pool.QueryRow(context.Background(), `SELECT revoked_by, revoked_at_ms FROM grants WHERE id = $1`, revokedID).Scan(&revokedBy, &revokedAt)
		if err != nil {
			t.Fatalf("select revoked grant: %v", err)
		}
		if !revokedAt.Valid || revokedAt.Int64 != 1 || revokedBy != "alice" {
			t.Fatalf("revoked grant changed: revoked_at=%v revoked_by=%q", revokedAt, revokedBy)
		}
	})

	t.Run("marker set and grants missing writes none", func(t *testing.T) {
		t.Parallel()

		s, dsn := openHousekeepingStore(t)
		if _, err := s.pool.Exec(context.Background(), `DELETE FROM grants WHERE role LIKE 'housekeeping:%'`); err != nil {
			t.Fatalf("delete grants: %v", err)
		}
		beforeEntries := countServerAuditEntriesPG(t, s)
		s.Close()

		s2, err := Open(context.Background(), dsn)
		if err != nil {
			t.Fatalf("reopen: %v", err)
		}
		t.Cleanup(s2.Close)

		if got := countHousekeepingGrantsPG(t, s2); got != 0 {
			t.Fatalf("grants after reopen = %d, want 0", got)
		}
		if got := countServerAuditEntriesPG(t, s2); got != beforeEntries {
			t.Fatalf("audit entries after reopen = %d, want %d", got, beforeEntries)
		}
	})

	t.Run("audit append failure rolls back", func(t *testing.T) {
		t.Parallel()

		s, _ := openHousekeepingStore(t)
		if _, err := s.pool.Exec(context.Background(), `DELETE FROM audit_entries WHERE scope = $1`, audit.ServerScope.String()); err != nil {
			t.Fatalf("delete audit entries: %v", err)
		}
		if _, err := s.pool.Exec(context.Background(), `DELETE FROM grants WHERE role LIKE 'housekeeping:%'`); err != nil {
			t.Fatalf("delete grants: %v", err)
		}
		if _, err := s.pool.Exec(context.Background(), `UPDATE installation SET housekeeping_installed_at_ms = NULL WHERE id = 1`); err != nil {
			t.Fatalf("clear marker: %v", err)
		}
		armHousekeepingAuditFault(t, s)

		err := s.installHousekeepingGrants(context.Background())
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
		var marker pgtype.Int8
		if err := s.pool.QueryRow(context.Background(), `SELECT housekeeping_installed_at_ms FROM installation WHERE id = 1`).Scan(&marker); err != nil {
			t.Fatalf("read marker: %v", err)
		}
		if marker.Valid {
			t.Fatalf("marker = %d, want NULL", marker.Int64)
		}
	})
}

func installServerPurposesPG(t *testing.T) []principal.HousekeepingPurpose {
	t.Helper()

	var out []principal.HousekeepingPurpose
	for _, p := range principal.HousekeepingPurposes() {
		if p.ActsOnInstallation() {
			out = append(out, p)
		}
	}
	return out
}

func openHousekeepingStore(t *testing.T) (*Store, string) {
	t.Helper()

	base := os.Getenv("DUSTPAN_TEST_POSTGRES_URL")
	if base == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run")
	}
	dsn := pgtest.MigratedURL(t, base)
	s, err := Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(s.Close)
	return s, dsn
}

func countHousekeepingGrantsPG(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM grants WHERE role LIKE 'housekeeping:%'`).Scan(&n); err != nil {
		t.Fatalf("count grants: %v", err)
	}
	return n
}

func countServerAuditEntriesPG(t *testing.T, s *Store) int {
	t.Helper()
	listing, err := s.List(context.Background(), audit.ServerScope, audit.Page{Size: 200, Before: 0})
	if err != nil {
		t.Fatalf("list server audit: %v", err)
	}
	return len(listing.Entries)
}

func seededHousekeepingGrantIDPG(t *testing.T, s *Store, role string) string {
	t.Helper()
	var id string
	err := s.pool.QueryRow(context.Background(), `SELECT id FROM grants WHERE role = $1 AND revoked_at_ms IS NULL`, role).Scan(&id)
	if err != nil {
		t.Fatalf("read grant: %v", err)
	}
	return id
}

func armHousekeepingAuditFault(t *testing.T, s *Store) {
	t.Helper()
	const arm = `CREATE FUNCTION hk_audit_fault() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'injected fault'; END $$;
		CREATE TRIGGER hk_audit_fault BEFORE INSERT ON audit_entries
		FOR EACH ROW EXECUTE FUNCTION hk_audit_fault()`
	if _, err := s.pool.Exec(context.Background(), arm); err != nil {
		t.Fatalf("arm audit fault: %v", err)
	}
}

func disarmHousekeepingAuditFault(t *testing.T, s *Store) {
	t.Helper()
	_, _ = s.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS hk_audit_fault ON audit_entries; DROP FUNCTION IF EXISTS hk_audit_fault()`)
}
