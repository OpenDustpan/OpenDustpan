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
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var _ workspace.UnstoredStateStore = (*Store)(nil)

type unstoredStateTx struct {
	pub   publicationTx
	f     namespace.Fence
	in    *workspace.StoreUnstored
	row   codec.StateVersionRow
	wrow  db.Workspace
	nsID  string
	nowMs int64
}

// StoreUnstoredState implements workspace.UnstoredStateStore.
func (s *Store) StoreUnstoredState(
	ctx context.Context, f namespace.Fence, in *workspace.StoreUnstored,
) (workspace.Workspace, error) {
	if err := validateUnstoredStoreInput(in); err != nil {
		return workspace.Workspace{}, err
	}
	row, err := codec.FinalizeStateVersionRow(in.Version)
	if err != nil {
		return workspace.Workspace{}, err
	}
	if row.OriginJob != "" || row.OriginAttempt != "" {
		return workspace.Workspace{}, fmt.Errorf("%w: a recovery write has no job origin", workspace.ErrInvalidState)
	}

	var (
		out   workspace.Workspace
		entry = in.Audit
	)
	err = s.inFencedAuditedTxWithThen(ctx, f, &entry, func(locked auditlock.Tx) error {
		w := new(unstoredStateTx)
		w.pub, w.f, w.in, w.row = s.publication(locked, f), f, in, row
		if loadErr := w.load(ctx); loadErr != nil {
			return loadErr
		}
		if checkErr := w.check(ctx); checkErr != nil {
			return checkErr
		}
		var storeErr error
		if in.MatchCurrent {
			out, storeErr = w.storeCurrent(ctx)
		} else {
			out, storeErr = w.storeNext(ctx)
		}

		return storeErr
	}, func(q *db.Queries) error {
		return finishCompletion(ctx, q, in.Version)
	})
	if err != nil {
		return workspace.Workspace{}, err
	}

	return out, nil
}

func validateUnstoredStoreInput(in *workspace.StoreUnstored) error {
	if in == nil {
		return fmt.Errorf("%w: incomplete recovery write", workspace.ErrInvalidState)
	}
	if in.Workspace == "" || in.Job == "" || in.Attempt == "" || in.Invocation == "" || in.Actor == "" ||
		in.SHA256 == "" {
		return fmt.Errorf("%w: incomplete recovery write", workspace.ErrInvalidState)
	}

	return nil
}

func (t *unstoredStateTx) load(ctx context.Context) error {
	wrow, err := t.pub.workspace(ctx, t.in.Workspace.String())
	if err != nil {
		return err
	}
	if t.in.Audit.ObjectID != wrow.ID || t.in.Audit.JobID != t.in.Job {
		return fmt.Errorf("%w: recovery write audit names another object", audit.ErrInvalidEntry)
	}
	t.wrow = wrow
	nsID, err := t.pub.q.GetNamespaceID(ctx, t.f.Namespace.String())
	if err != nil {
		return fmt.Errorf("read namespace ID: %w", err)
	}
	t.nsID = nsID

	return nil
}

func (t *unstoredStateTx) check(ctx context.Context) error {
	rec, err := t.readReceipt(ctx)
	if err != nil {
		return err
	}
	if err := validateUnstoredReceipt(rec, t.in, t.wrow); err != nil {
		return err
	}

	return t.checkHold(ctx, rec)
}

