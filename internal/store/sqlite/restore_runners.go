package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/runnercarry"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/backup"
)

// carryDatabase runs the SQL text of runnercarry in the transaction of the
// staged file.
type carryDatabase struct{ tx *sql.Tx }

// Run implements runnercarry.Database.
func (d carryDatabase) Run(ctx context.Context, text string, args ...any) error {
	_, err := statementOf(text).exec(ctx, d.tx, args...)

	return err
}

// Read implements runnercarry.Database.
func (d carryDatabase) Read(
	ctx context.Context, text string, row func(scan func(dest ...any) error) error, args ...any,
) (err error) {
	rows, queryErr := statementOf(text).query(ctx, d.tx, args...)
	if queryErr != nil {
		return queryErr
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close the rows: %w", closeErr))
		}
	}()

	for rows.Next() {
		if rowErr := row(rows.Scan); rowErr != nil {
			return rowErr
		}
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read the rows: %w", rowsErr)
	}

	return nil
}

// carryRunnerChanges keeps ended, in the staged file, each runner and join
// token that ended after the backup, and appends one audit entry for each, in
// tx, which holds the live database attached as live. It runs after the replay
// of the revocations of this stay, so that such a revocation keeps its own
// entry with its actor.
func carryRunnerChanges(ctx context.Context, tx *sql.Tx, restore backup.RestoreID) (backup.RunnerChanges, error) {
	q := db.New(tx)

	nowMs, err := storeNow(ctx, q)
	if err != nil {
		return backup.RunnerChanges{}, err
	}

	schemas := runnercarry.Schemas{Restored: "main", Before: "live", Control: "live"}

	plan, err := runnercarry.Apply(ctx, carryDatabase{tx: tx}, schemas, nowMs)
	if err != nil {
		return backup.RunnerChanges{}, fmt.Errorf("keep ended runners after the restore: %w", err)
	}

	for _, change := range plan.Changes {
		if _, err := appendAuditEntry(ctx, q, change.Entry(restore, codec.FromMillis(nowMs))); err != nil {
			return backup.RunnerChanges{}, fmt.Errorf("append runner change entry: %w", err)
		}
	}

	return plan.Counts, nil
}
