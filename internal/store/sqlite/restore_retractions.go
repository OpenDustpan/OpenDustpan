package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/profilecarry"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/backup"
)

// carryRetractions keeps retracted, in the staged file, each profile revision
// that somebody retracted after the backup, and appends one audit entry for
// each, in tx, which holds the live database attached as live.
func carryRetractions(ctx context.Context, tx *sql.Tx, restore backup.RestoreID) (backup.RetractionChanges, error) {
	schemas := swapSchemas()
	plan, err := profilecarry.Apply(
		ctx,
		carryDatabase{tx: tx},
		profilecarry.Schemas{Restored: schemas.Restored, Before: schemas.Before},
	)
	if err != nil {
		return backup.RetractionChanges{}, fmt.Errorf("keep retracted profile revisions after the restore: %w", err)
	}

	if len(plan.Changes) == 0 {
		return plan.Counts, nil
	}

	q := db.New(tx)

	nowMs, err := storeNow(ctx, q)
	if err != nil {
		return backup.RetractionChanges{}, err
	}

	for i := range plan.Changes {
		entry := plan.Changes[i].Entry(restore, codec.FromMillis(nowMs))
		if _, err := appendAuditEntry(ctx, q, entry); err != nil {
			return backup.RetractionChanges{}, fmt.Errorf("append profile retraction entry: %w", err)
		}
	}

	return plan.Counts, nil
}
