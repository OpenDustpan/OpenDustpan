package backup_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/store/storefault"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// errGap is the error of a database that cannot be reached, as a store
// returns it.
var errGap = fmt.Errorf("dial the database: %w", namespace.ErrUnreachable)

// errAppend is an error of an audit append that counts as a failure.
var errAppend = errors.New("append refused")

// gapExporter answers errGap for its first calls, then exports.
type gapExporter struct {
	stubExporter

	gaps atomic.Int32
}

func (g *gapExporter) ExportPortable(
	ctx context.Context, sink backup.PortableSink,
) (backup.Summary, []backup.PortableFile, error) {
	if g.gaps.Add(-1) >= 0 {
		return backup.Summary{}, nil, errGap
	}

	return g.stubExporter.ExportPortable(ctx, sink)
}

// TestBackupWaitsOutADatabaseGap proves that a write step that cannot reach the
// database leaves the row running and counts no failure, for more attempts than
// the runner allows, and that the backup succeeds after the gap.
func TestBackupWaitsOutADatabaseGap(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		setup := newDurableSetup()
		id := backup.ID("bkp-gap-step")
		exporter := &gapExporter{
			sum: testSummary(), data: tableData, err: nil, gaps: atomic.Int32{},
		}
		exporter.gaps.Store(durable.DefaultMaxAttempts + 1)

		row, err := setup.service(t, exporter, setup.reg.ops, time.Minute, "").Run(t.Context(), id)
		if err != nil || row.State != backup.StateSucceeded {
			t.Fatalf("backup through a gap = %+v, %v, want succeeded", row, err)
		}

		op, ok := findOperation(t, setup.reg.ops, id)
		if !ok || op.Failures != 0 || op.Attempt != durable.DefaultMaxAttempts+2 {
			t.Fatalf("operation = %+v, %v, want no failure in %d attempts", op, ok, durable.DefaultMaxAttempts+2)
		}
	})
}

// lostRegistry damages a backup after its write step, then loses the answer of
// the first end write, which committed.
type lostRegistry struct {
	*fakeRegistry

	target *memStore
	lost   atomic.Bool
}

func (r *lostRegistry) RecordBackupAttempt(
	ctx context.Context, fence durable.StepFence, id backup.ID, attempt string, entries []audit.Entry,
) error {
	if err := r.fakeRegistry.RecordBackupAttempt(ctx, fence, id, attempt, entries); err != nil {
		return err
	}

	objects, err := r.target.list(ctx, "backups/"+id.String()+"/")
	if err != nil {
		return err
	}

	for _, obj := range objects {
		if err := r.target.Delete(ctx, obj.Key); err != nil {
			return err
		}
	}

	return nil
}

// loseAnswer loses the answer of the first end write.
func (r *lostRegistry) loseAnswer() error {
	if r.lost.CompareAndSwap(false, true) {
		return errGap
	}

	return nil
}

// TestBackupFailureWhoseAnswerIsLost proves that the operation of a backup ends
// failed when the end write of the failure committed and its answer was lost.
func TestBackupFailureWhoseAnswerIsLost(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		setup := newDurableSetup()
		id := backup.ID("bkp-lost-answer")
		reg := &lostRegistry{fakeRegistry: setup.reg, target: setup.target, lost: atomic.Bool{}}
		setup.reg.afterFinish = reg.loseAnswer
		exporter := &stubExporter{sum: testSummary(), data: tableData, err: nil}

		svc, err := backup.NewService(setup.config(reg, exporter))
		if err != nil {
			t.Fatalf("new service: %v", err)
		}

		var reported atomic.Int32
		svc.OnFailure(func(_ backup.ID, _ backup.End) { reported.Add(1) })

		if startErr := svc.Start(t.Context(), id); startErr != nil {
			t.Fatalf("start backup: %v", startErr)
		}

		startWorker(t, svc)

		op := waitOperation(
			t,
			setup.reg.ops,
			id,
			"ended",
			func(op durable.Operation) bool { return op.State.Terminal() },
		)
		row, err := setup.reg.GetBackup(t.Context(), id)

		if got := reported.Load(); got != 1 {
			t.Errorf("reported %d failures, want 1", got)
		}

		if err != nil || row.State != backup.StateFailed || op.State != durable.StateFailed || !reg.lost.Load() {
			t.Fatalf("backup = %q, %v and operation = %q, want both failed", row.State, err, op.State)
		}
	})
}

