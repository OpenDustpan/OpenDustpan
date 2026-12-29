package postgres

import (
	"context"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// stateCloseTx runs the close of the jobs that wait for a state version over
// the queries of one state write. The write helpers of the store give their
// callback the queries only, and the close runs no hand-written query, so
// this type carries the five calls that the close makes.
type stateCloseTx struct {
	q      *db.Queries
	locked auditlock.Tx
}

var _ jobstore.CloseTx = stateCloseTx{q: nil, locked: auditlock.Tx{}}

// Now implements jobstore.CloseTx.
func (t stateCloseTx) Now(ctx context.Context) (time.Time, error) {
	return databaseNow(ctx, t.q)
}

// Awaiting implements jobstore.CloseTx.
func (t stateCloseTx) Awaiting(ctx context.Context, ns namespace.Name, unitID string) ([]jobstore.Row, error) {
	return awaitingRows(ctx, t.q, ns, unitID)
}

// UpdateJob implements jobstore.CloseTx.
func (t stateCloseTx) UpdateJob(ctx context.Context, r jobstore.Row, prev int64) (bool, error) {
	return updateJobRow(ctx, t.locked, r, prev)
}

// StartOperation implements jobstore.CloseTx.
func (t stateCloseTx) StartOperation(ctx context.Context, req *durable.StartRequest) (string, error) {
	return startDurableOperation(ctx, t.q, req)
}

// AppendNotice implements jobstore.CloseTx.
func (t stateCloseTx) AppendNotice(ctx context.Context, ns namespace.Name, n notify.Notification) error {
	return appendJobNotice(ctx, t.q, ns, n)
}

// appendJobNotice appends n in the scope of the live namespace ns, in the
// transaction of q.
func appendJobNotice(ctx context.Context, q *db.Queries, ns namespace.Name, n notify.Notification) error {
	id, found, err := namespaceID(ctx, q, ns)
	if err != nil {
		return err
	}

	if !found {
		return namespace.ErrNotFound
	}

	n.Scope = notify.NewNamespaceScope(namespace.ID(id), ns)
	// Defense in depth: jobstore builds a valid notification, and the read of
	// the row checks it again. This check relies on neither: the encoder of the
	// row checks nothing, and one row that the read refuses stops the routing of
	// the whole scope.
	if err := n.Validate(); err != nil {
		return fmt.Errorf("job notification: %w", err)
	}

	return appendNotifications(ctx, q, n.Scope, []notify.Notification{n})
}

// databaseNow returns the time on the clock of the database, in the
// transaction of q.
func databaseNow(ctx context.Context, q *db.Queries) (time.Time, error) {
	ms, err := storeNow(ctx, q)
	if err != nil {
		return time.Time{}, err
	}

	return time.UnixMilli(ms).UTC(), nil
}

// awaitingRows returns the jobs of the unit unitID of the namespace ns that
// wait for a state version, oldest first, in the transaction of q.
func awaitingRows(ctx context.Context, q *db.Queries, ns namespace.Name, unitID string) ([]jobstore.Row, error) {
	rows, err := q.ListAwaitingJobsOfUnit(
		ctx,
		db.ListAwaitingJobsOfUnitParams{Namespace: ns.String(), UnitID: unitID},
	)
	if err != nil {
		return nil, fmt.Errorf("select awaiting jobs: %w", err)
	}

	out := make([]jobstore.Row, len(rows))
	for i := range rows {
		out[i] = jobRow(db.GetJobRow(rows[i]))
	}

	return out, nil
}

// updateJobRow replaces the row of version prev with r, in the transaction
// locked, and reports false when the stored version is not prev.
func updateJobRow(ctx context.Context, locked auditlock.Tx, r jobstore.Row, prev int64) (bool, error) {
	n, err := locked.Queries().UpdateJob(ctx, db.UpdateJobParams{
		State: string(r.State), Wait: string(r.Wait), CurrentPhase: int64(r.Phase), CurrentChanges: r.Changes,
		CurrentOperation: r.Operation, ClearKey: r.ClearsKey(), Version: r.Version, Body: r.Body,
		UpdatedAtMs: r.UpdatedMs, StateChangedAtMs: r.StateChangedMs, ID: string(r.ID), PrevVersion: prev,
	})
	if err != nil {
		return false, jobIndexError("update job", err)
	}

	if n != 1 {
		return false, nil
	}

	// Every write of a job row passes here. A job that moves to a terminal
	// state ends its claims in the same transaction, so no claim outlives its
	// job, whichever path ended the job. A queued job runs no phase and does not
	// hold its unit, so a claim that it kept would block the next job for good.
	if r.State.Terminal() || r.State == job.StateQueued {
		why := claimEnd{at: time.UnixMilli(r.UpdatedMs), cause: workspace.ClaimEndedByJob}
		if r.State == job.StateQueued {
			why.cause = workspace.ClaimEndedByLostRun
		}

		if _, err = endJobClaims(ctx, locked, r.Namespace, string(r.ID), why); err != nil {
			return false, err
		}
	}

	return true, nil
}

// startDurableOperation starts the durable operation of req, in the
// transaction of q, and returns its ID.
func startDurableOperation(ctx context.Context, q *db.Queries, req *durable.StartRequest) (string, error) {
	op, _, err := startOperation(ctx, q, *req)
	if err != nil {
		return "", err
	}

	return string(op.ID), nil
}
