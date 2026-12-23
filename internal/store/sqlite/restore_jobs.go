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
)

// restoreJobTx runs the end of the restored jobs over the queries of the swap
// transaction of a restore.
type restoreJobTx struct {
	stateCloseTx
}

var _ jobstore.RestoreTx = restoreJobTx{stateCloseTx: stateCloseTx{q: nil}}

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

// AppendAudit implements jobstore.RestoreTx.
func (t restoreJobTx) AppendAudit(ctx context.Context, entries []audit.Entry) error {
	for i := range entries {
		if _, err := appendAuditEntry(ctx, t.q, entries[i]); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}
	}

	return nil
}

// endRestoredJobs ends the jobs of the staged file that a restore must end, in
// tx, and returns their number. It runs after the copy of the durable
// operations and after the staged file has the chain state of the live
// database, because it appends audit entries.
func endRestoredJobs(ctx context.Context, tx *sql.Tx, restore backup.RestoreID) (int64, error) {
	q := db.New(tx)

	ended, err := jobstore.EndRestored(ctx, restoreJobTx{stateCloseTx: stateCloseTx{q: q}}, restore.String())
	if err != nil {
		return 0, fmt.Errorf("end the restored jobs: %w", err)
	}

	return ended, nil
}