// stuckOps reads the row of a backup before the operation of it ends. The row
// must be failed by then: the sweep of ended operations is only the fallback.
type stuckOps struct {
	storefault.StuckStore

	reg   *fakeRegistry
	id    backup.ID
	state backup.State
}

func (s *stuckOps) FailStuck(ctx context.Context, c durable.Claim, stuck durable.StuckStepError) error {
	row, err := s.reg.GetBackup(ctx, s.id)
	if err != nil {
		return err
	}

	s.state = row.State

	return s.StuckStore.FailStuck(ctx, c, stuck)
}

// TestStuckBackupEndsFailed proves that a backup whose step did not end while
// its process lived ends failed, and that its row names the step.
func TestStuckBackupEndsFailed(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		setup := newDurableSetup()
		id := backup.ID("bkp-stuck")
		exporter := &stubExporter{sum: testSummary(), data: tableData, err: nil}
		ops := &stuckOps{
			Store: setup.reg.ops, Canceler: nil, Stuck: func(durable.Operation) bool { return true },
			reg: setup.reg, id: id, state: "",
		}

		svc := setup.service(t, exporter, ops, time.Minute, "")
		if _, err := svc.Run(t.Context(), id); err == nil {
			t.Fatal("run of a stuck backup = nil, want an error")
		}

		want := durable.StuckStepError{Step: backup.StepWrite, Expiries: durable.StuckStepLimit}.Error()
		op, ok := findOperation(t, setup.reg.ops, id)

		row, err := setup.reg.GetBackup(t.Context(), id)
		if err != nil || row.State != backup.StateFailed || row.Error != want || ops.state != backup.StateFailed {
			t.Fatalf("backup = %+v, %v, want failed with %q before its operation", row, err, want)
		}

		if !ok || op.State != durable.StateFailed || op.LastError != want {
			t.Fatalf("operation = %+v, want failed with %q", op, want)
		}
	})
}

// TestRestoreWaitsOutADatabaseGap proves that a restore whose write cannot
// reach the database defers on each attempt, and never ends on the write that
// did not land: not the audit append after the swap, and not the end write of a
// restore that failed.
func TestRestoreWaitsOutADatabaseGap(t *testing.T) {
	t.Parallel()

	cases := []restoreGap{
		{
			name: "audit append after the swap",
			prep: func(*restoreServiceLive) {},
			set:  func(live *restoreServiceLive, gap error) { live.dev.appendErr = gap },
			fail: 0,
			want: backup.RestoreSucceeded,
			hook: nil,
		},
		{
			name: "audit append on the last attempt",
			prep: func(live *restoreServiceLive) { live.dev.appendErr = errAppend },
			set:  func(live *restoreServiceLive, gap error) { live.dev.appendErr = gap },
			fail: durable.DefaultMaxAttempts - 1,
			want: backup.RestoreSucceeded,
			hook: nil,
		},
		{
			name: "end write of a failed restore",
			prep: func(live *restoreServiceLive) { live.applyErr = backup.ErrCorrupt },
			set:  func(live *restoreServiceLive, gap error) { live.dev.finishErr = gap },
			fail: 0,
			want: backup.RestoreFailed,
			hook: nil,
		},
		{
			name: "end write of a restore that failed after the swap",
			prep: func(*restoreServiceLive) {},
			set:  func(live *restoreServiceLive, gap error) { live.dev.finishErr = gap },
			fail: 0,
			want: backup.RestoreFailed,
			hook: backup.ErrCorrupt,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			restoreThroughGap(t, tc)
		})
	}
}

