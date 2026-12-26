package jobstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
)

// ActionRestoreJob is the action of the audit entry that a restore writes for
// each job that it ends.
const ActionRestoreJob = "restore:end-job"

// restorePage is the number of open jobs that EndRestored reads at a time.
const restorePage = 200

// maxRestorePhases is the most phases of one job whose operations a restore
// cancels. No job kind has more than two phases.
const maxRestorePhases = 16

// reasonRestoredDamaged is the reason in the audit entry of a job that a
// restore ended and whose stored record does not decode.
const reasonRestoredDamaged = "a restore ended this job: the stored record of the job does not decode"

// RestoreTx is the part of the swap transaction of a restore that EndRestored
// needs. Each method reads and writes the restored data.
type RestoreTx interface {
	CloseTx
	// OpenJobs returns at most limit jobs that did not end, with an ID after
	// after, in the order of the ID. It selects them by the state column.
	OpenJobs(ctx context.Context, after job.ID, limit int) ([]Row, error)
	// OperationByKey returns the durable operation with the start key key,
	// and false when none exists.
	OperationByKey(ctx context.Context, key string) (durable.ID, bool, error)
	// CancelOperation applies the rules of durable.Store.Cancel to the
	// operation id.
	CancelOperation(ctx context.Context, id durable.ID) error
	// LockUnit sets the lock of a restore on the unit of l when the tool of the
	// unit has such a lock and no restore locked the unit before. It does
	// nothing for each other unit. It reports whether it set the lock.
	LockUnit(ctx context.Context, l UnitLock) (bool, error)
	// AppendAudit appends the entries to the audit chain of the namespace.
	AppendAudit(ctx context.Context, e []audit.Entry) error
}

// Ended counts the jobs that EndRestored ended, by their new state.
type Ended struct {
	Canceled int64
	Failed   int64
}

// UnitLock names a unit that a restore locks, because a job changed it and gave
// no result.
type UnitLock struct {
	UnitID  string
	Job     job.ID
	Restore string
	At      time.Time
}

// EndRestored ends the jobs of the restored data that a restore must end, in
// the swap transaction tx, and returns their counts. restore is the ID of the
// restore, or empty for a swap that no restore operation started.
//
// The backup can hold a job that a person canceled, or that ran to its end,
// after the backup. The job is open again in the restored data, and its
// approvals too. Without this step the next reconcile dispatches such an apply
// with no new act of a person. So the restore ends each open job that
// job.Job.EndsAtRestore names, and writes the mark of the restore on each open
// job.
//
// The state column selects the jobs. A job that ended stays as it is, also
// when its body does not decode. An open job whose body does not decode can be
// an apply, so the restore ends it too, and one damaged body never fails the
// restore.
//
// The caller runs EndRestored after the copy of the durable operations. The
// copy keeps the operations of the installation before the swap, and one of
// them can belong to a job that this step ends.
func EndRestored(ctx context.Context, tx RestoreTx, restore string) (Ended, error) {
	var ended Ended

	now, err := tx.Now(ctx)
	if err != nil {
		return ended, err
	}

	var after job.ID

	for {
		rows, err := tx.OpenJobs(ctx, after, restorePage)
		if err != nil {
			return ended, err
		}

		for i := range rows {
			state, err := settleRestored(ctx, tx, &rows[i], restore, now)
			if err != nil {
				return ended, fmt.Errorf("settle restored job %s: %w", rows[i].ID, err)
			}

			if state == job.StateCanceled {
				ended.Canceled++
			} else if state != "" {
				ended.Failed++
			}
		}

		if len(rows) < restorePage {
			return ended, nil
		}

		after = rows[len(rows)-1].ID
	}
}

// settleRestored writes the mark of the restore on the open job of r, and ends
// the job when it must end. It returns the state of a job that
// it ended, and an empty state for each other job.
func settleRestored(ctx context.Context, tx RestoreTx, r *Row, restore string, now time.Time) (job.State, error) {
	// Defense in depth: OpenJobs selects the open jobs too. This check stays so
	// that a query of an adapter that gives an ended job cannot change it.
	if r.State.Terminal() {
		return "", nil
	}

	mark := &job.RestoreMark{Restore: restore, At: now, State: r.State}

	j, err := jobOf(r)
	if err != nil || mark.Validate() != nil {
		return job.StateFailed, endDamagedRow(ctx, tx, r, restore, now)
	}

	next := cloneJob(&j)
	next.Restored = mark
	next.Version, next.UpdatedAt = j.Version+1, now

	if !j.EndsAtRestore() {
		return "", update(ctx, tx, &next, j.Version)
	}

	next.State, next.Reason = j.AfterRestore()
	next.Wait, next.WaitsFor, next.StateChangedAt = job.WaitNone, "", now

	if next.Current < len(next.Phases) && !next.Phases[next.Current].StartedAt.IsZero() {
		next.Phases[next.Current].FinishedAt = now
	}

	t := transition{from: j.State, next: &next, at: now, by: ""}
	if err := updateAndNotify(ctx, tx, t, j.Version); err != nil {
		return "", err
	}

	if err := replaceOperations(ctx, tx, &next); err != nil {
		return "", err
	}

	e := restoredEntry(r, next.Reason, now)
	e.Object, e.ObjectID = j.Spec.Unit.String(), j.Spec.Unit.UnitID()

	// The state of the backup does not hold what the job did. So the next change
	// must wait for a person. A write-back changes the code in git and no state.
	if _, began := j.ChangeBegan(); began && j.Spec.Executor != job.ExecutorWriteBack {
		if err := lockRestored(ctx, tx, r, &e, restore); err != nil {
			return "", err
		}
	}

	return next.State, tx.AppendAudit(ctx, []audit.Entry{e})
}

