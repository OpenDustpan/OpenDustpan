package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// endCommit names one commit of a restore after its swap. A case stops the
// holder just after it.
type endCommit string

// The commits after the swap, of the path that succeeds and of the path that
// fails.
const (
	commitSwap        endCommit = "swap"
	commitFailure     endCommit = "failure record"
	commitAudit       endCommit = "audit entries"
	commitLeave       endCommit = "leave of maintenance mode"
	commitLeaveRecord endCommit = "record of the leave step"
	commitCleanup     endCommit = "cleanup"
	commitEnd         endCommit = "end of the row"
)

// errHookCorrupt is an after-apply error that no retry fixes.
var errHookCorrupt = fmt.Errorf("after-apply hook: %w", backup.ErrCorrupt)

// restoreEndCases stop the holder of a restore after each commit that follows
// its swap. Another worker must end the restore as the holder would have.
func restoreEndCases() []restoreCase {
	good := []endCommit{commitSwap, commitAudit, commitLeave, commitLeaveRecord, commitCleanup, commitEnd}
	failed := []endCommit{commitFailure, commitAudit, commitCleanup, commitEnd}
	limit := []endCommit{commitFailure, commitCleanup, commitEnd}
	cases := make([]restoreCase, 0, len(good)+len(failed)+len(limit))

	for _, at := range good {
		cases = append(cases, restoreCase{
			name: "a takeover after the " + string(at) + " ends the restore succeeded",
			test: func(t *testing.T, newStore RestoreFactory) {
				t.Helper()
				testTakeoverEndsSucceeded(t, newStore, at)
			},
		})
	}

	for _, at := range failed {
		cases = append(cases, restoreCase{
			name: "a takeover after the " + string(at) + " of a failure after the swap ends the restore failed",
			test: func(t *testing.T, newStore RestoreFactory) {
				t.Helper()
				testTakeoverEndsFailed(t, newStore, at)
			},
		})
	}

	for _, at := range limit {
		cases = append(cases, restoreCase{
			name: "a takeover after the " + string(at) + " of a cleanup at its limit ends the restore failed",
			test: func(t *testing.T, newStore RestoreFactory) {
				t.Helper()
				testTakeoverEndsCleanupLimit(t, newStore, at)
			},
		})
	}

	return cases
}

// endingLive is the live store of one instance. It stops the holder just after
// the commit at, once. The first busy calls of the cleanup answer that a lock
// holds the old data.
type endingLive struct {
	backup.RestoreLive

	gate  *stepGate
	at    endCommit
	busy  *atomic.Int32
	fired *atomic.Bool
}

// ApplyRestoreArea implements backup.RestoreStaging.
func (l endingLive) ApplyRestoreArea(
	ctx context.Context, f durable.StepFence, a backup.StagingArea, d backup.SwapDecision,
) (backup.KeepAccessResult, error) {
	out, err := l.RestoreLive.ApplyRestoreArea(ctx, f, a, d)

	return out, l.after(ctx, commitSwap, err)
}

// AppendRestoreAudit implements backup.RestoreOperations.
func (l endingLive) AppendRestoreAudit(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, entries []audit.Entry,
) ([]audit.Entry, error) {
	out, err := l.RestoreLive.AppendRestoreAudit(ctx, f, id, entries)

	return out, l.after(ctx, commitAudit, err)
}

// PassRestoreChecks implements backup.RestoreOperations.
func (l endingLive) PassRestoreChecks(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, entries []audit.Entry,
) error {
	return l.after(ctx, commitAudit, l.RestoreLive.PassRestoreChecks(ctx, f, id, entries))
}

// SetRestoreMaintenance implements backup.RestoreOperations.
func (l endingLive) SetRestoreMaintenance(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, expected, next maintenance.State,
) error {
	return l.after(ctx, "", l.RestoreLive.SetRestoreMaintenance(ctx, f, id, expected, next))
}

// LeaveRestoreMaintenance implements backup.RestoreOperations.
func (l endingLive) LeaveRestoreMaintenance(ctx context.Context, f durable.StepFence, id backup.RestoreID) error {
	return l.after(ctx, commitLeave, l.RestoreLive.LeaveRestoreMaintenance(ctx, f, id))
}

// ConfirmRestoreMaintenance implements backup.RestoreOperations.
func (l endingLive) ConfirmRestoreMaintenance(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, want maintenance.State, canceled []string,
) (bool, error) {
	entered, err := l.RestoreLive.ConfirmRestoreMaintenance(ctx, f, id, want, canceled)
	if f.Step == backup.RestoreStepLeaveMaintenance {
		return entered, l.after(ctx, commitLeaveRecord, err)
	}

	return entered, l.after(ctx, "", err)
}

// CleanRestoreAreas implements backup.RestoreStaging.
func (l endingLive) CleanRestoreAreas(
	ctx context.Context, f durable.StepFence, id backup.RestoreID, lockWait time.Duration,
) ([]backup.StagingArea, error) {
	if l.busy.Add(-1) >= 0 {
		return nil, backup.ErrRestoreBusy
	}

	dropped, err := l.RestoreLive.CleanRestoreAreas(ctx, f, id, lockWait)

	return dropped, l.after(ctx, commitCleanup, err)
}

// FinishRestore implements backup.RestoreOperations.
func (l endingLive) FinishRestore(
	ctx context.Context, f durable.StepFence, end backup.RestoreEnd,
) (backup.RestoreRecord, error) {
	row, err := l.RestoreLive.FinishRestore(ctx, f, end)
	// The audit entries of a failed end now commit with the end of the row.
	// Check the audit case only when the transaction included those entries.
	if end.State == backup.RestoreFailed && len(end.Audit) != 0 && l.at == commitAudit {
		return row, l.after(ctx, commitAudit, err)
	}

	return row, l.after(ctx, commitEnd, err)
}

