package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/registrystore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// Move implements registry.Store. The namespace fence serializes state
// changes. The update also compares the state read in the transaction.
func (r registryStore) Move(
	ctx context.Context,
	move registry.Move,
	fence namespace.Fence,
	e audit.Entry,
) error {
	if err := registrystore.CheckMove(move, fence, e); err != nil {
		return err
	}
	return r.s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		return moveRegistryRelease(ctx, locked, move, e)
	})
}

func moveRegistryRelease(ctx context.Context, locked auditlock.Tx, move registry.Move, e audit.Entry) error {
	q := locked.Queries()

	addr, version := move.Address, move.Version
	row, err := q.GetRegistryRelease(
		ctx,
		db.GetRegistryReleaseParams{
			Namespace: addr.Namespace.String(),
			Kind:      string(addr.Kind),
			Name:      addr.Name,
			System:    addr.System,
			Version:   version,
		},
	)
	if errors.Is(err, sql.ErrNoRows) {
		return registry.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("read release: %w", err)
	}
	rel, err := registrystore.Release(registryRow(row))
	if err != nil {
		return fmt.Errorf("decode release: %w", err)
	}
	moved, changed, err := rel.State.Transition(move.Target, e)
	if err != nil || !changed {
		return err
	}
	count, err := q.MoveRegistryRelease(
		ctx,
		db.MoveRegistryReleaseParams{
			Namespace:     addr.Namespace.String(),
			Kind:          string(addr.Kind),
			Name:          addr.Name,
			System:        addr.System,
			Version:       version,
			PreviousState: rel.State.String(),
			TargetState:   move.Target.String(),
		},
	)
	if err != nil {
		return fmt.Errorf("move release: %w", err)
	}
	if count != 1 {
		// The fence serializes moves, so this should not happen. If it does,
		// another write changed the row: the caller retries the move.
		return fmt.Errorf("%w: the release changed during the move", namespace.ErrFenced)
	}
	if _, err = appendAuditEntry(ctx, locked, moved); err != nil {
		return fmt.Errorf("append release audit: %w", err)
	}
	return nil
}
