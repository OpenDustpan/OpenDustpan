package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// InsertHold implements jobstore.HoldTx.
func (t *jobTx) InsertHold(ctx context.Context, ns namespace.Name, tool string, h *changehold.Hold) error {
	// Defense in depth: jobstore builds the hold from a checked job. This check
	// relies on nothing before it, so no caller stores a hold that a later read
	// refuses.
	if err := h.Validate(); err != nil {
		return err
	}

	n, err := t.q.InsertChangeHold(ctx, db.InsertChangeHoldParams{
		UnitID: h.UnitID, Cause: string(h.Cause), JobID: h.Job, Phase: int64(h.Phase), Namespace: ns.String(),
		Tool: tool, OperationID: h.Operation, ClaimToken: h.Token, StartedAtMs: codec.Millis(h.StartedAt),
		BaseStateVersionID: h.BaseStateVersionID,
	})
	if err != nil {
		return fmt.Errorf("insert change hold: %w", err)
	}

	// Defense in depth: the fence of the claim refuses a phase that ended. This
	// check does not rely on it: no change starts when its hold does not stand.
	if n != 1 {
		return fmt.Errorf("%w: the hold of the phase opened or ended", job.ErrConflict)
	}

	return nil
}

// StandingHolds implements jobstore.HoldTx.
func (t *jobTx) StandingHolds(ctx context.Context, unitID string, now time.Time) ([]changehold.Row, error) {
	return standingHolds(ctx, t.q, unitID, now)
}

// ConfirmHold implements jobstore.HoldTx.
func (t *jobTx) ConfirmHold(
	ctx context.Context, key changehold.Key, claim durable.Claim, at time.Time,
) (changehold.ConfirmResult, error) {
	params := db.GetChangeHoldForConfirmParams{
		UnitID: key.UnitID, Cause: string(key.Cause), JobID: key.Job, Phase: int64(key.Phase),
		OperationID: string(claim.Operation), ClaimToken: claim.Token,
	}
	state, err := t.q.GetChangeHoldForConfirm(ctx, params)
	if errors.Is(err, sql.ErrNoRows) {
		return changehold.ConfirmOpened, nil
	}
	if err != nil {
		return "", fmt.Errorf("read change hold for confirmation: %w", err)
	}

	result := changehold.ConfirmMissing
	if state.StateRefused != 0 {
		result = changehold.ConfirmRefused
	}
	if state.StateStored == 0 || state.StateRefused != 0 {
		return result, nil
	}

	n, err := t.q.ConfirmChangeHold(ctx, db.ConfirmChangeHoldParams{
		EndedAtMs: sql.NullInt64{Int64: codec.Millis(at), Valid: true}, UnitID: key.UnitID,
		Cause: string(key.Cause), JobID: key.Job, Phase: int64(key.Phase),
		OperationID: string(claim.Operation), ClaimToken: claim.Token,
	})
	if err != nil {
		return "", fmt.Errorf("confirm change hold: %w", err)
	}
	if n != 1 {
		return changehold.ConfirmOpened, nil
	}

	return changehold.ConfirmConfirmed, nil
}

// RecordHoldResult implements jobstore.HoldTx.
func (t *jobTx) RecordHoldResult(ctx context.Context, key changehold.Key, claim durable.Claim, state job.State) error {
	err := t.q.RecordAcceptedChangeResult(ctx, db.RecordAcceptedChangeResultParams{
		AcceptedOutcome: string(state),
		UnitID:          key.UnitID,
		Cause:           string(key.Cause),
		JobID:           key.Job,
		Phase:           int64(key.Phase),
		OperationID:     string(claim.Operation),
		ClaimToken:      claim.Token,
	})
	if err != nil {
		return fmt.Errorf("record accepted result of change: %w", err)
	}

	return nil
}

// OpenHold implements jobstore.HoldTx.
func (t *jobTx) OpenHold(
	ctx context.Context, key changehold.Key, code changehold.OpenCode, at time.Time,
) (bool, error) {
	return openChangeHold(ctx, t.q, key, code, at)
}

func (t restoreJobTx) OpenHold(
	ctx context.Context, key changehold.Key, code changehold.OpenCode, at time.Time,
) (bool, error) {
	return openChangeHold(ctx, t.q, key, code, at)
}

