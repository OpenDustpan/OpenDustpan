package sqlite

import (
	"database/sql"
	"errors"
	"testing"

	sqlite3 "github.com/ncruces/go-sqlite3"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
)

func TestFollowsDeliveryDue(t *testing.T) {
	t.Parallel()
	s := openInternalTemplated(t)
	ctx := t.Context()
	f := storetest.DeliveryDue{
		Seed: func(query string, args ...any) {
			t.Helper()
			if _, err := s.conn.ExecContext(ctx, query, args...); err != nil {
				t.Fatal(err)
			}
		},
		Select: func(ns string, now int64) (storetest.DueRow, error) {
			var row db.FollowsDelivery
			err := s.inTx(ctx, func(q *db.Queries) error {
				var readErr error
				row, readErr = q.LockDueFollowsDelivery(
					ctx,
					db.LockDueFollowsDeliveryParams{NamespaceID: ns, NowMs: now},
				)
				return readErr
			})
			return storetest.DueRow(row), err
		},
		NoRows: sql.ErrNoRows,
	}
	f.Check(t)
	checkDueLock(t, s)
}

func checkDueLock(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	other, err := sql.Open("sqlite3", s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := other.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	other.SetMaxOpenConns(1)
	if _, err = other.ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	const write = `UPDATE follows_deliveries SET reason='competing write'
 WHERE namespace_id='one' AND trigger_id='invalid id'`
	var busy error
	err = s.inTx(ctx, func(q *db.Queries) error {
		_, readErr := q.LockDueFollowsDelivery(
			ctx,
			db.LockDueFollowsDeliveryParams{NamespaceID: "one", NowMs: storetest.DueNow},
		)
		if readErr != nil {
			return readErr
		}
		_, busy = other.ExecContext(ctx, write)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(busy, sqlite3.BUSY) {
		t.Fatalf("concurrent write: %v, want busy", busy)
	}
	res, err := other.ExecContext(ctx, write)
	if err != nil {
		t.Fatal(err)
	}
	if n, countErr := res.RowsAffected(); countErr != nil || n != 1 {
		t.Fatalf("after release: %d rows, %v", n, countErr)
	}
}
