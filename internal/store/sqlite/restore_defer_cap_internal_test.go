package sqlite

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/backup"
)

// insertDeferRestore stores a restore row in the state given, with the count
// of cleanup waits given, and returns its ID.
func insertDeferRestore(t *testing.T, s *Store, state string, deferrals int) backup.RestoreID {
	t.Helper()

	id := backup.RestoreID(ident.NewID("rst-"))
	at := time.Date(2026, time.December, 18, 9, 0, 0, 0, time.UTC)

	_, err := s.conn.ExecContext(t.Context(),
		`INSERT INTO restores (id, state, backup_id, started_at_ms, cleanup_deferrals) VALUES (?, ?, ?, ?, ?)`,
		id.String(), state, ident.NewID("bkp-"), at.UnixMilli(), deferrals)
	if err != nil {
		t.Fatalf("insert the %s restore: %v", state, err)
	}

	return id
}

// TestDeferRestoreCleanupQueryCapsCount calls the generated query directly
// on an applying restore at MaxCleanupDeferrals, past the early return of
// countCleanupWait, and expects the SQL cap to keep the count there.
func TestDeferRestoreCleanupQueryCapsCount(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s := openTestStore(t, filepath.Join(t.TempDir(), "dustpan.db"))
	id := insertDeferRestore(t, s, "applying", backup.MaxCleanupDeferrals)
	q := s.queries

	next, err := q.DeferRestoreCleanup(ctx, db.DeferRestoreCleanupParams{
		MaxDeferrals: backup.MaxCleanupDeferrals,
		Wait:         "wait",
		ID:           id.String(),
	})
	if err != nil {
		t.Fatalf("DeferRestoreCleanup: %v", err)
	}

	if next != backup.MaxCleanupDeferrals {
		t.Fatalf("DeferRestoreCleanup = %d, want %d", next, backup.MaxCleanupDeferrals)
	}

	row, err := q.GetRestore(ctx, id.String())
	if err != nil {
		t.Fatalf("GetRestore: %v", err)
	}

	if row.CleanupDeferrals != backup.MaxCleanupDeferrals {
		t.Fatalf("stored count = %d, want %d", row.CleanupDeferrals, backup.MaxCleanupDeferrals)
	}
}

// TestDeferCleanupRowRefusesRestoreNotApplying runs the update of a cleanup
// wait on restores that are not applying, as when the state changes after
// the read of countCleanupWait, and expects ErrRestoreNotRunning, not a
// driver error.
func TestDeferCleanupRowRefusesRestoreNotApplying(t *testing.T) {
	t.Parallel()

	s := openTestStore(t, filepath.Join(t.TempDir(), "dustpan.db"))
	q := s.queries

	for _, state := range []string{"checking", "failed"} {
		id := insertDeferRestore(t, s, state, 0)

		_, err := deferCleanupRow(t.Context(), q, id, "wait")
		if !errors.Is(err, backup.ErrRestoreNotRunning) {
			t.Fatalf("deferCleanupRow of a %s restore: error = %v, want ErrRestoreNotRunning", state, err)
		}
	}

	missing := backup.RestoreID(ident.NewID("rst-"))
	if _, err := deferCleanupRow(t.Context(), q, missing, "wait"); !errors.Is(err, backup.ErrRestoreNotRunning) {
		t.Fatalf("deferCleanupRow of a missing restore: error = %v, want ErrRestoreNotRunning", err)
	}
}
