package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// jobPhaseClaimLive reports whether the current phase of the job jobID of the
// namespace ns holds a live durable claim at the clock of the store: the job
// did not end, the operation of its phase is bound to the job and the phase,
// it runs, an owner holds its claim, and the claim did not expire. The caller
// runs it in the write transaction of the end of the claims, which holds the
// one write lock of the database, so that a renewal, a takeover or a move to
// another phase cannot commit between the check and that end. A job that the
// store does not know, a job of another namespace and a phase with no
// operation hold no live claim.
func jobPhaseClaimLive(ctx context.Context, q *db.Queries, ns namespace.Name, jobID string) (bool, error) {
	run, err := q.GetJobForClaimEnd(ctx, jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("read the job of the claims: %w", err)
	}

	if run.Namespace != ns.String() || job.State(run.State).Terminal() || run.CurrentOperation == "" {
		return false, nil
	}

	op, err := q.GetDurableOperation(ctx, run.CurrentOperation)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("read the operation of the job of the claims: %w", err)
	}

	now, err := storeNow(ctx, q)
	if err != nil {
		return false, err
	}

	return phaseOperationLive(&op, job.PhaseKey(job.ID(jobID), int(run.CurrentPhase)), now), nil
}

// phaseOperationLive reports whether the operation op is the operation of the
// phase whose start key is key, runs, has an owner, and holds a claim that did
// not expire at the time now of the clock of the store.
func phaseOperationLive(op *db.DurableOperation, key string, now int64) bool {
	return op.StartKey == key &&
		op.State == string(durable.StateRunning) &&
		op.ClaimOwner.Valid && op.ClaimOwner.String != "" &&
		op.ClaimExpiresAtMs.Valid && op.ClaimExpiresAtMs.Int64 > now
}

// newestPlanOfJob returns the ID of the newest plan of the job jobID, read in
// the transaction of q. It is empty for a job with no newest plan and for a job
// that the namespace ns does not hold.
func newestPlanOfJob(ctx context.Context, q *db.Queries, ns namespace.Name, jobID string) (string, error) {
	row, err := q.GetJob(ctx, jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("read the job of a claim: %w", err)
	}

	if row.Namespace != ns.String() {
		return "", nil
	}

	stored := jobRow(row)

	j, err := jobstore.Decode(&stored)
	if err != nil {
		return "", fmt.Errorf("decode the job of a claim: %w", err)
	}

	return j.NewestPlanID(), nil
}
