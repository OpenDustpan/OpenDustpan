package postgres

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/pkg/principal"
)

// restoredCheckPG is what the restore test checks the restored rows against.
type restoredCheckPG struct {
	purposes    []principal.HousekeepingPurpose
	revokedID   string
	revokedAt   int64
	wantCreator string
	wantCreated int64
}

// restoredGrantRowPG is one row of the restored grants table.
type restoredGrantRowPG struct {
	id, role, creator, revokedBy string
	created                      int64
	revoked                      pgtype.Int8
}

// TestRestoreKeepsHousekeepingRows proves that a restore into a live store
// replaces its seven live grants with the grants of the backup: seven grants,
// none twice, with the creator and time of the backup, and a grant that was
// revoked before the export stays revoked. An open after the restore writes
// nothing.
func TestRestoreKeepsHousekeepingRows(t *testing.T) {
	t.Parallel()

	s, dsn := openHousekeepingStore(t)
	ctx := t.Context()

	purposes := installServerPurposesPG(t)
	revokedID := seededHousekeepingGrantIDPG(t, s, purposes[0].InstallationRole())

	const revokedAt = int64(1_700_000_000_000)

	revokeGrantPG(t, s, revokedID, revokedAt, "alice")

	want := restoredCheckPG{
		purposes:    purposes,
		revokedID:   revokedID,
		revokedAt:   revokedAt,
		wantCreator: backupGrantCreatorPG(t, s, revokedID),
		wantCreated: backupGrantCreatedAtPG(t, s, revokedID),
	}

	markerBefore := readInstallMarkerPG(t, s)

	stageExport(t, s)
	mutateLiveGrantsPG(t, s, revokedID)

	if applyErr := s.ApplyStaging(ctx); applyErr != nil {
		t.Fatalf("apply the staged restore: %v", applyErr)
	}

	checkRestoredHousekeepingRowsPG(t, s, want)

	if got := readInstallMarkerPG(t, s); got != markerBefore {
		t.Fatalf("marker after restore = %v, want %v", got, markerBefore)
	}

	if got := countServerAuditEntriesPG(t, s); got != len(purposes) {
		t.Fatalf("server audit entries after restore = %d, want %d", got, len(purposes))
	}

	// An open after the restore writes nothing.
	s.Close()
	s2 := reopenHousekeepingStore(t, dsn)

	if got := countHousekeepingGrantsPG(t, s2); got != len(purposes) {
		t.Fatalf("grants after reopen = %d, want %d", got, len(purposes))
	}

	if got := countServerAuditEntriesPG(t, s2); got != len(purposes) {
		t.Fatalf("audit entries after reopen = %d, want %d", got, len(purposes))
	}
}

// backupGrantCreatorPG answers the creator of the live grant id.
func backupGrantCreatorPG(t *testing.T, s *Store, id string) string {
	t.Helper()

	var creator string

	err := s.pool.QueryRow(t.Context(), `SELECT created_by FROM grants WHERE id = $1`, id).Scan(&creator)
	if err != nil {
		t.Fatalf("read the creator of the backup grant: %v", err)
	}

	if creator != "@server" {
		t.Fatalf("backup grant creator = %q, want @server", creator)
	}

	return creator
}

// backupGrantCreatedAtPG answers the creation time of the live grant id.
func backupGrantCreatedAtPG(t *testing.T, s *Store, id string) int64 {
	t.Helper()

	var created int64

	err := s.pool.QueryRow(t.Context(), `SELECT created_at_ms FROM grants WHERE id = $1`, id).Scan(&created)
	if err != nil {
		t.Fatalf("read the creation time of the backup grant: %v", err)
	}

	return created
}

// mutateLiveGrantsPG changes the live grants behind the back of the store, so
// the restore must replace them: every housekeeping grant gets another creator
// and time, and the grant that the backup holds revoked gets unrevoked.
func mutateLiveGrantsPG(t *testing.T, s *Store, revokedID string) {
	t.Helper()

	execHousekeepingSQL(t, s,
		`UPDATE grants SET created_by = 'live', created_at_ms = 1 WHERE role LIKE 'housekeeping-%'`)
	execHousekeepingSQL(t, s,
		`UPDATE grants SET revoked_at_ms = NULL, revoked_by = '' WHERE id = $1`, revokedID)
}

// checkRestoredHousekeepingRowsPG checks the live grants after a restore.
func checkRestoredHousekeepingRowsPG(t *testing.T, s *Store, want restoredCheckPG) {
	t.Helper()

	if got := countHousekeepingGrantsPG(t, s); got != len(want.purposes) {
		t.Fatalf("grants after restore = %d, want %d", got, len(want.purposes))
	}

	rows, err := s.pool.Query(
		t.Context(),
		`SELECT id, role, created_by, created_at_ms, revoked_at_ms, revoked_by
		FROM grants WHERE role LIKE 'housekeeping-%'`,
	)
	if err != nil {
		t.Fatalf("read the restored grants: %v", err)
	}

	defer rows.Close()

	roles := map[string]int{}
	ids := map[string]int{}

	for rows.Next() {
		var row restoredGrantRowPG

		scanErr := rows.Scan(&row.id, &row.role, &row.creator, &row.created, &row.revoked, &row.revokedBy)
		if scanErr != nil {
			t.Fatalf("scan the restored grant: %v", scanErr)
		}

		roles[row.role]++
		ids[row.id]++

		checkRestoredGrantRowPG(t, row, want)
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		t.Fatalf("read the restored grants: %v", rowsErr)
	}

	if len(roles) != len(want.purposes) || len(ids) != len(want.purposes) {
		t.Fatalf("restored grants = %d roles and %d IDs, want %d", len(roles), len(ids), len(want.purposes))
	}

	checkRestoredRolesPG(t, want.purposes, roles)
}

// checkRestoredGrantRowPG checks one restored grant row against want.
func checkRestoredGrantRowPG(t *testing.T, row restoredGrantRowPG, want restoredCheckPG) {
	t.Helper()

	if row.creator != want.wantCreator {
		t.Errorf("restored grant %q creator = %q, want %q", row.id, row.creator, want.wantCreator)
	}

	if row.created != want.wantCreated {
		t.Errorf("restored grant %q created at %d, want %d", row.id, row.created, want.wantCreated)
	}

	if row.id != want.revokedID {
		return
	}

	if !row.revoked.Valid || row.revoked.Int64 != want.revokedAt || row.revokedBy != "alice" {
		t.Errorf("restored grant %q revoked at %v by %q, want %d by alice",
			row.id, row.revoked, row.revokedBy, want.revokedAt)
	}
}

// checkRestoredRolesPG checks that each purpose has exactly one restored
// grant.
func checkRestoredRolesPG(t *testing.T, purposes []principal.HousekeepingPurpose, roles map[string]int) {
	t.Helper()

	for _, purpose := range purposes {
		if roles[purpose.InstallationRole()] != 1 {
			t.Errorf("restored grants with role %q = %d, want 1",
				purpose.InstallationRole(), roles[purpose.InstallationRole()])
		}
	}
}
