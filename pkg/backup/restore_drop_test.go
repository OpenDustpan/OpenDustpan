package backup_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
)

// runRestoreTick runs one claim of the restore worker. When the backoff of a
// counted failure keeps the operation from a claim, it moves the clock of the
// operation store past the largest retry delay and claims one more time.
func runRestoreTick(ctx context.Context, t *testing.T, setup *restoreServiceSetup) error {
	t.Helper()

	if setup.live.opsClock == nil {
		t.Fatal("runRestoreTick needs a setup from newRestoreServiceSetupAt")
	}

	err := setup.service.RunOnce(ctx)
	if !errors.Is(err, durable.ErrNoWork) {
		return err
	}

	setup.live.opsClock.advance(durable.DefaultBackoffMax)

	return setup.service.RunOnce(ctx)
}

// errCleanupReset is a cleanup failure that a retry can fix.
var errCleanupReset = errors.New("cleanup connection reset")

// cleanupAudit is the count of the audit entries of the first cleanup wait
// and of the last.
type cleanupAudit struct {
	first int
	last  int
}

// cleanupAuditOf counts the audit entries of the first cleanup wait and of
// the last.
func cleanupAuditOf(setup *restoreServiceSetup) cleanupAudit {
	got := cleanupAudit{first: 0, last: 0}

	appends := setup.live.devSnapshot().appends

	for i := range appends {
		switch object := appends[i].Object; {
		case strings.Contains(object, "cleanup waits for a lock on the old data"):
			got.first++
		case strings.Contains(object, "cleanup stopped after 10 waits"):
			got.last++
		default:
		}
	}

	return got
}

// waitCleanupTicks runs each tick before the last with the old data locked. Each
// tick defers, keeps the restore applying, and counts one wait on the row.
func waitCleanupTicks(t *testing.T, setup *restoreServiceSetup, id backup.RestoreID) {
	t.Helper()

	ctx := t.Context()

	for attempt := 1; attempt < backup.MaxCleanupDeferrals; attempt++ {
		if err := runRestoreTick(ctx, t, setup); !errors.Is(err, durable.ErrDeferred) {
			t.Fatalf("attempt %d with old schema locked: got %v, want deferred", attempt, err)
		}

		row, err := setup.live.GetRestore(ctx, id)
		if err != nil || row.State != backup.RestoreApplying || row.CleanupDeferrals != attempt ||
			row.CleanupWait == "" {
			t.Fatalf("restore after wait %d: state %q, deferrals %d, wait %q, error %v", attempt, row.State,
				row.CleanupDeferrals, row.CleanupWait, err)
		}
	}
}

func TestDropOldLiveSchemaRetriesOnHeldLock(t *testing.T) {
	t.Parallel()

	setup := newRestoreServiceSetupAt(t, newLeaseClock())
	id := backup.MintRestoreID()
	ctx := t.Context()
	setup.live.cleanupErr = backup.ErrRestoreBusy

	if err := setup.service.Start(ctx, id, startRequestOf(setup.id)); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	// More waits than the failure limit of the runner, and fewer than the
	// wait limit.
	waitCleanupTicks(t, setup, id)

	if got := cleanupAuditOf(setup); got != (cleanupAudit{first: 1, last: 0}) {
		t.Fatalf("cleanup audit entries = %+v, want the first only", got)
	}

	setup.live.cleanupErr = nil
	if err := runRestoreTick(ctx, t, setup); err != nil {
		t.Fatalf("retry after unlock: %v", err)
	}

	row, err := setup.live.GetRestore(ctx, id)
	if err != nil || row.State != backup.RestoreSucceeded {
		t.Fatalf("restore after unlock: state %q, error %v, want succeeded", row.State, err)
	}

	if row.CleanupDeferrals != backup.MaxCleanupDeferrals-1 {
		t.Fatalf("restore after unlock: deferrals %d, want %d", row.CleanupDeferrals,
			backup.MaxCleanupDeferrals-1)
	}

	if got := setup.live.counts().applied; got != 1 {
		t.Fatalf("applied %d times, want one swap", got)
	}
}