// restoreGap is one case of a restore through a database gap.
type restoreGap struct {
	name string
	// prep changes the live store before the first attempt.
	prep func(live *restoreServiceLive)
	// set makes one write return gap.
	set func(live *restoreServiceLive, gap error)
	// fail is the number of counted failures before the gap.
	fail int
	want backup.RestoreState
	// hook is the error of the after-apply hook.
	hook error
}

// checkRestoreInGap fails unless the operation of restore id is open with the
// failures of tc, and a restore that failed still has its staging areas.
func checkRestoreInGap(t *testing.T, setup *restoreServiceSetup, id backup.RestoreID, tc restoreGap) {
	t.Helper()

	op, err := setup.live.ops.Get(t.Context(), operationIDOf(t.Context(), t, setup, id))
	if err != nil || op.State.Terminal() || op.Failures != tc.fail {
		t.Fatalf("operation in the gap = %+v, %v, want an open operation with %d failures", op, err, tc.fail)
	}

	if _, cleaned := op.Step(backup.RestoreStepCleanup); cleaned && tc.want == backup.RestoreFailed {
		t.Fatal("the staging areas of a failed restore are gone before its end is stored")
	}
}

// restoreThroughGap runs the restore of tc for more attempts than the runner
// allows in the gap, then one attempt after the gap.
func restoreThroughGap(t *testing.T, tc restoreGap) {
	t.Helper()

	setup := newRestoreServiceSetupOn(t, newLeaseClock(), func(cfg *backup.RestoreConfig) {
		cfg.AfterApply = func(context.Context) error { return tc.hook }
	})
	id := backup.MintRestoreID()

	if err := setup.service.Start(t.Context(), id, startRequestOf(setup.id)); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	tc.prep(setup.live)

	failRestoreTicks(t, setup, tc.fail)
	tc.set(setup.live, errGap)

	for attempt := range durable.DefaultMaxAttempts + 1 {
		if err := runRestoreTick(t.Context(), t, setup); !errors.Is(err, durable.ErrDeferred) {
			t.Fatalf("attempt %d in the gap = %v, want ErrDeferred", attempt+1, err)
		}
	}

	checkRestoreInGap(t, setup, id, tc)
	tc.set(setup.live, nil)

	if err := runRestoreTick(t.Context(), t, setup); err != nil {
		t.Fatalf("attempt after the gap: %v", err)
	}

	row, err := setup.live.GetRestore(t.Context(), id)
	if err != nil || row.State != tc.want {
		t.Fatalf("restore after the gap = %q (%s), %v, want %q", row.State, row.Error, err, tc.want)
	}

	if row.DevReport != nil && slices.Contains(row.DevReport.Warnings, backup.WarnAuditAppendFailed) {
		t.Fatalf("report after the gap = %+v, want no lost audit entry", row.DevReport)
	}
}

// TestRestoreFailureWhoseAnswerIsLost proves that a restore stays failed when
// the end write of the failure committed and its answer was lost: the next
// claim runs no step, and the operation ends failed.
func TestRestoreFailureWhoseAnswerIsLost(t *testing.T) {
	t.Parallel()

	cases := map[string]lostRestoreEnd{
		"before the swap": {
			prep: func(live *restoreServiceLive) { live.applyErr = backup.ErrCorrupt }, hook: nil, swaps: 0,
		},
		"after the swap": {prep: func(*restoreServiceLive) {}, hook: backup.ErrCorrupt, swaps: 1},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tc.run(t)
		})
	}
}

// lostRestoreEnd is a restore that fails and gets no answer for its end write.
type lostRestoreEnd struct {
	// prep makes one step fail.
	prep func(live *restoreServiceLive)
	hook error
	// swaps is the number of swaps that commit.
	swaps int
}

