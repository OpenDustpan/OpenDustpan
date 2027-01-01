package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/stack"
)

// prepareStackRelease runs inside the release write transaction. Take the
// audit lock before the namespace and stack locks. The transaction must keep
// the locks through the update, hold ends and success entry.
func prepareStackRelease(
	ctx context.Context,
	held auditlock.Tx,
	in *changehold.Release,
) (*changehold.StackRelease, error) {
	q := held.Queries()
	ref, err := stackReleaseTarget(held, in)
	if err != nil {
		return nil, err
	}
	row, err := lockStack(ctx, q, ref)
	if errors.Is(err, stack.ErrUpdateNotFound) {
		return nil, stack.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	id := row.ID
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

	if active != nil && active.Version <= row.Version {
		return nil, stack.ErrUpdateConflict
	}
	files, err := recoveryFilesForHolds(ctx, q, in.Fence.Namespace.String(), rows)
	if err != nil {
		return nil, err
	}
	return in.PrepareStackWithRecovery(&locked, changehold.StackReleaseInput{
		Active: active, Rows: rows, Current: in.Fence, Now: now, Files: files,
	})
}

// The unique index updates_one_running covers the predicate of ActiveUpdate.
// Starts and ends take the same stack lock. Previews are outside the predicate.
func activeForStackRelease(
	ctx context.Context,
	q *db.Queries,
	locked *stack.Stack,
	now time.Time,
) (*stack.Update, error) {
	row, err := q.ActiveUpdate(ctx, db.ActiveUpdateParams{
		Namespace: locked.Ref.Namespace.String(), Project: locked.Ref.Project.String(), Name: locked.Ref.Stack.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, stack.ErrUpdateNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read the running stack update for release: %w", err)
	}
	if row.StackID != locked.ID.String() {
		return nil, stack.ErrNotFound
	}

	u, err := fromUpdateRow(row, codec.Millis(now), locked.Ref)
	if err != nil {
		return nil, err
	}

	return &u, nil
}

func stackReleaseTarget(
	held auditlock.Tx, in *changehold.Release,
) (stack.Ref, error) {
	ref, err := in.StackTarget()
	if err != nil {
		return stack.Ref{}, err
	}
	if fenceErr := held.Check(in.Fence.Namespace); fenceErr != nil {
		return stack.Ref{}, fenceErr
	}

	return ref, nil
}
