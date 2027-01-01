package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// restoreJobTx runs the end of the restored jobs over the queries of the swap
// transaction of a restore.
type restoreJobTx struct {
	jobTx

	open auditlock.Open
}

var _ jobstore.RestoreTx = (*restoreJobTx)(nil)

// OpenJobs implements jobstore.RestoreTx.
func (t restoreJobTx) OpenJobs(ctx context.Context, after job.ID, limit int) ([]jobstore.Row, error) {
	rows, err := t.q.ListOpenJobs(ctx, db.ListOpenJobsParams{
		AfterID: string(after), MaxRows: rowLimit(min(limit, jobstore.MaxLimit)),
	})
	if err != nil {
		return nil, fmt.Errorf("select open jobs: %w", err)
	}

	out := make([]jobstore.Row, len(rows))
	for i := range rows {
		out[i] = jobRow(db.GetJobRow(rows[i]))
	}

	return out, nil
}

// OperationByKey implements jobstore.RestoreTx.
func (t restoreJobTx) OperationByKey(ctx context.Context, key string) (durable.ID, bool, error) {
	row, err := t.q.GetDurableOperationByKey(ctx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("read operation of the start key: %w", err)
	}

	return durable.ID(row.ID), true, nil
}

// CancelOperation implements jobstore.RestoreTx.
func (t restoreJobTx) CancelOperation(ctx context.Context, id durable.ID) error {
	return cancelDurable(ctx, t.q, id)
}

// LockUnit implements jobstore.RestoreTx. Only a workspace has the lock. A unit
// of another tool has no row here.
func (t restoreJobTx) LockUnit(ctx context.Context, l jobstore.UnitLock) (bool, error) {
	const query = `UPDATE workspaces
SET lock_id = $1, lock_holder = $2, lock_reason = $3, lock_token_id = '', lock_job_id = '', locked_at_ms = $4
WHERE id = $5 AND lock_holder <> $2`

	lock := workspace.NewRestoreLockOf(l.Cause, l.At, l.Restore, string(l.Job))

	res, err := statementOf(query).exec(ctx, t.tx, lock.ID, lock.Holder, lock.Reason,
		lock.LockedAt.UnixMilli(), l.UnitID)
	if err != nil {
		return false, fmt.Errorf("lock the workspace of job %s: %w", l.Job, err)
	}

	return res.RowsAffected() > 0, nil
}

// UpdateJob locks the namespace of this job in the swap transaction. A
// restore can end jobs from several namespaces in one transaction.
func (t restoreJobTx) UpdateJob(ctx context.Context, r jobstore.Row, prev int64) (bool, error) {
	locked, err := auditlock.Restored(ctx, t.open, r.Namespace)
	if err != nil {
		return false, fmt.Errorf("lock the audit log of the job: %w", err)
	}

	return updateJobRow(ctx, locked, r, prev)
}

// AppendAudit implements jobstore.RestoreTx.
func (t restoreJobTx) AppendAudit(ctx context.Context, entries []audit.Entry) error {
	for i := range entries {
		locked, err := auditlock.Restored(ctx, t.open, entries[i].Namespace)
		if err != nil {
			return err
		}

		if _, err := appendAuditEntry(ctx, locked, entries[i]); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}
	}

	return nil
}

// readLiveJobs returns what the jobs of the schema previous did, for each job
// that is open there and in the restored schema live. It runs in the swap
// transaction tx, before the drop of the schema previous and after the lock of the durable operations. A write under
// the claim of a phase
// locks the row of its operation first, so it ends before this read or waits for
// the swap. One statement reads all jobs, and only the changes stay in memory.
func readLiveJobs(ctx context.Context, tx pgx.Tx, live, previous string) (jobstore.LiveJobs, error) {
	query := `SELECT j.id, n.name AS namespace, j.namespace_id, j.unit_id, j.seq, j.state, j.wait, j.current_phase, j.current_changes,
       j.current_operation, j.idempotency_key, j.version, j.body, j.created_at_ms, j.updated_at_ms, j.state_changed_at_ms
FROM ` + pgIdent(
		previous,
	) + `.jobs AS j
JOIN ` + pgIdent(
		previous,
	) + `.namespaces AS n ON n.id = j.namespace_id
JOIN ` + pgIdent(
		live,
	) + `.jobs AS b ON b.id = j.id
WHERE j.state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked')
  AND b.state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked')`

	rows, err := statementOf(query).query(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("select the live jobs: %w", err)
	}
	defer rows.Close()

	out := jobstore.LiveJobs{}

	for rows.Next() {
		var r db.GetJobRow

		err = rows.Scan(&r.ID, &r.Namespace, &r.NamespaceID, &r.UnitID, &r.Seq, &r.State, &r.Wait, &r.CurrentPhase,
			&r.CurrentChanges, &r.CurrentOperation, &r.IdempotencyKey, &r.Version, &r.Body, &r.CreatedAtMs,
			&r.UpdatedAtMs, &r.StateChangedAtMs)
		if err != nil {
			return nil, fmt.Errorf("scan a live job: %w", err)
		}

		row := jobRow(r)
		out.Add(&row)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the live jobs: %w", err)
	}

	return out, nil
}

