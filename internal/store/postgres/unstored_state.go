package postgres

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var _ workspace.UnstoredStateStore = (*Store)(nil)

// StoreUnstoredState implements workspace.UnstoredStateStore.
//
//nolint:cyclop,funlen,gocognit,gocritic,maintidx,revive,govet // The recovery write checks every condition in one fenced transaction.
func (s *Store) StoreUnstoredState(
	ctx context.Context, f namespace.Fence, in workspace.StoreUnstored,
) (workspace.Workspace, error) {
	if in.Workspace == "" || in.Job == "" || in.Attempt == "" || in.Invocation == "" || in.Actor == "" ||
		in.SHA256 == "" {
		return workspace.Workspace{}, fmt.Errorf("%w: incomplete recovery write", workspace.ErrInvalidState)
	}

	row, err := codec.FinalizeStateVersionRow(in.Version)
	if err != nil {
		return workspace.Workspace{}, err
	}
	if row.OriginJob != "" || row.OriginAttempt != "" {
		return workspace.Workspace{}, fmt.Errorf("%w: a recovery write has no job origin", workspace.ErrInvalidState)
	}

	var out workspace.Workspace
	entry := in.Audit

	err = s.inFencedAuditedTxWithThen(ctx, f, &entry, func(locked auditlock.Tx) error {
		q := locked.Queries()
		tx := s.publication(locked, f)
		wrow, err := tx.workspace(ctx, in.Workspace.String())
		if err != nil {
			return err
		}
		if entry.ObjectID != wrow.ID || entry.JobID != in.Job {
			return fmt.Errorf("%w: recovery write audit names another object", audit.ErrInvalidEntry)
		}
		nsID, err := q.GetNamespaceID(ctx, f.Namespace.String())
		if err != nil {
			return fmt.Errorf("read namespace ID: %w", err)
		}

		recRow, err := q.GetJobUnstoredState(ctx, db.GetJobUnstoredStateParams{
			Namespace: f.Namespace.String(), JobID: in.Job, AttemptID: in.Attempt, InvocationID: in.Invocation,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return workspace.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("read recovery file receipt: %w", err)
		}
		rec, err := unstoredReceiptOf(recRow)
		if err != nil {
			return err
		}
		if rec.Result != "kept" || rec.WorkspaceID != wrow.ID {
			return workspace.ErrUnstoredNotHeld
		}
		if rec.Timing == "late" {
			return workspace.ErrUnstoredLate
		}
		if rec.StoredVersionID != "" {
			return workspace.ErrUnstoredStored
		}
		if rec.SHA256 != in.SHA256 || rec.Size == nil || *rec.Size != in.Size {
			return workspace.ErrUnstoredNotNext
		}

		hold, err := q.GetUnstoredStoreHold(ctx, db.GetUnstoredStoreHoldParams{
			UnitID: wrow.ID, JobID: in.Job, Phase: int64(in.Phase),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return workspace.ErrUnstoredNotHeld
		}
		if err != nil {
			return fmt.Errorf("read recovery hold: %w", err)
		}
		if rec.ClaimID != hold.OperationID+"/"+strconv.FormatInt(hold.ClaimToken, 10) {
			return workspace.ErrUnstoredNotHeld
		}

		nowMs, err := storeNow(ctx, q)
		if err != nil {
			return err
		}
		terminal, err := q.JobTerminalInUnit(ctx, db.JobTerminalInUnitParams{JobID: in.Job, UnitID: wrow.ID})
		if err != nil {
			return fmt.Errorf("read job state: %w", err)
		}
		if !terminal {
			return workspace.ErrUnstoredNotHeld
		}
		part, err := q.JobPartClaimExists(ctx, db.JobPartClaimExistsParams{WorkspaceID: wrow.ID, JobID: in.Job})
		if err != nil {
			return fmt.Errorf("read apply claim of the job: %w", err)
		}
		if part {
			return workspace.ErrUnstoredClaimed
		}
		if _, err := q.GetCompetingChangeHoldClaim(ctx, db.GetCompetingChangeHoldClaimParams{
			WorkspaceID: wrow.ID, NowMs: nowMs,
		}); err == nil {
			return workspace.ErrUnstoredNotHeld
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read competing claim: %w", err)
		}
		if wrow.LockHolder != "" && wrow.LockJobID != in.Job {
			return workspace.ErrUnstoredNotHeld
		}
		if err := refuseUnlockedWriteUnderManualLock(ctx, q, wrow); err != nil {
			return err
		}
		if wrow.CurrentStateVersionID != in.Expected.String() {
			return workspace.ErrUnstoredNotNext
		}

		var current workspace.StateVersion
		hasCurrent := wrow.CurrentStateVersionID != ""
		if hasCurrent {
			curRow, err := q.GetStateVersion(ctx, wrow.CurrentStateVersionID)
			if err != nil {
				return fmt.Errorf("read current state version: %w", err)
			}
			current, err = stateFromRow(curRow)
			if err != nil {
				return err
			}
		}

		if in.MatchCurrent {
			if !hasCurrent || current.ID != in.Version.ID || current.Serial != row.Serial ||
				current.Lineage != row.Lineage || current.Size != row.Size || current.MD5 != in.Version.MD5 {
				return workspace.ErrUnstoredNotNext
			}
			n, err := q.MarkJobUnstoredStateStored(ctx, db.MarkJobUnstoredStateStoredParams{
				StoredVersionID: current.ID.String(), StoredBy: in.Actor, Namespace: f.Namespace.String(),
				JobID: in.Job, AttemptID: in.Attempt, InvocationID: in.Invocation,
			})
			if err != nil {
				return fmt.Errorf("mark recovery file stored: %w", err)
			}
			if n != 1 {
				return workspace.ErrUnstoredStored
			}
			out = workspaceFromRow(wrow, nsID)

			return nil
		}

		if hasCurrent {
			if row.Lineage != current.Lineage || row.Serial <= current.Serial {
				return workspace.ErrUnstoredNotNext
			}
		}

		pendingSV := in.Version
		pendingSV.Status = workspace.StatusPending
		pendingSV.FinalizedAt = time.Time{}
		pendingSV.Size = 0
		pendingSV.ClientEncrypted = workspace.ClientEncryptedUnknown
		pendingRow, err := codec.PendingStateVersionRow(pendingSV)
		if err != nil {
			return err
		}
		if err := insertStateVersion(ctx, q, pendingRow, ""); err != nil {
			return fmt.Errorf("create recovery state version: %w", err)
		}

		if err := writeFinalize(ctx, tx.unitStateTx, wrow, row); err != nil {
			if errors.Is(err, workspace.ErrUploadDenied) {
				return workspace.ErrUnstoredNotNext
			}

			return err
		}
		n, err := q.MarkJobUnstoredStateStored(ctx, db.MarkJobUnstoredStateStoredParams{
			StoredVersionID: row.ID, StoredBy: in.Actor, Namespace: f.Namespace.String(),
			JobID: in.Job, AttemptID: in.Attempt, InvocationID: in.Invocation,
		})
		if err != nil {
			return fmt.Errorf("mark recovery file stored: %w", err)
		}
		if n != 1 {
			return workspace.ErrUnstoredStored
		}

		wrow.CurrentStateVersionID = row.ID
		out = workspaceFromRow(wrow, nsID)

		return nil
	}, func(q *db.Queries) error {
		return finishCompletion(ctx, q, in.Version)
	})
	if err != nil {
		return workspace.Workspace{}, err
	}

	return out, nil
}
