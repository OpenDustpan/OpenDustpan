package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/stack"
)

// prepareStackRelease runs inside the release write transaction. Keep the
// write lock through the update, hold ends and success entry.
func prepareStackRelease(ctx context.Context, q *db.Queries, in *changehold.Release) (*changehold.StackRelease, error) {
	ref, err := in.StackTarget()
	if err != nil {
		return nil, err
	}
	if fenceErr := checkNamespaceFence(ctx, q, in.Fence); fenceErr != nil {
		return nil, fenceErr
	}

	id, err := stackIDFor(ctx, q, ref)
	if err != nil {
		return nil, err
	}
	if id != in.Unit.UnitID() {
		return nil, stack.ErrNotFound
	}

	var locked stack.Stack
	locked.ID, locked.Ref = stack.ID(id), ref
	now, err := databaseNow(ctx, q)
	if err != nil {
		return nil, err
	}
	rows, err := standingHolds(ctx, q, id, now)
	if err != nil {
		return nil, err
	}
	active, err := activeForStackRelease(ctx, q, &locked, now)
	if err != nil && !errors.Is(err, stack.ErrUpdateNotFound) {
		return nil, err
	}

	return in.PrepareStack(&locked, active, rows, in.Fence, now)
}

// The unique index updates_one_running covers the predicate of ActiveUpdate.
// Starts and ends take the same stack lock. Previews are outside the predicate.
func activeForStackRelease(
	ctx context.Context,
	q *db.Queries,
	locked *stack.Stack,
	now time.Time,
) (*stack.Update, error) {
	row, err := q.ActiveUpdate(ctx, locked.ID.String())
	if errors.Is(err, sql.ErrNoRows) {
		return nil, stack.ErrUpdateNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read the running stack update for release: %w", err)
	}
	if row.StackID != locked.ID.String() {
		return nil, stack.ErrNotFound
	}

	u, err := codec.FromUpdateRow(fromUpdateRow(row, codec.Millis(now)), locked.Ref)
	if err != nil {
		return nil, err
	}

	return &u, nil
}
