package sqlite

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func TestFollowsDeliverySupersession(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openInternalTemplated(t)
	fixture := storetest.Supersession{
		Seed: func(query string, args ...any) {
			t.Helper()
			if _, err := s.conn.ExecContext(ctx, query, args...); err != nil {
				t.Fatal(err)
			}
		},
		Count: func(query string, args ...any) int {
			t.Helper()
			var n int
			if err := s.conn.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		},
		Write: func(lock namespace.Fence, actual, expected storetest.Publication, abort error) (int64, error) {
			var n int64
			err := s.inFencedTx(ctx, lock, func(q *db.Queries) error {
				if err := publishForSupersession(ctx, q, actual); err != nil {
					return err
				}
				var err error
				n, err = q.SupersedeFollowsDeliveries(ctx, db.SupersedeFollowsDeliveriesParams{
					Namespace: expected.Fence.Namespace.String(), FenceVersion: expected.Fence.FailoverVersion,
					SourceUnitID: expected.Source, NewerVersionID: expected.Version, EndedAtMs: expected.At,
				})
				if err != nil {
					return err
				}
				return abort
			})
			return n, err
		},
	}
	fixture.Check(t)
}

func publishForSupersession(ctx context.Context, q *db.Queries, actual storetest.Publication) error {
	var w unitStateWrite
	w.kind = unitStateWriteState
	w.nsName = actual.Fence.Namespace.String()
	w.unitID = actual.Source
	w.version = actual.Version
	w.final = true
	w.atMs = actual.At
	if err := publishUnitState(ctx, q, w); err != nil {
		return err
	}
	if actual.Nonfinal != "" {
		w.version = actual.Nonfinal
		w.final = false
		if err := publishUnitState(ctx, q, w); err != nil {
			return err
		}
	}
	return nil
}
