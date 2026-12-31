package postgres

import (
	"context"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// refusalWriteTimeout bounds the best-effort record of a refused state write.
const refusalWriteTimeout = 5 * time.Second

// recordFinalizeRefusal marks the live hold of the attempt that declared the
// state version as refused. The failed finalize ran in its own transaction, so
// this record is a second, best-effort transaction that never changes the
// refusal the caller returns. It needs the origin job and attempt that the
// declaration stored, never a value from the request.
func (s *Store) recordFinalizeRefusal(
	ctx context.Context, fence namespace.Fence, unitID, jobID, attempt string,
) {
	if unitID == "" || jobID == "" || attempt == "" {
		return
	}

	sep := strings.LastIndexByte(attempt, '/')
	if sep <= 0 || sep == len(attempt)-1 {
		return
	}

	operation := attempt[:sep]
	token, err := strconv.ParseInt(attempt[sep+1:], 10, 64)
	if err != nil || token < 1 {
		return
	}

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refusalWriteTimeout)
	defer cancel()

	ignoreRefusalWriteError(s.inFencedTx(
		writeCtx,
		fence,
		func(q *db.Queries) error {
			_, markErr := q.MarkChangeHoldRefused(writeCtx, db.MarkChangeHoldRefusedParams{
				UnitID: unitID, JobID: jobID, OperationID: operation, ClaimToken: token,
				Namespace: fence.Namespace.String(),
			})

			return markErr
		},
	))
}

// recordCheckpointRefusal marks the hold of the update that the server refused
// to save. The job and claim come from the stored update row, never from the
// request.
func (s *Store) recordCheckpointRefusal(
	ctx context.Context, fence namespace.Fence, ref stack.Ref, update stack.UpdateID,
) {
	if update == "" {
		return
	}

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refusalWriteTimeout)
	defer cancel()

	ignoreRefusalWriteError(s.inFencedTx(
		writeCtx,
		fence,
		func(q *db.Queries) error {
			stackID, err := placedStackIDFor(writeCtx, q, ref)
			if err != nil {
				return err
			}

			row, err := q.GetUpdateJob(writeCtx, db.GetUpdateJobParams{StackID: stackID, ID: update.String()})
			if err != nil || row.JobID == "" || row.JobOperation == "" || row.JobClaim < 1 {
				return err
			}

			_, markErr := q.MarkChangeHoldRefused(writeCtx, db.MarkChangeHoldRefusedParams{
				UnitID: stackID, JobID: row.JobID, OperationID: row.JobOperation, ClaimToken: row.JobClaim,
				Namespace: fence.Namespace.String(),
			})

			return markErr
		},
	))
}

// ignoreRefusalWriteError discards the result of a best-effort refusal record.
func ignoreRefusalWriteError(error) {}
