package postgres

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/storetest"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func TestFollowsDeliverySupersession(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openPlanStore(t)
	fixture := storetest.Supersession{
		Seed: func(query string, args ...any) {
			t.Helper()
			if _, err := s.pool.Exec(ctx, query, args...); err != nil {
				t.Fatal(err)
			}
		},
		Count: func(query string, args ...any) int {
			t.Helper()
			var n int
			if err := s.pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		},
		Write: func(lock namespace.Fence, actual, expected storetest.Publication, abort error) (int64, error) {
			var n int64
			err := s.inFencedUpdateTx(ctx, lock, func(locked auditlock.Tx) error {
				if err := publishForSupersession(ctx, locked, actual); err != nil {
					return err
				}
				var err error
				n, err = locked.Queries().SupersedeFollowsDeliveries(ctx, db.SupersedeFollowsDeliveriesParams{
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

func publishForSupersession(ctx context.Context, locked auditlock.Tx, actual storetest.Publication) error {
	q := locked.Queries()

	var w unitStateWrite
	w.locked = locked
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
