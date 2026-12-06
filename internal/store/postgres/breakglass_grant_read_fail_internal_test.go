package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
)

var errReadFailed = errors.New("read failed")

// failingRow is a row whose scan fails with an error that is not "no rows".
type failingRow struct{}

func (failingRow) Scan(...any) error { return errReadFailed }

// failingDBTX answers each query with a failing row. It needs no database.
type failingDBTX struct{}

func (failingDBTX) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errReadFailed
}

func (failingDBTX) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errReadFailed
}

func (failingDBTX) QueryRow(context.Context, string, ...any) pgx.Row { return failingRow{} }

// TestGuardBreakGlassGrantFailsClosedWhenTheGrantReadFails proves that the
// floor guard of a revoke does not run the change when it cannot read the
// grant. The read fails with an error that is not "no rows". The guard must
// return an error and must not run the change. A guard that ran the change on
// any read error would end the grant without a count.
func TestGuardBreakGlassGrantFailsClosedWhenTheGrantReadFails(t *testing.T) {
	t.Parallel()

	s := new(Store)
	ran := false

	guarded := s.guardBreakGlassGrant(t.Context(), "grt-any", func(*db.Queries) error {
		ran = true

		return nil
	})

	got := guarded(db.New(failingDBTX{}))
	if got == nil {
		t.Fatal("guard on an unreadable grant = nil, want an error")
	}

	if errors.Is(got, pgx.ErrNoRows) {
		t.Fatalf("guard error = %v, want a read error", got)
	}

	if ran {
		t.Fatal("the change ran although the grant could not be read: the guard failed open")
	}
}