func (e lostRestoreEnd) run(t *testing.T) {
	t.Helper()

	setup := newRestoreServiceSetupOn(t, newLeaseClock(), func(cfg *backup.RestoreConfig) {
		cfg.AfterApply = func(context.Context) error { return e.hook }
	})
	id := backup.MintRestoreID()

	if err := setup.service.Start(t.Context(), id, startRequestOf(setup.id)); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	e.prep(setup.live)
	setup.live.dev.loseErr = errGap

	if err := runRestoreTick(t.Context(), t, setup); !errors.Is(err, durable.ErrDeferred) {
		t.Fatalf("attempt whose answer is lost = %v, want ErrDeferred", err)
	}

	setup.live.dev.loseErr, setup.live.applyErr = nil, nil

	if err := runRestoreTick(t.Context(), t, setup); err != nil {
		t.Fatalf("attempt after the gap: %v", err)
	}

	op, err := setup.live.ops.Get(t.Context(), operationIDOf(t.Context(), t, setup, id))
	if err != nil || op.State != durable.StateFailed {
		t.Fatalf("operation = %+v, %v, want failed", op, err)
	}

	row, err := setup.live.GetRestore(t.Context(), id)
	if err != nil || row.State != backup.RestoreFailed || setup.live.applied != e.swaps {
		t.Fatalf("restore = %q, %v, with %d swaps, want failed with %d", row.State, err, setup.live.applied, e.swaps)
	}
}

// failRestoreTicks runs n attempts that each count one failure.
func failRestoreTicks(t *testing.T, setup *restoreServiceSetup, n int) {
	t.Helper()

	for attempt := range n {
		if err := runRestoreTick(t.Context(), t, setup); err != nil {
			t.Fatalf("attempt %d before the gap: %v", attempt+1, err)
		}
	}
}

// errSlow is the error of a write that reached the statement timeout.
var errSlow = fmt.Errorf("statement timeout: %w", namespace.ErrUnavailable)

// TestFailedRestoreRetriesASlowEndWrite proves that a slow database does not
// cost a failed restore its audit entries: the end write runs again as a
// counted failure. Only the last attempt writes the end without the entries.
func TestFailedRestoreRetriesASlowEndWrite(t *testing.T) {
	t.Parallel()

	for name, slow := range map[string]int{
		"for some attempts": durable.DefaultMaxAttempts - 1,
		"for each attempt":  durable.DefaultMaxAttempts,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			restoreWithSlowEnd(t, slow)
		})
	}
}

// restoreWithSlowEnd runs a restore that fails after its swap, and whose end
// write with audit entries is too slow in the first slow attempts. The end
// must lose its entries only when the last attempt is slow too.
func restoreWithSlowEnd(t *testing.T, slow int) {
	t.Helper()

	lost := slow >= durable.DefaultMaxAttempts

	setup := newRestoreServiceSetupOn(t, newLeaseClock(), func(cfg *backup.RestoreConfig) {
		cfg.AfterApply = func(context.Context) error { return principal.ErrNoWorkingBreakGlass }
	})
	id := backup.MintRestoreID()

	if err := setup.service.Start(t.Context(), id, startRequestOf(setup.id)); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	setup.live.dev.appendErr = errSlow
	failRestoreTicks(t, setup, durable.DefaultMaxAttempts-1)

	op, err := setup.live.ops.Get(t.Context(), operationIDOf(t.Context(), t, setup, id))
	if err != nil || op.State.Terminal() || op.Failures != durable.DefaultMaxAttempts-1 {
		t.Fatalf("operation = %+v, %v, want an open operation with each failure counted", op, err)
	}

	if !lost {
		setup.live.dev.appendErr = nil
	}

	failRestoreTicks(t, setup, 1)

	row, err := setup.live.GetRestore(t.Context(), id)
	if err != nil || row.State != backup.RestoreFailed {
		t.Fatalf("restore = %q (%s), %v, want failed", row.State, row.Error, err)
	}

	if row.DevReport == nil || row.DevReport.ErrorCode != backup.CodeNoWorkingBreakGlass {
		t.Fatalf("report = %+v, want the error code of the cause", row.DevReport)
	}

	warned := slices.Contains(row.DevReport.Warnings, backup.WarnAuditAppendFailed)
	if written := len(setup.live.dev.appends); warned != lost || (written == 0) != lost {
		t.Fatalf("warning of lost entries = %t and written entries = %d, want lost: %t", warned, written, lost)
	}
}
