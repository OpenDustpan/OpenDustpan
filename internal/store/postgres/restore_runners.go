package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/devstrip"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/runnercarry"
	"opendustpan.org/opendustpan/pkg/backup"
)

// carryDatabase runs the SQL text of runnercarry in the swap transaction.
type carryDatabase struct{ tx db.DBTX }

// Run implements runnercarry.Database.
func (d carryDatabase) Run(ctx context.Context, text string, args ...any) error {
	_, err := statementOf(devstrip.Rebind(text)).exec(ctx, d.tx, args...)

	return err
}

// Read implements runnercarry.Database.
func (d carryDatabase) Read(
	ctx context.Context, text string, row func(scan func(dest ...any) error) error, args ...any,
) error {
	rows, err := statementOf(devstrip.Rebind(text)).query(ctx, d.tx, args...)
	if err != nil {
		return err
	}

	defer rows.Close()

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

// carryRunnerChanges keeps ended, in the restored schema names.live, each
// runner and join token that ended after the backup, and appends one audit
// entry for each in srv, the locked server audit transaction of tx. It reads
// the schema names.previous, so it runs before the drop of that schema. It
// runs after the replay of the revocations of this stay, so that such a
// revocation keeps its own entry with its actor.
func carryRunnerChanges(
	ctx context.Context, tx pgx.Tx, srv serverAuditTx, names swapNames,
) (backup.RunnerChanges, error) {
	previous := pgIdent(names.previous)

	// Defense in depth: maintenance mode refuses the use of a join token and
	// the rotation of a key, and a revocation waits for the swap lock on its
	// journal. This lock stays so that a writer that skips both cannot end a
	// runner between the read and the commit. It does not rely on them.
	lock := "LOCK TABLE " + previous + ".runners, " + previous + ".runner_join_tokens IN SHARE MODE"
	if _, err := statementOf(lock).exec(ctx, tx); err != nil {
		return backup.RunnerChanges{}, fmt.Errorf("lock the runners before the restore: %w", err)
	}

	nowMs, err := storeNow(ctx, srv.q)
	if err != nil {
		return backup.RunnerChanges{}, err
	}

	schemas := runnercarry.Schemas{
		Restored: pgIdent(names.live), Before: previous, Control: pgIdent(names.live + controlSuffix),
	}

	plan, err := runnercarry.Apply(ctx, carryDatabase{tx: tx}, schemas, nowMs)
	if err != nil {
		return backup.RunnerChanges{}, fmt.Errorf("keep ended runners after the restore: %w", err)
	}

	for _, change := range plan.Changes {
		if _, err := appendServerEntry(ctx, srv, change.Entry(names.restore, codec.FromMillis(nowMs))); err != nil {
			return backup.RunnerChanges{}, fmt.Errorf("append runner change entry: %w", err)
		}
	}

	return plan.Counts, nil
}
