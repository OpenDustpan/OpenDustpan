package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// restoreJobTx runs the end of the restored jobs over the queries of the swap
// transaction of a restore.
type restoreJobTx struct {
	stateCloseTx

	tx *sql.Tx
}

var _ jobstore.RestoreTx = restoreJobTx{q: nil, tx: nil}

// OpenJobs implements jobstore.RestoreTx.
func (t restoreJobTx) OpenJobs(ctx context.Context, after job.ID, limit int) ([]jobstore.Row, error) {
	rows, err := t.q.ListOpenJobs(ctx, db.ListOpenJobsParams{AfterID: string(after), MaxRows: int64(limit)})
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
	if errors.Is(err, sql.ErrNoRows) {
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
	const query = `UPDATE main.workspaces
SET lock_id = ?1, lock_holder = ?2, lock_reason = ?3, lock_token_id = '', lock_job_id = '', locked_at_ms = ?4
WHERE id = ?5 AND lock_holder <> ?2`

	lock := workspace.NewRestoreLockOf(l.Cause, l.At, l.Restore, string(l.Job))

	res, err := statementOf(query).exec(ctx, t.tx, lock.ID, lock.Holder, lock.Reason,
		lock.LockedAt.UnixMilli(), l.UnitID)
	if err != nil {
		return false, fmt.Errorf("lock the workspace of job %s: %w", l.Job, err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("lock the workspace of job %s: %w", l.Job, err)
	}

	return n > 0, nil
}

// AppendAudit implements jobstore.RestoreTx.
func (t restoreJobTx) AppendAudit(ctx context.Context, entries []audit.Entry) error {
	for i := range entries {
		if _, err := appendAuditEntry(ctx, t.q, entries[i]); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}
	}

	return nil
}

// readLiveJobs returns what the jobs of the live database did, for each job
// that is open there and in the staged file. It runs in tx, the transaction that
// ends the jobs. One statement reads all jobs, and only the changes stay in
// memory.
func readLiveJobs(ctx context.Context, tx *sql.Tx) (_ jobstore.LiveJobs, err error) {
	const query = `SELECT j.id, n.name AS namespace, j.namespace_id, j.unit_id, j.seq, j.state, j.wait, j.current_phase, j.current_changes,
       j.current_operation, j.idempotency_key, j.version, j.body, j.created_at_ms, j.updated_at_ms, j.state_changed_at_ms
FROM live.jobs AS j
JOIN live.namespaces AS n ON n.id = j.namespace_id
JOIN main.jobs AS b ON b.id = j.id
WHERE j.state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked')
  AND b.state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked')`

	rows, err := statementOf(query).query(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("select the live jobs: %w", err)
	}

	defer func() { err = errors.Join(err, rows.Close()) }()

	live := jobstore.LiveJobs{}

	for rows.Next() {
		var r db.GetJobRow

		err = rows.Scan(&r.ID, &r.Namespace, &r.NamespaceID, &r.UnitID, &r.Seq, &r.State, &r.Wait, &r.CurrentPhase,
			&r.CurrentChanges, &r.CurrentOperation, &r.IdempotencyKey, &r.Version, &r.Body, &r.CreatedAtMs,
			&r.UpdatedAtMs, &r.StateChangedAtMs)
		if err != nil {
			return nil, fmt.Errorf("scan a live job: %w", err)
		}

		row := jobRow(r)
		live.Add(&row)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the live jobs: %w", err)
	}

	return live, nil
}

// endRestoredJobs ends the jobs of the staged file that a restore must end, in
// tx, and returns the counts for the restore. It runs after the copy of the durable
// operations and after the staged file has the chain state of the live
// database, because it appends audit entries.
func endRestoredJobs(ctx context.Context, tx *sql.Tx, restore backup.RestoreID) (backup.JobChanges, error) {
	q := db.New(tx)

	live, err := readLiveJobs(ctx, tx)
	if err != nil {
		return backup.JobChanges{}, err
	}

	ended, err := jobstore.EndRestored(ctx, restoreJobTx{q: q, tx: tx}, restore.String(), live)
	if err != nil {
		return backup.JobChanges{}, fmt.Errorf("end the restored jobs: %w", err)
	}

	locked, err := publishRestoreLocks(ctx, tx)
	if err != nil {
		return backup.JobChanges{}, err
	}

	return backup.JobChanges{Canceled: ended.Canceled, Failed: ended.Failed, LockedWorkspaces: locked}, nil
}

// keepRestoreLocks copies each lock that an earlier restore set, in tx, from
// the live workspaces to the staged workspaces with the same ID. Such a lock
// waits for a person, and the backup can be older than the lock.
func keepRestoreLocks(ctx context.Context, tx *sql.Tx) error {
	const query = `UPDATE main.workspaces
SET lock_id = l.lock_id, lock_holder = l.lock_holder, lock_reason = l.lock_reason,
    lock_token_id = '', lock_job_id = '', locked_at_ms = l.locked_at_ms
FROM live.workspaces l
WHERE l.id = workspaces.id AND l.lock_holder = ?`

	if _, err := statementOf(query).exec(ctx, tx, workspace.RestoreLockHolder); err != nil {
		return fmt.Errorf("keep the locks of an earlier restore: %w", err)
	}

	return nil
}

// publishRestoreLocks writes each lock that a restore set to the inventory
// entry of its workspace in the staged file, in tx.
func publishRestoreLocks(ctx context.Context, tx *sql.Tx) (int64, error) {
	const query = `UPDATE main.inventory
SET lock_holder = w.lock_holder, lock_since_ms = w.locked_at_ms, lock_operation = w.lock_reason
FROM main.workspaces w
WHERE inventory.unit_id = w.id AND inventory.tool = ? AND w.lock_holder = ?`

	if _, err := statementOf(query).exec(ctx, tx, workspaceInventoryTool, workspace.RestoreLockHolder); err != nil {
		return 0, fmt.Errorf("publish the locks of the restore: %w", err)
	}

	const count = `SELECT count(*) FROM main.workspaces WHERE lock_holder = ?`

	var locked int64
	if err := statementOf(count).queryRow(ctx, tx, workspace.RestoreLockHolder).Scan(&locked); err != nil {
		return 0, fmt.Errorf("count the locks of restores: %w", err)
	}

	return locked, nil
}