// TestRestoreFailedAfterSwapReportsHeldUnits checks a swap with no runner
// or job changes. The holds are already live even though cleanup failed.
func TestRestoreFailedAfterSwapReportsHeldUnits(t *testing.T) {
	t.Parallel()

	setup := newRestoreServiceSetupAt(t, newLeaseClock())
	id := backup.MintRestoreID()
	setup.live.dev.heldUnits = []string{"ws-1"}
	setup.live.cleanupErr = backup.ErrRestoreBusy

	if err := setup.service.Start(t.Context(), id, startRequestOf(setup.id)); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	waitCleanupTicks(t, setup, id)

	if err := runRestoreTick(t.Context(), t, setup); err != nil {
		t.Fatalf("last tick: %v", err)
	}

	row, err := setup.live.GetRestore(t.Context(), id)
	if err != nil || row.State != backup.RestoreFailed {
		t.Fatalf("restore: state %q, error %v, want failed", row.State, err)
	}

	if row.DevReport == nil || row.DevReport.MoreHeldUnits || !slices.Equal(row.DevReport.HeldUnits, []string{"ws-1"}) {
		t.Fatalf("report = %+v, want only ws-1 held", row.DevReport)
	}
}

// TestRestoreFailedAfterItsSwapReportsTheRunners proves that a restore that
// fails after its swap reports the runners and the join tokens that came back
// active, with the warning: its data is live, so an operator must check them.
func TestRestoreFailedAfterItsSwapReportsTheRunners(t *testing.T) {
	t.Parallel()

	setup := newRestoreServiceSetupAt(t, newLeaseClock())
	id := backup.MintRestoreID()
	want := backup.RunnerChanges{
		RetiredRunners: 0, KeptRunnerKeys: 0, DrainingRunners: 0, EndedJoinTokens: 0,
		ActiveRunners: 2, OpenJoinTokens: 1,
	}
	setup.live.dev.runners = want
	setup.live.cleanupErr = backup.ErrRestoreBusy

	if err := setup.service.Start(t.Context(), id, startRequestOf(setup.id)); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	waitCleanupTicks(t, setup, id)

	if err := runRestoreTick(t.Context(), t, setup); err != nil {
		t.Fatalf("last tick: %v, want the end of the restore", err)
	}

	row, err := setup.live.GetRestore(t.Context(), id)
	if err != nil || row.State != backup.RestoreFailed {
		t.Fatalf("restore: state %q, error %v, want failed", row.State, err)
	}

	if row.DevReport == nil || row.DevReport.Runners == nil || *row.DevReport.Runners != want {
		t.Fatalf("report of the failed restore = %+v, want the runners %+v", row.DevReport, want)
	}

	if !slices.Contains(row.DevReport.Warnings, backup.WarnRunnersActive) {
		t.Errorf("warnings = %q, want %q", row.DevReport.Warnings, backup.WarnRunnersActive)
	}
}

// TestStoppedRestoreReportsTheChanges proves that a restore whose operation
// ended after its swap with no end write reports the jobs and the runners that
// the swap changed too. A swap record that does not decode keeps the report of the live
// data.
func TestStoppedRestoreReportsTheChanges(t *testing.T) {
	t.Parallel()

	want := backup.RunnerChanges{
		RetiredRunners: 0, KeptRunnerKeys: 0, DrainingRunners: 0, EndedJoinTokens: 0,
		ActiveRunners: 2, OpenJoinTokens: 1,
	}
	jobs := backup.JobChanges{Canceled: 2, Failed: 1, LockedWorkspaces: 1}
	kept := backup.KeepAccessResult{
		ExpiredUpdateLeases: 0, HeldUnits: nil,
		Jobs:          jobs,
		Runners:       want,
		Shreds:        backup.ShredChanges{PurgedUnits: 0, RedactedItems: 0, StoppedRecords: 0},
		IssuerKeys:    backup.IssuerKeyChanges{EndedKeys: 0, KeptKeys: 0, NewKeyNamespaces: 0, ActiveKeys: 0},
		Notifications: backup.EndedNotifications{WaitingDeliveries: 0, UnroutedNotifications: 0},
		Retractions: backup.RetractionChanges{
			Kept:                0,
			ChangedReplacements: 0,
			RefusedTags:         0,
			OtherDocuments:      0,
			Revisions:           nil,
		},
	}

	for name, tc := range map[string]struct {
		result []byte
		want   *backup.RunnerChanges
		jobs   *backup.JobChanges
	}{
		"a swap record":                {backup.EncodeRestoreSwap(kept, backup.PlainSwap(true)), &want, &jobs},
		"a record that does not parse": {[]byte(`{"runners":"x"`), nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var op durable.Operation

			op.State = durable.StateFailed
			op.Steps = []durable.StepRecord{{Name: backup.RestoreStepSwap, Result: tc.result, DoneAt: time.Time{}}}

			text, report := backup.StoppedRestoreEnd(op)
			checkStoppedRestoreReport(t, tc.want, tc.jobs, text, report)
		})
	}
}