func (t *unstoredStateTx) readReceipt(ctx context.Context) (job.UnstoredReceipt, error) {
	recRow, err := t.pub.q.GetJobUnstoredState(ctx, db.GetJobUnstoredStateParams{
		Namespace: t.f.Namespace.String(), JobID: t.in.Job, AttemptID: t.in.Attempt, InvocationID: t.in.Invocation,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return job.UnstoredReceipt{}, workspace.ErrNotFound
	}
	if err != nil {
		return job.UnstoredReceipt{}, fmt.Errorf("read recovery file receipt: %w", err)
	}

	return unstoredReceiptOf(recRow)
}

func validateUnstoredReceipt(rec job.UnstoredReceipt, in *workspace.StoreUnstored, wrow db.Workspace) error {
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

	return nil
}

func (t *unstoredStateTx) checkHold(ctx context.Context, rec job.UnstoredReceipt) error {
	if err := t.requireHold(ctx, rec); err != nil {
		return err
	}
	if err := t.requireJobEnded(ctx); err != nil {
		return err
	}

	return t.requireUnlocked(ctx)
}

func (t *unstoredStateTx) requireHold(ctx context.Context, rec job.UnstoredReceipt) error {
	hold, err := t.pub.q.GetUnstoredStoreHold(ctx, db.GetUnstoredStoreHoldParams{
		UnitID: t.wrow.ID, JobID: t.in.Job, Phase: int64(t.in.Phase),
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

	return nil
}

func (t *unstoredStateTx) requireJobEnded(ctx context.Context) error {
	q := t.pub.q
	nowMs, nowErr := storeNow(ctx, q)
	if nowErr != nil {
		return nowErr
	}
	t.nowMs = nowMs
	terminal, err := q.JobTerminalInUnit(ctx, db.JobTerminalInUnitParams{JobID: t.in.Job, UnitID: t.wrow.ID})
	if err != nil {
		return fmt.Errorf("read job state: %w", err)
	}
	if !terminal {
		return workspace.ErrUnstoredNotHeld
	}
	part, err := q.JobPartClaimExists(ctx, db.JobPartClaimExistsParams{WorkspaceID: t.wrow.ID, JobID: t.in.Job})
	if err != nil {
		return fmt.Errorf("read apply claim of the job: %w", err)
	}
	if part {
		return workspace.ErrUnstoredClaimed
	}

	return nil
}

func (t *unstoredStateTx) requireUnlocked(ctx context.Context) error {
	q := t.pub.q
	_, err := q.GetCompetingChangeHoldClaim(ctx, db.GetCompetingChangeHoldClaimParams{
		WorkspaceID: t.wrow.ID, NowMs: t.nowMs,
	})
	if err == nil {
		return workspace.ErrUnstoredNotHeld
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read competing claim: %w", err)
	}
	if t.wrow.LockHolder != "" && t.wrow.LockJobID != t.in.Job {
		return workspace.ErrUnstoredNotHeld
	}
	if err := refuseUnlockedWriteUnderManualLock(ctx, q, t.wrow); err != nil {
		return err
	}
	if t.wrow.CurrentStateVersionID != t.in.Expected.String() {
		return workspace.ErrUnstoredNotNext
	}

	return nil
}

func (t *unstoredStateTx) currentState(ctx context.Context) (workspace.StateVersion, bool, error) {
	if t.wrow.CurrentStateVersionID == "" {
		var none workspace.StateVersion

		return none, false, nil
	}
	curRow, err := t.pub.q.GetStateVersion(ctx, t.wrow.CurrentStateVersionID)
	if err != nil {
		return workspace.StateVersion{}, false, fmt.Errorf("read current state version: %w", err)
	}
	current, err := stateFromRow(curRow)

	return current, err == nil, err
}

func (t *unstoredStateTx) storeCurrent(ctx context.Context) (workspace.Workspace, error) {
	current, hasCurrent, err := t.currentState(ctx)
	if err != nil {
		return workspace.Workspace{}, err
	}
	in := t.in
	if !hasCurrent || current.ID != in.Version.ID || current.Serial != t.row.Serial ||
		current.Lineage != t.row.Lineage || current.Size != t.row.Size || current.MD5 != in.Version.MD5 {
		return workspace.Workspace{}, workspace.ErrUnstoredNotNext
	}
	if err := t.markStored(ctx, current.ID.String()); err != nil {
		return workspace.Workspace{}, err
	}

	return workspaceFromRow(t.wrow, t.nsID), nil
}

func (t *unstoredStateTx) storeNext(ctx context.Context) (workspace.Workspace, error) {
	current, hasCurrent, err := t.currentState(ctx)
	if err != nil {
		return workspace.Workspace{}, err
	}
	if hasCurrent && (t.row.Lineage != current.Lineage || t.row.Serial <= current.Serial) {
		return workspace.Workspace{}, workspace.ErrUnstoredNotNext
	}
	if err := t.createPending(ctx); err != nil {
		return workspace.Workspace{}, err
	}
	if err := t.markStored(ctx, t.row.ID); err != nil {
		return workspace.Workspace{}, err
	}
	t.wrow.CurrentStateVersionID = t.row.ID

	return workspaceFromRow(t.wrow, t.nsID), nil
}

func (t *unstoredStateTx) createPending(ctx context.Context) error {
	pendingSV := t.in.Version
	pendingSV.Status = workspace.StatusPending
	pendingSV.FinalizedAt = time.Time{}
	pendingSV.Size = 0
	pendingSV.ClientEncrypted = workspace.ClientEncryptedUnknown
	pendingRow, err := codec.PendingStateVersionRow(pendingSV)
	if err != nil {
		return err
	}
	if err := insertStateVersion(ctx, t.pub.q, pendingRow, ""); err != nil {
		return fmt.Errorf("create recovery state version: %w", err)
	}
	if err := writeFinalize(ctx, t.pub.unitStateTx, t.wrow, t.row); err != nil {
		if errors.Is(err, workspace.ErrUploadDenied) {
			return workspace.ErrUnstoredNotNext
		}

		return err
	}

	return nil
}

func (t *unstoredStateTx) markStored(ctx context.Context, versionID string) error {
	n, err := t.pub.q.MarkJobUnstoredStateStored(ctx, db.MarkJobUnstoredStateStoredParams{
		StoredVersionID: versionID, StoredBy: t.in.Actor, Namespace: t.f.Namespace.String(),
		JobID: t.in.Job, AttemptID: t.in.Attempt, InvocationID: t.in.Invocation,
	})
	if err != nil {
		return fmt.Errorf("mark recovery file stored: %w", err)
	}
	if n != 1 {
		return workspace.ErrUnstoredStored
	}

	return nil
}