// after stops the holder when commit is the one of the case, and err says that
// it landed.
func (l endingLive) after(ctx context.Context, commit endCommit, err error) error {
	if err != nil {
		return fmt.Errorf("%s: %w", commit, err)
	}

	if commit == l.at && l.fired.CompareAndSwap(false, true) {
		l.gate.crash(ctx)

		return durable.ErrClaimLost
	}

	return nil
}

// endingOps is the durable store of the instance of an endingLive. It stops
// the holder just after the record of a failure, which is no step of the runner.
type endingOps struct {
	*stepGate

	live endingLive
}

// RecordStep implements durable.Store.
func (o endingOps) RecordStep(ctx context.Context, f durable.StepFence, result []byte) error {
	err := o.stepGate.RecordStep(ctx, f, result)
	if err != nil || slices.Contains(backup.RestoreSteps(), f.Step) {
		return err
	}

	return o.live.after(ctx, commitFailure, nil)
}

// stopAfter starts a restore on an instance with the after-apply hook, which
// waits busy times for the lock on the old data and stops after the commit at.
// It returns the restore and an instance that takes it over, with no hook.
func (r *workerRig) stopAfter(
	t *testing.T, at endCommit, busy int32, hook func(context.Context) error,
) (backup.RestoreID, *backup.RestoreService) {
	t.Helper()

	gate := newStepGate(t, r, "", gateNone)
	live := endingLive{RestoreLive: r.st, gate: gate, at: at, busy: &atomic.Int32{}, fired: &atomic.Bool{}}
	live.busy.Store(busy)

	a := r.service(t, workerService{
		owner: "instance-a", ops: endingOps{stepGate: gate, live: live}, live: live, maint: nil, blobs: nil,
		lockWait: 0, afterApply: hook,
	})
	b := r.service(t, workerService{
		owner: "instance-b", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil,
	})

	id := r.start(t, a, false, false)
	poll := time.NewTicker(time.Millisecond)

	defer poll.Stop()

	for !live.fired.Load() {
		if r.deadline.Passed() {
			t.Fatalf("the holder never reached the commit %q", at)
		}

		if op := r.opOf(t, id); op.State.Terminal() {
			t.Fatalf("restore %s ended %q before the commit %q", id, op.State, at)
		}

		if err := a.RunOnce(t.Context()); err != nil && !errors.Is(err, durable.ErrNoWork) &&
			!errors.Is(err, durable.ErrDeferred) && !errors.Is(err, durable.ErrClaimLost) {
			t.Fatalf("run instance a: %v", err)
		}

		<-poll.C
	}

	if op := r.opOf(t, id); op.State.Terminal() {
		t.Fatalf("restore %s = %q after the stop of its holder, want an operation to take over", id, op.State)
	}

	return id, b
}

// testTakeoverEndsSucceeded stops the holder after the commit at of a restore
// that succeeds. The checks of the restored data run again when their step is
// not recorded, so the success is proven.
func testTakeoverEndsSucceeded(t *testing.T, newStore RestoreFactory, at endCommit) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	id, b := r.stopAfter(t, at, 0, nil)

	r.driveToEnd(t, b, id)
	r.mustRestoredOnce(t, id)
}

// testTakeoverEndsFailed stops the holder after the commit at of a restore
// whose check of the restored data failed. The instance that takes over has no
// failing hook, so only the recorded failure can tell it.
func testTakeoverEndsFailed(t *testing.T, newStore RestoreFactory, at endCommit) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	id, b := r.stopAfter(t, at, 0, func(context.Context) error { return errHookCorrupt })

	r.driveToEnd(t, b, id)
	r.mustFailedAfterSwap(t, id, backup.ErrCorrupt, maintenance.StateMaintenance)

	failed := "restore " + id.String() + " of backup "
	if n := r.restoreEntries(t, failed); n != 1 {
		t.Fatalf("audit entries of restore %s = %d, want 1", id, n)
	}
}

// testTakeoverEndsCleanupLimit stops the holder after the commit at of a
// restore whose cleanup reached its limit of waits.
func testTakeoverEndsCleanupLimit(t *testing.T, newStore RestoreFactory, at endCommit) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	id, b := r.stopAfter(t, at, backup.MaxCleanupDeferrals, nil)

	r.driveToEnd(t, b, id)
	r.mustFailedAfterSwap(t, id, backup.ErrCleanupDeferralLimit, maintenance.StateNormal)
}

// mustFailedAfterSwap proves that restore id ended failed with the text of
// cause: its row and its operation, with the data of the backup live. The
// installation is in state after it: maintenance only for data that did
// not pass its checks.
func (r *workerRig) mustFailedAfterSwap(t *testing.T, id backup.RestoreID, cause error, state maintenance.State) {
	t.Helper()

	row, err := r.st.GetRestore(t.Context(), id)
	if err != nil {
		t.Fatalf("get restore %s: %v", id, err)
	}

	want, unchecked := cause.Error(), state == maintenance.StateMaintenance
	if unchecked {
		want = backup.AfterSwapErrorText(r.backupID, row.PreBackupID, cause) + "; " + backup.UncheckedRestoreMessage
	}

	if row.State != backup.RestoreFailed || row.Error != want || row.DataUnchecked != unchecked {
		t.Fatalf("restore %s = %q (%s), want failed with %q; operation: %+v",
			id, row.State, row.Error, want, r.opOf(t, id))
	}

	if op := r.opOf(t, id); op.State != durable.StateFailed {
		t.Fatalf("operation of restore %s = %q, want failed", id, op.State)
	}

	if r.hasLater(t) {
		t.Fatalf("namespace %s survived the swap of restore %s", r.later, id)
	}

	mustState(t, r.st, state)
}