// TestRestoreFailedAfterItsSwapReportsTheIssuerKeys proves that a restore that
// fails after its swap reports what it did with the signing keys, with the
// warnings: its data is live, so an operator must act on them.
func TestRestoreFailedAfterItsSwapReportsTheIssuerKeys(t *testing.T) {
	t.Parallel()

	setup := newRestoreServiceSetupAt(t, newLeaseClock())
	id := backup.MintRestoreID()
	want := backup.IssuerKeyChanges{EndedKeys: 1, KeptKeys: 0, NewKeyNamespaces: 1, ActiveKeys: 2}
	setup.live.dev.issuerKeys = want
	setup.live.cleanupErr = backup.ErrRestoreBusy

	if err := setup.service.Start(t.Context(), id, startRequestOf(setup.id)); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	waitCleanupTicks(t, setup, id)

	if err := runRestoreTick(t.Context(), t, setup); err != nil {
		t.Fatalf("last tick: %v, want the end of the restore", err)
	}

	row, err := setup.live.GetRestore(t.Context(), id)
	if err != nil || row.State != backup.RestoreFailed {
		t.Fatalf("restore: state %q, error %v, want failed", row.State, err)
	}

	if row.DevReport == nil || row.DevReport.IssuerKeys == nil || *row.DevReport.IssuerKeys != want {
		t.Fatalf("report of the failed restore = %+v, want the issuer keys %+v", row.DevReport, want)
	}

	for _, code := range []backup.RestoreWarningCode{backup.WarnIssuerKeysActive, backup.WarnIssuerKeysNew} {
		if !slices.Contains(row.DevReport.Warnings, code) {
			t.Errorf("warnings = %q, want %q", row.DevReport.Warnings, code)
		}
	}
}

// checkStoppedRestoreReport checks the report of a restore whose operation ended
// after its swap.
func checkStoppedRestoreReport(
	t *testing.T, wantRunners *backup.RunnerChanges, wantJobs *backup.JobChanges,
	text string, report *backup.DevStripReport,
) {
	t.Helper()

	if !strings.Contains(text, backup.AfterSwapText) || report == nil {
		t.Fatalf("end = %q, %+v; want the text of the live data and a report", text, report)
	}

	if report.ErrorCode != backup.CodeDataNotChecked {
		t.Errorf("error code = %q, want %q", report.ErrorCode, backup.CodeDataNotChecked)
	}

	if !reflect.DeepEqual(report.Runners, wantRunners) {
		t.Errorf("runners = %+v, want %+v", report.Runners, wantRunners)
	}

	if !reflect.DeepEqual(report.Jobs, wantJobs) {
		t.Errorf("jobs = %+v, want %+v", report.Jobs, wantJobs)
	}

	if got := slices.Contains(report.Warnings, backup.WarnRunnersActive); got != (wantRunners != nil) {
		t.Errorf("warning of the active runners = %t, want %t", got, wantRunners != nil)
	}
}

// TestDropOldLiveSchemaStopsAtDeferralLimit holds the lock through 11 ticks.
// The tenth wait ends the restore failed after its swap, with the stored
// reason and the audit entry of the limit. The eleventh tick finds no work.
func TestDropOldLiveSchemaStopsAtDeferralLimit(t *testing.T) {
	t.Parallel()

	setup := newRestoreServiceSetupAt(t, newLeaseClock())
	id := backup.MintRestoreID()
	ctx := t.Context()
	setup.live.cleanupErr = backup.ErrRestoreBusy

	if err := setup.service.Start(ctx, id, startRequestOf(setup.id)); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	// Ticks 1 to 9 wait.
	waitCleanupTicks(t, setup, id)

	// Tick 10 reaches the limit and ends the restore.
	if err := runRestoreTick(ctx, t, setup); err != nil {
		t.Fatalf("tick %d: %v, want the end of the restore", backup.MaxCleanupDeferrals, err)
	}

	// Tick 11 finds no work: the restore stays failed and nothing runs again.
	if err := setup.service.RunOnce(ctx); !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("tick %d: got %v, want no work", backup.MaxCleanupDeferrals+1, err)
	}

	row, err := setup.live.GetRestore(ctx, id)
	if err != nil || row.State != backup.RestoreFailed {
		t.Fatalf("restore at the limit: state %q, error %v, want failed", row.State, err)
	}

	if row.Error != backup.ErrCleanupDeferralLimit.Error() || row.CleanupDeferrals != backup.MaxCleanupDeferrals {
		t.Fatalf("restore at the limit: error %q, deferrals %d", row.Error, row.CleanupDeferrals)
	}

	// The error is what shows an operator that the old data stayed, and how to
	// drop it.
	if !strings.Contains(row.Error, `DROP SCHEMA "restore_prev_<id>" CASCADE`) {
		t.Fatalf("restore at the limit: the error %q does not name the command that drops the old data", row.Error)
	}

	if got := cleanupAuditOf(setup); got != (cleanupAudit{first: 1, last: 1}) {
		t.Fatalf("cleanup audit entries = %+v, want the first and the last", got)
	}

	// The swap stays committed: the restored data is live.
	if got := setup.live.counts().applied; got != 1 {
		t.Fatalf("applied %d times, want one swap", got)
	}
}