func openChangeHold(
	ctx context.Context,
	q *db.Queries,
	key changehold.Key,
	code changehold.OpenCode,
	at time.Time,
) (bool, error) {
	n, err := q.OpenChangeHold(ctx, db.OpenChangeHoldParams{
		OpenedAtMs: sql.NullInt64{Int64: codec.Millis(at), Valid: true}, OpenCode: string(code),
		UnitID: key.UnitID, Cause: string(key.Cause), JobID: key.Job, Phase: int64(key.Phase),
	})
	if err != nil {
		return false, fmt.Errorf("open change hold: %w", err)
	}

	return n == 1, nil
}

// CheckForceUnlock checks each repeat and force-unlock without a reason.
// A repeat writes nothing, so this is its only check.
func (s *Store) CheckForceUnlock(ctx context.Context, w workspace.Workspace) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return refuseForceUnlock(ctx, s.queries, w, nil)
}

// refuseForceUnlock checks the stored lock before either ordinary force
// write. A hold can open after admission but before this transaction.
// An authorized release already ended its holds in this transaction.
func refuseForceUnlock(ctx context.Context, q *db.Queries, w workspace.Workspace, entry *audit.Entry) error {
	now, err := databaseNow(ctx, q)
	if err != nil {
		return err
	}

	rows, err := standingHolds(ctx, q, w.ID.String(), now)
	if err != nil {
		return err
	}

	held := changehold.RefuseOpen(rows, holdUnitOfWorkspace(w.Ref, w.ID.String()), now)
	if !errors.Is(held, changehold.ErrHeld) {
		return held
	}
	if !changehold.CanRemoveOtherLock(ctx, &w, rows, now, entry) {
		return fmt.Errorf("%w: %w", workspace.ErrLocked, held)
	}
	claimErr := checkHoldReleaseClaims(ctx, q, w.ID)
	if errors.Is(claimErr, changehold.ErrInUse) {
		return fmt.Errorf("%w: %w", workspace.ErrLocked, claimErr)
	}

	return claimErr
}

// refuseUnderHold returns an error that matches base and changehold.ErrHeld when
// a change hold of the unit u stops the write w, in the transaction of the
// write. A read that fails refuses the write.
//
// Defense in depth: the runner starts no second job for a unit, and the tool
// lock stops most writers. This check relies on neither, because the job of a
// hold can have no lock at all.
func refuseUnderHold(ctx context.Context, q *db.Queries, w changehold.Write, u changehold.Unit, base error) error {
	held, err := q.HasStandingChangeHold(ctx, u.ID)
	if err != nil {
		return fmt.Errorf("look for a change hold: %w", err)
	}

	if !held {
		return nil
	}

	now, err := databaseNow(ctx, q)
	if err != nil {
		return err
	}

	rows, err := standingHolds(ctx, q, u.ID, now)
	if err != nil {
		return err
	}

	err = changehold.Refuse(rows, w, u, now)
	if errors.Is(err, changehold.ErrHeld) {
		return fmt.Errorf("%w: %w", base, err)
	}

	return err
}

// refusePulumiCancel guards the writes of the tool in their transactions.
// The internal cleanup of an import or restore must still be able to end it.
func refusePulumiCancel(ctx context.Context, q *db.Queries, ref stack.Ref, id string) error {
	if !changehold.IsPulumiCancel(ctx) {
		return nil
	}

	now, err := databaseNow(ctx, q)
	if err != nil {
		return err
	}

	rows, err := standingHolds(ctx, q, id, now)
	if err != nil {
		return err
	}

	return changehold.RefuseOpen(rows, holdUnitOfStack(ref, id), now)
}

