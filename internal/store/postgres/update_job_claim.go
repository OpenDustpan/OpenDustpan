package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/stack"
)

// CheckJobClaim implements stack.UpdateStore.
func (s *Store) CheckJobClaim(ctx context.Context, u stack.Update) error {
	if u.JobID == "" {
		return nil
	}

	stackID, err := stackIDFor(ctx, s.queries, u.Ref)
	if errors.Is(err, stack.ErrNotFound) {
		return stack.ErrJobClaimEnded
	}

	if err != nil {
		return err
	}

	row, err := s.queries.GetJobClaim(ctx, db.GetJobClaimParams{ID: u.JobID, UnitID: stackID})
	if errors.Is(err, pgx.ErrNoRows) {
		return stack.ErrJobClaimEnded
	}

	if err != nil {
		return fmt.Errorf("select job claim: %w", err)
	}

	return checkClaimRow(ctx, s.queries, jobClaimRow(row), u.JobClaim)
}

// bindJobClaim returns the live claim of the job jobID of the stack stackID,
// for the start of an update by that job. It returns stack.ErrJobNotLive when
// the job has no live claim, and the zero claim for an empty jobID.
// It holds the row of the job
// and the row of the operation until the transaction ends, so that a cancel,
// a takeover and a move to another phase wait for the write.
func bindJobClaim(ctx context.Context, q *db.Queries, stackID, jobID string) (stack.JobClaim, error) {
	none := stack.JobClaim{Operation: "", Token: 0, Fence: 0}

	if jobID == "" {
		return none, nil
	}

	row, err := q.GetJobClaimForShare(ctx, db.GetJobClaimForShareParams{ID: jobID, UnitID: stackID})
	if errors.Is(err, pgx.ErrNoRows) {
		return none, stack.ErrJobNotLive
	}

	if err != nil {
		return none, fmt.Errorf("select job claim: %w", err)
	}

	nowMs, err := q.DatabaseNowMs(ctx)
	if err != nil {
		return none, fmt.Errorf("read database clock: %w", err)
	}

	claim, live := jobClaimRow(db.GetJobClaimRow(row)).Live(nowMs)
	if !live {
		return none, stack.ErrJobNotLive
	}

	return claim, nil
}

// updateJob is the job that started an update, with the claim that it had at
// the start. The ID is empty for an update that no job started.
type updateJob struct {
	id    string
	claim stack.JobClaim
}

// checkUpdateJob returns stack.ErrJobClaimEnded unless the claim of by, the
// job that started an update of the stack stackID, still lives. An update that
// no job started passes. It holds the row of the job
// and the row of the operation until the transaction ends, so that a cancel,
// a takeover and a move to another phase wait for the write.
//
// Defense in depth: the update service makes the same check before it writes a
// blob, and the authentication of the job token checked the claim at the start.
// This check stays in the transaction of the write, so that a job that ends
// after those checks cannot write, and it does not rely on them.
func checkUpdateJob(ctx context.Context, q *db.Queries, stackID string, by updateJob) error {
	if by.id == "" {
		return nil
	}

	row, err := q.GetJobClaimForShare(ctx, db.GetJobClaimForShareParams{ID: by.id, UnitID: stackID})
	if errors.Is(err, pgx.ErrNoRows) {
		return stack.ErrJobClaimEnded
	}

	if err != nil {
		return fmt.Errorf("select job claim: %w", err)
	}

	return checkClaimRow(ctx, q, jobClaimRow(db.GetJobClaimRow(row)), by.claim)
}

// checkClaimRow returns stack.ErrJobClaimEnded unless row is the claim held,
// and lives at the clock of the database.
func checkClaimRow(ctx context.Context, q *db.Queries, row codec.JobClaimRow, held stack.JobClaim) error {
	nowMs, err := q.DatabaseNowMs(ctx)
	if err != nil {
		return fmt.Errorf("read database clock: %w", err)
	}

	if claim, live := row.Live(nowMs); !live || claim != held {
		return stack.ErrJobClaimEnded
	}

	return nil
}

// checkSaveOwner verifies the stored job claim for a leased save. An
// audited end before start has no claim yet. Verify that the stored update
// never started before allowing that end.
func checkSaveOwner(ctx context.Context, q *db.Queries, stackID string, save updateSave) error {
	id := save.u.ID
	row, err := q.GetUpdateJob(ctx, db.GetUpdateJobParams{StackID: stackID, ID: id.String()})
	if errors.Is(err, pgx.ErrNoRows) {
		return stack.ErrUpdateNotFound
	}

	if err != nil {
		return fmt.Errorf("read job of update: %w", err)
	}

	if save.restore != nil && save.u.Status == stack.StatusCanceled && save.u.StartedAt.IsZero() {
		if stack.UpdateStatus(row.Status) != stack.StatusNotStarted {
			return stack.ErrWrongUpdateState
		}

		return nil
	}

	return checkUpdateJob(ctx, q, stackID, updateJob{
		id: row.JobID, claim: stack.JobClaim{Operation: row.JobOperation, Token: row.JobClaim, Fence: row.JobFence},
	})
}

// checkJobLease checks a write that the holder of the lease makes: the update
// runs under lease, and the claim of the job that started it still lives.
func checkJobLease(ctx context.Context, q *db.Queries, stackID string, id stack.UpdateID, lease []byte) error {
	by, err := readLease(ctx, q, stackID, id, lease)
	if err != nil {
		return err
	}

	return checkUpdateJob(ctx, q, stackID, by)
}

func jobClaimRow(row db.GetJobClaimRow) codec.JobClaimRow {
	return codec.JobClaimRow{
		JobState: row.JobState, Operation: row.OperationID, OperationState: row.OperationState,
		Owner: row.ClaimOwner.String, Token: row.ClaimToken, ExpiresAtMs: row.ClaimExpiresAtMs.Int64,
		Fence: row.FailoverVersion,
	}
}
