package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
)

// openOwnedHolds runs before the previous database goes away. The merge
// can rebind the owner ID, so compare the pre-merge identity as well.
func openOwnedHolds(ctx context.Context, tx pgx.Tx, now int64, live, previous string) error {
	q := db.New(tx)
	path, err := q.CurrentSearchPath(ctx)
	if err != nil {
		return err
	}
	if pathErr := setReplaySearchPath(ctx, q, live); pathErr != nil {
		return pathErr
	}
	swap := restoreJobTx{q: q, tx: tx, locked: auditlock.Tx{}}
	stmt := statementOf(`
 SELECT h.unit_id, h.cause, h.job_id, h.phase, i.namespace, i.tool, i.name
 FROM change_holds AS h
 JOIN inventory AS i ON i.unit_id = h.unit_id AND i.tool = h.tool
 JOIN namespaces AS n ON n.name = i.namespace AND n.id = h.namespace_id
 LEFT JOIN ` + pgIdent(previous) + `.change_holds AS old
   ON (old.unit_id, old.cause, old.job_id, old.phase) = (h.unit_id, h.cause, h.job_id, h.phase)
 WHERE h.ended_at_ms IS NULL AND h.opened_at_ms IS NULL
   AND (old.unit_id IS NULL OR old.namespace_id = n.id)
   AND (h.unit_id, h.cause, h.job_id, h.phase) > ($1,$2,$3,$4)
 ORDER BY h.unit_id, h.cause, h.job_id, h.phase LIMIT $5`)
	page := func(ctx context.Context, after changehold.Key, limit int) ([]jobstore.RestoredHold, error) {
		rows, readErr := stmt.query(ctx, tx, after.UnitID, string(after.Cause), after.Job, after.Phase, limit)
		if readErr != nil {
			return nil, readErr
		}
		defer rows.Close()
		var result []jobstore.RestoredHold
		for rows.Next() {
			var h jobstore.RestoredHold
			scanErr := rows.Scan(&h.Key.UnitID, &h.Key.Cause, &h.Key.Job, &h.Key.Phase, &h.Namespace, &h.Tool, &h.Name)
			if scanErr != nil {
				return nil, fmt.Errorf("scan restored change hold: %w", scanErr)
			}
			result = append(result, h)
		}
		return result, rows.Err()
	}
	if openErr := jobstore.OpenRestoredHolds(ctx, swap, now, page); openErr != nil {
		return openErr
	}
	return q.SetLocalSearchPath(ctx, path)
}