// OpenUnitHolds implements changehold.UnitReader. One query reads a whole
// page, including units with more than one open hold.
func (s *Store) OpenUnitHolds(ctx context.Context, ns string, ids []string) ([]changehold.UnitOpening, error) {
	if len(ids) == 0 {
		return nil, nil
	}

	// Defense in depth: bound the query without relying on the HTTP page limit.
	if !changehold.KnownUnitIDs(ids, inventory.MaxUnitQueryLimit) {
		return nil, changehold.ErrInvalid
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.queries.ListOpenUnitHolds(ctx, db.ListOpenUnitHoldsParams{Namespace: ns, UnitIds: ids})
	if err != nil {
		return nil, fmt.Errorf("list open holds of units: %w", err)
	}

	out := make([]changehold.UnitOpening, len(rows))
	for i := range rows {
		r := &rows[i]
		out[i] = changehold.UnitOpening{
			UnitID: r.UnitID, Reference: r.Tool + ":" + r.Namespace + "/" + r.Name,
			OpenedAt: holdTime(r.OpenedAtMs), Reason: changehold.OpenCode(r.OpenCode),
		}
		if !out[i].Reason.Valid() || out[i].OpenedAt.IsZero() {
			return nil, changehold.ErrInvalid
		}
	}

	return out, nil
}

// standingHolds returns the holds of the unit unitID that did not end.
func standingHolds(ctx context.Context, q *db.Queries, unitID string, now time.Time) ([]changehold.Row, error) {
	stored, err := q.ListStandingChangeHolds(ctx, db.ListStandingChangeHoldsParams{
		NowMs: codec.Millis(now), UnitID: unitID,
	})
	if err != nil {
		return nil, fmt.Errorf("select change holds: %w", err)
	}

	rows := make([]changehold.Row, len(stored))

	for i := range stored {
		r := &stored[i]

		rows[i] = changehold.Row{
			Hold: changehold.Hold{
				Key: changehold.Key{
					UnitID: r.UnitID, Cause: changehold.Cause(r.Cause), Job: r.JobID, Phase: int(r.Phase),
				},
				Operation: r.OperationID, Token: r.ClaimToken, StartedAt: time.UnixMilli(r.StartedAtMs).UTC(),
				OpenedAt: holdTime(r.OpenedAtMs), OpenCode: changehold.OpenCode(r.OpenCode),
				EndedAt: holdTime(r.EndedAtMs), EndKind: changehold.EndKind(r.EndKind),
				EndedBy: r.EndedBy, EndReason: r.EndReason,
				StateStored: r.StateStored == 1, StateRefused: r.StateRefused == 1,
				BaseStateVersionID: r.BaseStateVersionID,
			},
			Lease:    changehold.Lease{Token: r.LeaseToken, Until: time.UnixMilli(r.LeaseUntilMs).UTC()},
			HasClaim: r.HasClaim, AcceptedOutcome: r.AcceptedOutcome,
		}
	}

	return rows, nil
}

// holdTime returns the time of a column of change_holds, or the zero time for
// NULL.
func holdTime(ms sql.NullInt64) time.Time {
	if !ms.Valid {
		return time.Time{}
	}

	return time.UnixMilli(ms.Int64).UTC()
}

// holdUnitOfWorkspace returns the unit of a refusal for the workspace id.
func holdUnitOfWorkspace(ref workspace.Ref, id string) changehold.Unit {
	return changehold.Unit{Noun: "Workspace", Namespace: ref.Namespace.String(), Name: ref.Name.String(), ID: id}
}

// holdUnitOfStack returns the unit of a refusal for the stack id.
func holdUnitOfStack(ref stack.Ref, id string) changehold.Unit {
	return changehold.Unit{
		Noun: "Stack", Namespace: ref.Namespace.String(), Name: ref.Project.String() + "/" + ref.Stack.String(), ID: id,
	}
}

// refuseWorkspaceDelete refuses the delete of the workspace id under a manual lock
// and under a change hold.
func refuseWorkspaceDelete(ctx context.Context, q *db.Queries, ref workspace.Ref, id string) error {
	if err := refuseWorkspaceDeleteUnderLock(ctx, q, ref); err != nil {
		return err
	}

	return refuseAnyUnderHold(ctx, q, holdUnitOfWorkspace(ref, id), workspace.ErrLocked)
}

// refuseToolLock refuses the save of w with a new tool lock under a manual lock
// and under a change hold.
func refuseToolLock(ctx context.Context, q *db.Queries, w workspace.Workspace) error {
	if err := refuseToolLockUnderManualLock(ctx, q, w); err != nil {
		return err
	}

	return refuseNewLockUnderHold(ctx, q, w)
}

// refuseNewLockUnderHold refuses the save of w when it takes a new state lock
// on a held workspace. A save under the lock that the workspace has already is
// not a new lock.
func refuseNewLockUnderHold(ctx context.Context, q *db.Queries, w workspace.Workspace) error {
	if !w.Lock.Locked() {
		return nil
	}

	plans, err := planLockUnderHold(ctx, q, w)
	if err != nil {
		return err
	}

	if plans {
		return nil
	}

	held := refuseUnderHold(ctx, q, changehold.Write{Job: w.Lock.JobID, NewClaim: false},
		holdUnitOfWorkspace(w.Ref, w.ID.String()), workspace.ErrLocked)
	if held == nil {
		return nil
	}

	stored, err := q.GetWorkspaceByID(ctx, w.ID.String())
	if err != nil {
		// The refusal stays: nothing proves that the lock is not new.
		return held
	}

	if stored.LockID != "" && stored.LockID == w.Lock.ID {
		return nil
	}

	return held
}

// planLockUnderHold reports whether the lock of w is of a job that plans now. A
// plan takes the state lock and changes nothing, so it goes on while a hold
// stands. The phase comes from the stored job and never from the request.
func planLockUnderHold(ctx context.Context, q *db.Queries, w workspace.Workspace) (bool, error) {
	if w.Lock.JobID == "" {
		return false, nil
	}

	plans, err := q.JobPlansUnit(ctx, db.JobPlansUnitParams{JobID: w.Lock.JobID, UnitID: w.ID.String()})
	if err != nil {
		return false, fmt.Errorf("read the phase of the job of the lock: %w", err)
	}

	return plans, nil
}

// refuseStateOfJob refuses a state write under the lock of a job, while a hold of
// another job stands on the workspace wrow. Only a job that runs a phase that
// changes resources goes on, so that it can save the result of its own apply.
//
// Defense in depth: the service refuses each state write of a phase that did not
// pass the apply decision. This check does not rely on it, because a hold lets
// the lock of a plan through.
func refuseStateOfJob(ctx context.Context, q *db.Queries, wrow db.Workspace) error {
	if wrow.LockJobID == "" {
		return nil
	}

	refuses, err := q.HoldRefusesStateOfJob(ctx, db.HoldRefusesStateOfJobParams{
		JobID: wrow.LockJobID, UnitID: wrow.ID,
	})
	if err != nil {
		return fmt.Errorf("read the phase of the job of the lock: %w", err)
	}

	if !refuses {
		return nil
	}

	ref := workspace.Ref{Namespace: namespace.Name(wrow.Namespace), Name: workspace.Name(wrow.Name)}

	return refuseAnyUnderHold(ctx, q, holdUnitOfWorkspace(ref, wrow.ID), workspace.ErrLocked)
}

// refuseAnyUnderHold is refuseUnderHold for a write that no job makes: a delete,
// an undelete and a rename.
func refuseAnyUnderHold(ctx context.Context, q *db.Queries, u changehold.Unit, base error) error {
	return refuseUnderHold(ctx, q, changehold.Write{Job: "", NewClaim: false}, u, base)
}

// ExpiredHolds implements jobstore.HoldTx.
func (t *jobTx) ExpiredHolds(
	ctx context.Context, after changehold.Key, limit int32, now time.Time,
) ([]changehold.Candidate, error) {
	rows, err := t.q.ListExpiredChangeHolds(ctx, db.ListExpiredChangeHoldsParams{
		AfterUnit: after.UnitID, AfterCause: string(after.Cause), AfterJob: after.Job, AfterPhase: int64(after.Phase),
		NowMs: codec.Millis(now), PageSize: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("select expired change holds: %w", err)
	}

	out := make([]changehold.Candidate, len(rows))
	for i, r := range rows {
		out[i] = changehold.Candidate{
			Key: changehold.Key{
				UnitID: r.UnitID, Cause: changehold.Cause(r.Cause), Job: r.JobID, Phase: int(r.Phase),
			},
			NamespaceID: r.NamespaceID, Tool: r.Tool,
		}
	}

	return out, nil
}

// HoldForOpening implements jobstore.HoldTx.
func (t *jobTx) HoldForOpening(ctx context.Context, in changehold.Opening) (*changehold.Hold, bool, error) {
	k := in.Candidate.Key
	row, err := t.q.GetChangeHoldForOpening(ctx, db.GetChangeHoldForOpeningParams{
		UnitID: k.UnitID, Cause: string(k.Cause), JobID: k.Job, Phase: int64(k.Phase),
		NamespaceID: in.Candidate.NamespaceID, Tool: in.Candidate.Tool,
		Namespace: in.Fence.Namespace.String(), UnitName: in.Unit.UnitName(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read change hold for opening: %w", err)
	}

	h := &changehold.Hold{
		Key: k, Operation: row.OperationID, Token: row.ClaimToken, StartedAt: time.UnixMilli(row.StartedAtMs).UTC(),
		OpenedAt: holdTime(row.OpenedAtMs), OpenCode: changehold.OpenCode(row.OpenCode),
		EndedAt: holdTime(row.EndedAtMs), EndKind: changehold.EndKind(row.EndKind),
		EndedBy: row.EndedBy, EndReason: row.EndReason,
		StateStored: row.StateStored == 1, StateRefused: row.StateRefused == 1,
		BaseStateVersionID: row.BaseStateVersionID,
	}
	if validateErr := h.Validate(); validateErr != nil {
		return nil, false, validateErr
	}

	return h, true, nil
}
