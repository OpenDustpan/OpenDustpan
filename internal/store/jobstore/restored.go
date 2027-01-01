package jobstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/workspace"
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
	Cause   workspace.RestoreLockCause
	Restore string
	At      time.Time
}

// LiveJobs holds what the jobs of the data that a restore replaces did, by the
// job ID. It has no entry for a job with no change.
type LiveJobs map[job.ID]job.LiveJob

// Add reads r, the row of an open job of the data that a restore replaces. A
// row that does not decode never stops the restore: its entry says that nobody
// knows what the job did.
func (l LiveJobs) Add(r *Row) {
	j, err := jobOf(r)
	if err != nil || !slices.Contains(job.States(), r.State) {
		l[r.ID] = job.LiveJob{State: "", Step: "", Branch: ""}

		return
	}

	live := job.LiveChange(&j)
	if live == nil {
		return
	}

	// A value that the mark cannot hold must not make the job of the backup look
	// damaged.
	if live.Validate() != nil {
		*live = job.LiveJob{State: "", Step: "", Branch: ""}
	}

	l[r.ID] = *live
}

// mark returns the mark of the restore on the open job of r at the time now.
func (l LiveJobs) mark(r *Row, restore string, now time.Time) *job.RestoreMark {
	m := &job.RestoreMark{Restore: restore, At: now, State: r.State, Live: nil}
	if live, ok := l[r.ID]; ok {
		m.Live = &live
	}

	return m
}

// EndRestored ends the jobs of the restored data that a restore must end, in
// the swap transaction tx, and returns their counts. restore is the ID of the
// restore, or empty for a swap that no restore operation started. live is what
// the jobs did in the data that this swap replaces.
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
func EndRestored(ctx context.Context, tx RestoreTx, restore string, live LiveJobs) (Ended, error) {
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
			state, err := settleRestored(ctx, tx, &rows[i], live.mark(&rows[i], restore, now))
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

// settleRestored writes mark, the mark of the restore, on the open job of r, and
// ends the job when it must end. It returns the state of a job that it ended,
// and an empty state for each other job.
func settleRestored(ctx context.Context, tx RestoreTx, r *Row, mark *job.RestoreMark) (job.State, error) {
	// Defense in depth: OpenJobs selects the open jobs too. This check stays so
	// that a query of an adapter that gives an ended job cannot change it.
	if r.State.Terminal() {
		return "", nil
	}

	now := mark.At

	j, err := jobOf(r)
	if err != nil || mark.Validate() != nil {
		return job.StateFailed, endDamagedRow(ctx, tx, r, mark)
	}

	next := cloneJob(&j)
	next.Restored = mark
	next.Version, next.UpdatedAt = j.Version+1, now

	if !j.EndsAtRestore() {
		mark.Live = nil

		return "", update(ctx, tx, &next, j.Version)
	}

	next.State, next.Reason = j.AfterRestore(mark.Live)
	next.Wait, next.WaitsFor = job.WaitNone, ""

	if next.Current < len(next.Phases) && !next.Phases[next.Current].StartedAt.IsZero() {
		next.Phases[next.Current].FinishedAt = now
	}

	err = moveEffects(ctx, tx, move{cur: &j, next: &next, event: "", end: nil, at: now}, func() error {
		return cancelRestored(ctx, tx, j.ID, len(j.Phases))
	})
	if err != nil {
		return "", err
	}

	t := transition{from: j.State, next: &next, at: now, by: ""}
	if err := updateAndNotify(ctx, tx, t, j.Version); err != nil {
		return "", err
	}

	e := restoredEntry(r, next.Reason, now)
	e.Object, e.ObjectID = j.Spec.Unit.String(), j.Spec.Unit.UnitID()

	// The restored state does not hold what the job did. So the next change must
	// wait for a person. A write-back changes the code in git and no state.
	if _, began := j.RestoreChangeStep(); j.Spec.Executor != job.ExecutorWriteBack {
		if err := lockRestored(ctx, tx, r, &e, lockWhen{began: began, mark: mark}); err != nil {
			return "", err
		}
	}

	return next.State, tx.AppendAudit(ctx, []audit.Entry{e})
}

// endDamagedRow ends the open job of r, whose body does not decode. The body
// stays as it is, so the job gets no mark and no new reason: the audit entry
// is the record. Its proxy logs do not decode either, so they stay open.
//
// The kind of the executor does not decode either. A live commit shows a
// write-back, which needs no lock. When the live record does not decode too, a
// change can have begun, so the restore locks the workspace.
func endDamagedRow(ctx context.Context, tx RestoreTx, r *Row, mark *job.RestoreMark) error {
	next, now := *r, mark.At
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
	e := restoredEntry(r, damagedReason(mark.Live), now)
	when := lockWhen{began: r.Changes && (r.State == job.StateRunning || r.State == job.StateCanceling), mark: mark}

	if err := lockRestored(ctx, tx, r, &e, when); err != nil {
		return err
	}

	return tx.AppendAudit(ctx, []audit.Entry{e})
}

// reasonRestoreLocked ends the reason of the audit entry of a job whose
// workspace the restore locked.
const reasonRestoreLocked = "; the restore locked the workspace: examine its resources, then use force-unlock"

// damagedReason returns the reason in the audit entry of a job whose record in
// the backup does not decode. live is what the job did in the replaced data.
func damagedReason(live *job.LiveJob) string {
	switch {
	case live == nil:
		return reasonRestoredDamaged
	case live.State == "":
		return reasonRestoredDamaged + ", and its live state could not be read"
	case live.Step != "":
		return fmt.Sprintf("%s. On the live server its step %q had begun, and the result is not known",
			reasonRestoredDamaged, live.Step)
	default:
		return reasonRestoredDamaged + ". On the live server it was in a phase that changes resources"
	}
}

// lockWhen is what a restore knows about the change of a job. began says that the
// change had begun in the backup.
type lockWhen struct {
	began bool
	mark  *job.RestoreMark
}

// cause returns why the restore locks the workspace of the job, and false when no
// change of the job can have begun. A live change with a branch is a commit in
// git, which changes no workspace.
func (w lockWhen) cause() (workspace.RestoreLockCause, bool) {
	live := w.mark.Live

	switch {
	case w.began:
		return workspace.RestoreLockNoResult, true
	case !live.ChangeBegan() || live.Branch != "":
		return workspace.RestoreLockNoResult, false
	case live.State == "":
		return workspace.RestoreLockLiveUnknown, true
	default:
		return workspace.RestoreLockLiveChange, true
	}
}

// lockRestored sets the lock of the restore on the unit of r when a change of the
// job began or can have begun, and says so in e, the audit entry of the job.
func lockRestored(ctx context.Context, tx RestoreTx, r *Row, e *audit.Entry, when lockWhen) error {
	cause, ok := when.cause()
	if !ok {
		return nil
	}

	locked, err := tx.LockUnit(ctx, UnitLock{
		UnitID: r.UnitID, Job: r.ID, Cause: cause, Restore: when.mark.Restore, At: e.At,
	})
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