// replaceOperations cancels the operations of the phases of j, a job that the
// restore ended, and then starts the cleanup of a write-back that needs one.
// The start key of the cleanup holds the time of this end, so an operation of
// an earlier end does not stand in for it.
func replaceOperations(ctx context.Context, tx RestoreTx, j *job.Job) error {
	if err := cancelRestored(ctx, tx, j.ID, len(j.Phases)); err != nil {
		return err
	}

	if !j.NeedsAbandon() {
		return nil
	}

	return followUp(ctx, tx, j, job.KindAbandon)
}

// endDamagedRow ends the open job of r, whose body does not decode. The body
// stays as it is, so the job gets no mark and no new reason: the audit entry
// is the record.
func endDamagedRow(ctx context.Context, tx RestoreTx, r *Row, restore string, now time.Time) error {
	next := *r
	next.State, next.Wait, next.Version = job.StateFailed, job.WaitNone, r.Version+1
	next.UpdatedMs, next.StateChangedMs = now.UnixMilli(), now.UnixMilli()

	if err := updateRow(ctx, tx, next, r.Version); err != nil {
		return err
	}

	if err := cancelRestored(ctx, tx, r.ID, r.Phase+1); err != nil {
		return err
	}

	// The steps of the job do not decode, so the columns decide: a phase that
	// changes the unit and that a runner had can have begun.
	e := restoredEntry(r, reasonRestoredDamaged, now)

	if r.Changes && (r.State == job.StateRunning || r.State == job.StateCanceling) {
		if err := lockRestored(ctx, tx, r, &e, restore); err != nil {
			return err
		}
	}

	return tx.AppendAudit(ctx, []audit.Entry{e})
}

// reasonRestoreLocked ends the reason of the audit entry of a job whose
// workspace the restore locked.
const reasonRestoreLocked = "; the restore locked the workspace: examine its resources, then use force-unlock"

// lockRestored sets the lock of the restore on the unit of r, and says so in e,
// the audit entry of the job.
func lockRestored(ctx context.Context, tx RestoreTx, r *Row, e *audit.Entry, restore string) error {
	locked, err := tx.LockUnit(ctx, UnitLock{UnitID: r.UnitID, Job: r.ID, Restore: restore, At: e.At})
	if err != nil {
		return err
	}

	if locked {
		e.Reason += reasonRestoreLocked
	}

	return nil
}

// cancelRestored cancels the open operations of the first phases of the job
// id. It finds them by their start key and not by the ID in the job: the copy
// can hold an operation that started after the backup, and the job of the
// backup does not name it. Without this step a runner could still claim it.
func cancelRestored(ctx context.Context, tx RestoreTx, id job.ID, phases int) error {
	// The count of the phases comes from the backup, so it has a limit here.
	for phase := range min(phases, maxRestorePhases) {
		op, found, err := tx.OperationByKey(ctx, job.PhaseKey(id, phase))
		if err != nil {
			return err
		}

		if !found {
			continue
		}

		err = tx.CancelOperation(ctx, op)
		if err != nil && !errors.Is(err, durable.ErrFinished) && !errors.Is(err, durable.ErrNotFound) {
			return fmt.Errorf("cancel %s: %w", op, err)
		}
	}

	return nil
}

// restoredEntry returns the audit entry of the end of the job of r. The server
// acts on its own here.
func restoredEntry(r *Row, reason string, now time.Time) audit.Entry {
	// The reason can name a step of the backup.
	if audit.ValidateReason(reason) != nil {
		reason = job.ReasonRestored
	}

	return audit.Entry{
		At:            now,
		Namespace:     r.Namespace,
		Subject:       history.ServerSubject,
		IDPSubject:    "",
		TokenID:       "",
		Action:        ActionRestoreJob,
		Object:        "job " + string(r.ID),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         string(r.ID),
		Reason:        reason,
		Origin:        nil,
	}
}
