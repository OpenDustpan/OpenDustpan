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

func TestHousekeepingInstall(t *testing.T) {
	t.Parallel()

	serverPurposes := installServerPurposes(t)
	if len(serverPurposes) != 7 {
		t.Fatalf("server housekeeping purposes = %d, want 7", len(serverPurposes))
	}

	t.Run("second open writes nothing", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "dustpan.db")
		s := openTestStore(t, path)
		beforeGrants := countHousekeepingGrants(t, s)
		beforeEntries := countServerAuditEntries(t, s)
		if err := s.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}

		s2, err := Open(t.Context(), path)
		if err != nil {
			t.Fatalf("reopen: %v", err)
		}
		t.Cleanup(func() { _ = s2.Close() })

		if got := countHousekeepingGrants(t, s2); got != beforeGrants {
			t.Fatalf("grants after reopen = %d, want %d", got, beforeGrants)
		}
		if got := countServerAuditEntries(t, s2); got != beforeEntries {
			t.Fatalf("server audit entries after reopen = %d, want %d", got, beforeEntries)
		}
	})

	t.Run("revoked grant is not written again", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "dustpan.db")
		s := openTestStore(t, path)
		var total int
		if err := s.conn.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM grants`).Scan(&total); err != nil {
			t.Fatalf("count all grants: %v", err)
		}
		if got := countHousekeepingGrants(t, s); got != len(serverPurposes) {
			roles := listGrantRoles(t, s)
			t.Fatalf("fresh grants = %d, want %d (total grants=%d marker=%v roles=%v)", got, len(serverPurposes), total, readInstallMarker(t, s), roles)
		}
		revokedID := seededHousekeepingGrantID(t, s, serverPurposes[0].InstallationRole())
		if _, err := s.conn.ExecContext(t.Context(), `UPDATE grants SET revoked_at_ms = ?, revoked_by = ? WHERE id = ?`, int64(1), "alice", revokedID); err != nil {
			t.Fatalf("revoke: %v", err)
		}
		before := countHousekeepingGrants(t, s)
		marker := readInstallMarker(t, s)
		if err := s.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}

		s2, err := Open(t.Context(), path)
		if err != nil {
			t.Fatalf("reopen: %v", err)
		}
		t.Cleanup(func() { _ = s2.Close() })

		var revokedBy string
		var revokedAt sql.NullInt64
		err = s2.conn.QueryRowContext(t.Context(), `SELECT revoked_by, revoked_at_ms FROM grants WHERE id = ?`, revokedID).Scan(&revokedBy, &revokedAt)
		if err != nil {
			t.Fatalf("select revoked grant: %v (marker before reopen=%v before grants=%d)", err, marker, before)
		}
		if !revokedAt.Valid || revokedAt.Int64 != 1 || revokedBy != "alice" {
			t.Fatalf("revoked grant changed: revoked_at=%v revoked_by=%q", revokedAt, revokedBy)
		}
		if got := countHousekeepingGrants(t, s2); got != len(serverPurposes) {
			t.Fatalf("grant count = %d, want %d (marker before reopen=%v before grants=%d)", got, len(serverPurposes), marker, before)
		}
	})

	t.Run("marker set and grants missing writes none", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "dustpan.db")
		s := openTestStore(t, path)
		if _, err := s.conn.ExecContext(t.Context(), `DELETE FROM grants WHERE role LIKE 'housekeeping-%'`); err != nil {
			t.Fatalf("delete grants: %v", err)
		}
		beforeEntries := countServerAuditEntries(t, s)
		if err := s.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}

		s2, err := Open(t.Context(), path)
		if err != nil {
			t.Fatalf("reopen: %v", err)
		}
		t.Cleanup(func() { _ = s2.Close() })

		if got := countHousekeepingGrants(t, s2); got != 0 {
			t.Fatalf("grants after reopen = %d, want 0", got)
		}
		if got := countServerAuditEntries(t, s2); got != beforeEntries {
			t.Fatalf("audit entries after reopen = %d, want %d", got, beforeEntries)
		}
	})

	t.Run("audit append failure rolls back", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "dustpan.db")
		s := openTestStore(t, path)
		if _, err := s.conn.ExecContext(t.Context(), `DELETE FROM audit_entries WHERE namespace = ?`, audit.ServerScope.String()); err != nil {
			t.Fatalf("delete audit entries: %v", err)
		}
		if _, err := s.conn.ExecContext(t.Context(), `DELETE FROM grants WHERE role LIKE 'housekeeping-%'`); err != nil {
			t.Fatalf("delete grants: %v", err)
		}
		if _, err := s.conn.ExecContext(t.Context(), `UPDATE installation SET housekeeping_installed_at_ms = NULL WHERE id = 1`); err != nil {
			t.Fatalf("clear marker: %v", err)
		}
		_, err := s.conn.ExecContext(t.Context(), `CREATE TRIGGER inject_audit_fault BEFORE INSERT ON audit_entries BEGIN SELECT RAISE(ABORT, 'injected fault'); END`)
		if err != nil {
			t.Fatalf("arm audit fault: %v", err)
		}

		err = s.installHousekeepingGrants(t.Context())
		if err == nil {
			t.Fatal("install succeeded, want error")
		}
		if !errors.Is(err, access.ErrHousekeepingInstall) {
			t.Fatalf("err = %v, want ErrHousekeepingInstall", err)
		}
		_, _ = s.conn.ExecContext(t.Context(), `DROP TRIGGER IF EXISTS inject_audit_fault`)

		if got := countHousekeepingGrants(t, s); got != 0 {
			t.Fatalf("grants after failure = %d, want 0", got)
		}
		var marker sql.NullInt64
		if err := s.conn.QueryRowContext(t.Context(), `SELECT housekeeping_installed_at_ms FROM installation WHERE id = 1`).Scan(&marker); err != nil {
			t.Fatalf("read marker: %v", err)
		}
		if marker.Valid {
			t.Fatalf("marker = %d, want NULL", marker.Int64)
		}
	})
}

func installServerPurposes(t *testing.T) []principal.HousekeepingPurpose {
	t.Helper()

	var out []principal.HousekeepingPurpose
	for _, p := range principal.HousekeepingPurposes() {
		if p.ActsOnInstallation() {
			out = append(out, p)
		}
	}
	return out
}

func countHousekeepingGrants(t *testing.T, s *Store) int {
	t.Helper()

	var n int
	err := s.conn.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM grants WHERE role LIKE 'housekeeping-%'`).Scan(&n)
	if err != nil {
		t.Fatalf("count grants: %v", err)
	}
	return n
}

func listGrantRoles(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.conn.QueryContext(t.Context(), `SELECT role FROM grants ORDER BY role`)
	if err != nil {
		t.Fatalf("list grant roles: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var role string
		if err := rows.Scan(&role); err != nil {
			t.Fatalf("scan role: %v", err)
		}
		out = append(out, role)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("roles rows: %v", err)
	}
	return out
}

func readInstallMarker(t *testing.T, s *Store) sql.NullInt64 {
	t.Helper()

	var v sql.NullInt64
	err := s.conn.QueryRowContext(t.Context(), `SELECT housekeeping_installed_at_ms FROM installation WHERE id = 1`).Scan(&v)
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
