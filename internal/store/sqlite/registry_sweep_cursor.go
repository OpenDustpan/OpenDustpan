package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/registry"
)

// SweepCursor implements registry.SweepCursors.
func (r registryStore) SweepCursor(ctx context.Context) (blob.Key, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()

	after, err := r.s.queries.GetRegistrySweepCursor(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("read the place of the registry sweep: %w", err)
	}

	// Defense in depth: SetSweepCursor stores only a key that it parsed. This
	// check stays so that a damaged row never moves the walk to another
	// directory of the blob store. It does not rely on the write.
	if err := checkSweepCursor(blob.Key(after)); err != nil {
		return "", fmt.Errorf("read the place of the registry sweep: %w", err)
	}

	return blob.Key(after), nil
}

// SetSweepCursor implements registry.SweepCursors.
func (r registryStore) SetSweepCursor(ctx context.Context, claim durable.Claim, after blob.Key) error {
	if err := checkSweepCursor(after); err != nil {
		return fmt.Errorf("store the place of the registry sweep: %w", err)
	}

	r.s.mu.RLock()
	defer r.s.mu.RUnlock()

	return r.s.inTx(ctx, func(q *db.Queries) error {
		_, live, err := lockClaim(ctx, q, claim)
		if err != nil {
			return err
		}

		// A run that lost its claim must not move the walk of the new holder.
		if !live {
			return fmt.Errorf("store the place of the registry sweep: %w", durable.ErrClaimLost)
		}

		now, err := storeNow(ctx, q)
		if err != nil {
			return err
		}

		err = q.SetRegistrySweepCursor(ctx, db.SetRegistrySweepCursorParams{AfterKey: after.String(), UpdatedAtMs: now})
		if err != nil {
			return fmt.Errorf("store the place of the registry sweep: %w", err)
		}

		return nil
	})
}

// checkSweepCursor returns registry.ErrInvalid for a key that is not empty and
// is not a registry blob.
func checkSweepCursor(after blob.Key) error {
	if after == "" {
		return nil
	}

	if _, err := registry.ParseSweepCursor(after); err != nil {
		return fmt.Errorf("check the key of the place: %w", err)
	}

	return nil
}