// TestDropOldLiveSchemaDefersOnLastAttempt proves that a wait is no failure
// also when the earlier attempts used all but one try of the runner.
func TestDropOldLiveSchemaDefersOnLastAttempt(t *testing.T) {
	t.Parallel()

	setup := newRestoreServiceSetupAt(t, newLeaseClock())
	id := backup.MintRestoreID()
	ctx := t.Context()
	setup.live.cleanupErr = errCleanupReset

	if err := setup.service.Start(ctx, id, startRequestOf(setup.id)); err != nil {
		t.Fatalf("start restore: %v", err)
	}

	for attempt := 1; attempt < durable.DefaultMaxAttempts; attempt++ {
		if err := runRestoreTick(ctx, t, setup); err != nil {
			t.Fatalf("failed attempt %d: %v", attempt, err)
		}
	}

	op, err := setup.live.ops.Get(ctx, operationIDOf(ctx, t, setup, id))
	if err != nil || op.Failures != durable.DefaultMaxAttempts-1 {
		t.Fatalf("operation before the wait: failures %d, error %v, want %d", op.Failures, err,
			durable.DefaultMaxAttempts-1)
	}

	setup.live.cleanupErr = backup.ErrRestoreBusy
	if tickErr := runRestoreTick(ctx, t, setup); !errors.Is(tickErr, durable.ErrDeferred) {
		t.Fatalf("wait on the last attempt: got %v, want deferred", tickErr)
	}

	row, err := setup.live.GetRestore(ctx, id)
	if err != nil || row.State != backup.RestoreApplying || row.CleanupDeferrals != 1 {
		t.Fatalf("restore after the wait: state %q, deferrals %d, error %v, want applying with 1",
			row.State, row.CleanupDeferrals, err)
	}
}

// operationIDOf returns the ID of the durable operation of restore id.
func operationIDOf(ctx context.Context, t *testing.T, setup *restoreServiceSetup, id backup.RestoreID) durable.ID {
	t.Helper()

	ops, err := setup.live.ops.List(ctx, durable.Filter{Kind: backup.RestoreOperationKind, States: nil, Limit: 0})
	if err != nil {
		t.Fatalf("list operations: %v", err)
	}

	for i := range ops {
		if ops[i].Key == backup.RestoreOperationKey(id) {
			return ops[i].ID
		}
	}

	t.Fatalf("no operation for restore %s", id)

	return ""
}

func TestRestoreReportsShreds(t *testing.T) {
	t.Parallel()

	want := backup.ShredChanges{PurgedUnits: 1, RedactedItems: 2, StoppedRecords: 3}
	setup := newRestoreServiceSetup(t)
	setup.live.dev.shreds = want
	id, err := startRestoreOf(t, setup, plainRestore())
	if err != nil {
		t.Fatalf("start restore: %v", err)
	}
	row := waitRestoreEnd(t, setup.regs, id)
	if row.State != backup.RestoreSucceeded || row.DevReport == nil || row.DevReport.Shreds == nil ||
		*row.DevReport.Shreds != want {
		t.Fatalf("state %q, report %+v, want success with shreds %+v", row.State, row.DevReport, want)
	}
}

func TestRestoreReportsShredsAfterCleanupFailure(t *testing.T) {
	t.Parallel()
	want := backup.ShredChanges{PurgedUnits: 1, RedactedItems: 2, StoppedRecords: 3}
	setup := newRestoreServiceSetupAt(t, newLeaseClock())
	setup.live.dev.shreds = want
	setup.live.cleanupErr = backup.ErrRestoreBusy
	id := backup.MintRestoreID()
	if err := setup.service.Start(t.Context(), id, startRequestOf(setup.id)); err != nil {
		t.Fatalf("start restore: %v", err)
	}
	waitCleanupTicks(t, setup, id)
	if err := runRestoreTick(t.Context(), t, setup); err != nil {
		t.Fatalf("last tick: %v", err)
	}
	row, err := setup.live.GetRestore(t.Context(), id)
	if err != nil || row.State != backup.RestoreFailed {
		t.Fatalf("restore state %q, error %v, want failed", row.State, err)
	}
	if row.DevReport == nil || row.DevReport.Shreds == nil || *row.DevReport.Shreds != want {
		t.Fatalf("report %+v, want shreds %+v", row.DevReport, want)
	}
}