// restoredJobsInputs holds the inputs of endRestoredJobs.
type restoredJobsInputs struct {
	tx     pgx.Tx
	open   auditlock.Open
	live   string
	before jobstore.LiveJobs
}

// endRestoredJobs ends the jobs of the restored schema live that a restore
// must end, in tx, and returns the counts for the restore. It runs after the copy of the
// durable operations and after the swap kept the chain state, because it
// appends audit entries. The queries read the live schema only. before is what
// readLiveJobs read in the same transaction.
func endRestoredJobs(
	ctx context.Context, restore backup.RestoreID, in restoredJobsInputs,
) (backup.JobChanges, error) {
	q := in.open.Queries()

	previous, err := q.CurrentSearchPath(ctx)
	if err != nil {
		return backup.JobChanges{}, fmt.Errorf("read the search path: %w", err)
	}

	if pathErr := setReplaySearchPath(ctx, q, in.live); pathErr != nil {
		return backup.JobChanges{}, pathErr
	}

	ended, err := jobstore.EndRestored(
		ctx,
		&restoreJobTx{
			q: q, locked: auditlock.Tx{}, tx: in.tx, attempt: nil, starts: nil, logger: nil, open: in.open,
		},
		restore.String(), in.before,
	)
	if err != nil {
		return backup.JobChanges{}, fmt.Errorf("end the restored jobs: %w", err)
	}

	locked, err := publishRestoreLocks(ctx, in.tx)
	if err != nil {
		return backup.JobChanges{}, err
	}

	if err = q.SetLocalSearchPath(ctx, previous); err != nil {
		return backup.JobChanges{}, fmt.Errorf("restore the search path: %w", err)
	}

	return backup.JobChanges{Canceled: ended.Canceled, Failed: ended.Failed, LockedWorkspaces: locked}, nil
}

// keepRestoreLocks copies each lock that an earlier restore set, in tx, from
// the workspaces of the schema previous to the restored workspaces with the
// same ID in live. Such a lock waits for a person, and the backup can be older
// than the lock. It runs before the drop of the schema previous.
func keepRestoreLocks(ctx context.Context, tx pgx.Tx, live, previous string) error {
	query := "UPDATE " + pgIdent(live) + ".workspaces w " +
		"SET lock_id = p.lock_id, lock_holder = p.lock_holder, lock_reason = p.lock_reason, " +
		"lock_token_id = '', lock_job_id = '', locked_at_ms = p.locked_at_ms " +
		"FROM " + pgIdent(previous) + ".workspaces p WHERE p.id = w.id AND p.lock_holder = $1"

	if _, err := statementOf(query).exec(ctx, tx, workspace.RestoreLockHolder); err != nil {
		return fmt.Errorf("keep the locks of an earlier restore: %w", err)
	}

	return nil
}

// publishRestoreLocks writes each lock that a restore set to the inventory
// entry of its workspace, in the schema of the search path of tx.
func publishRestoreLocks(ctx context.Context, tx pgx.Tx) (int64, error) {
	const query = `UPDATE inventory i
SET lock_holder = w.lock_holder, lock_since_ms = w.locked_at_ms, lock_operation = w.lock_reason
FROM workspaces w
WHERE i.unit_id = w.id AND i.tool = $1 AND w.lock_holder = $2`

	if _, err := statementOf(query).exec(ctx, tx, inventoryToolOpenTofu, workspace.RestoreLockHolder); err != nil {
		return 0, fmt.Errorf("publish the locks of the restore: %w", err)
	}

	const count = `SELECT count(*) FROM workspaces WHERE lock_holder = $1`

	var locked int64
	if err := statementOf(count).queryRow(ctx, tx, workspace.RestoreLockHolder).Scan(&locked); err != nil {
		return 0, fmt.Errorf("count the locks of restores: %w", err)
	}

	return locked, nil
}
