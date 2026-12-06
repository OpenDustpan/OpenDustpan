package sqlite

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
)

// TestGuardBreakGlassGrantFailsClosedWhenTheGrantReadFails proves that the
// floor guard of a revoke does not run the change when it cannot read the
// grant. The queries run on a closed database, so the read fails with an
// error that is not "no rows". The guard must return an error and must not run
// the change. A guard that ran the change on any read error would end the
// grant without a count.
func TestGuardBreakGlassGrantFailsClosedWhenTheGrantReadFails(t *testing.T) {
	t.Parallel()

	s := openSeededKeepStore(t)

	closed, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	if err := closed.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}

	ran := false

	guarded := s.guardBreakGlassGrant(t.Context(), "grt-any", func(*db.Queries) error {
		ran = true

		return nil
	})

	got := guarded(db.New(closed))
	if got == nil {
		t.Fatal("guard on an unreadable grant = nil, want an error")
	}

	if errors.Is(got, sql.ErrNoRows) {
		t.Fatalf("guard error = %v, want a read error", got)
	}

	if ran {
		t.Fatal("the change ran although the grant could not be read: the guard failed open")
	}
}
