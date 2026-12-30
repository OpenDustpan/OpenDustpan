package postgres

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/stack"
)

// releaseIdleStackHolds commits an authorized release only when no mutating
// update runs. Even an update of the held job needs its own journal and lease
// handling. The stack lock excludes a new writer through the audit append.
func (s *Store) releaseIdleStackHolds(ctx context.Context, in *changehold.Release) error {
	if _, err := in.StackTarget(); err != nil {
		return err
	}

	return s.inSharedAppendTx(ctx, in.Fence, func(locked auditlock.Tx) error {
		q := locked.Queries()
		p, err := prepareStackRelease(ctx, q, in)
		if err != nil {
			return err
		}
		if err := checkIdleStack(ctx, q, in, p); err != nil {
			return err
		}
		if err := checkFencedEntry(in.Fence, p.Entry); err != nil {
			return err
		}
		for i := range p.Ends {
			if err := endOpenHold(ctx, q, &p.Ends[i]); err != nil {
				return err
			}
		}
		if _, err := appendAuditEntry(ctx, locked, p.Entry); err != nil {
			return fmt.Errorf("append stack release audit entry: %w", err)
		}

		return nil
	})
}

// The inventory join checks the namespace ID and tool on every opening.
// A restore can keep a hold whose owner no longer matches the live stack.
func checkIdleStack(ctx context.Context, q *db.Queries, in *changehold.Release, p *changehold.StackRelease) error {
	if p.Active != nil {
		return stack.ErrUpdateConflict
	}
	rows, err := q.ListOpenUnitHolds(ctx, db.ListOpenUnitHoldsParams{
		Namespace: in.Fence.Namespace.String(), UnitIds: []string{in.Unit.UnitID()},
	})
	if err != nil {
		return fmt.Errorf("check stack openings for release: %w", err)
	}
	if len(rows) != len(p.Ends) {
		return changehold.ErrChanged
	}
	for i := range rows {
		if rows[i].UnitID != in.Unit.UnitID() || rows[i].Tool != stack.InventoryTool ||
			rows[i].Name != in.Unit.UnitName() {
			return changehold.ErrChanged
		}
	}

	return nil
}
