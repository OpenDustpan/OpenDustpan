package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/profilecarry"
	"opendustpan.org/opendustpan/pkg/backup"
)

// carryRetractions keeps retracted, in the restored schema names.live, each
// profile revision that somebody retracted after the backup, and appends one
// audit entry for each in srv, the locked server audit transaction of tx. It
// reads the schema names.previous, so it runs before the drop of that schema.
func carryRetractions(
	ctx context.Context, tx pgx.Tx, srv serverAuditTx, names swapNames,
) (backup.RetractionChanges, error) {
	previous := pgIdent(names.previous)

	// Defense in depth: maintenance mode refuses a retract. This lock stays so
	// that a writer that skips it cannot retract a revision between the read and
	// the commit. It does not rely on maintenance mode.
	lock := "LOCK TABLE " + previous + ".profile_retractions IN SHARE MODE"
	if _, err := statementOf(lock).exec(ctx, tx); err != nil {
		return backup.RetractionChanges{}, fmt.Errorf("lock the profile retractions before the restore: %w", err)
	}

	schemas := profilecarry.Schemas{Restored: pgIdent(names.live), Before: previous}

	plan, err := profilecarry.Apply(ctx, carryDatabase{tx: tx}, schemas)
	if err != nil {
		return backup.RetractionChanges{}, fmt.Errorf("keep retracted profile revisions after the restore: %w", err)
	}

	if len(plan.Changes) == 0 {
		return plan.Counts, nil
	}

	nowMs, err := storeNow(ctx, srv.q)
	if err != nil {
		return backup.RetractionChanges{}, err
	}

	for i := range plan.Changes {
		entry := plan.Changes[i].Entry(names.restore, codec.FromMillis(nowMs))
		if _, err := appendServerEntry(ctx, srv, entry); err != nil {
			return backup.RetractionChanges{}, fmt.Errorf("append profile retraction entry: %w", err)
		}
	}

	return plan.Counts, nil
}
