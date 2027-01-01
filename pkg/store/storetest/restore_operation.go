package storetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// restoreOperationCases are the cases of the ports of a restore that runs as
// a durable operation: backup.RestoreOperations and backup.RestoreStaging. A
// store that does not implement both ports skips them.
func restoreOperationCases() []restoreCase {
	cases := make([]restoreCase, 0, 24+6*len(backup.RestoreSteps()))
	cases = append(cases, []restoreCase{
		{
			name: "staging refuses invalid restore names before loading data",
			test: testRestoreStagingNameHostileInputRefused,
		},
		{name: "a restore start stores the row and the operation together", test: testRestoreOpStart},
		{name: "a restore start refuses a second running restore", test: testRestoreOpStartRunning},
		{name: "the running work read counts a checking or applying restore", test: testRunningRestore},
		{name: "a lease take waits while a restore checks or applies", test: testRunningLeaseRestore},
		{name: "a restore start refuses a bad ID or a foreign operation", test: testRestoreOpStartRefused},
		{name: "fenced restore writes record their steps", test: testRestoreOpFencedWrites},
		{name: "a stale, canceled or foreign fence cannot write a restore row", test: testRestoreOpFenceRefused},
		{name: "a restore enters maintenance mode under its fence and confirms it", test: testRestoreOpEnter},
		{name: "raced work moves back to normal and records no step", test: testRestoreOpEnterRaced},
		{name: "a waiting chain change keeps the maintenance mode of a restore", test: testRestoreOpHeldLeave},
		{name: "a leave while a chain change waits changes nothing", test: testLeaveWhileAChangeWaits},
		{name: "a leave clears the maintenance note of the chain", test: testLeaveClearsTheChainNote},
		{
			name: "a restore confirms the maintenance mode of an operator as not entered",
			test: testRestoreOpEnterOperator,
		},
		{name: "a stale or canceled fence changes no installation state", test: testRestoreOpEnterRefused},
		{
			name: "a failed restore end leaves only the maintenance mode that it entered",
			test: testRestoreOpFinishLeaves,
		},
		{name: "the audit entry of a restore commits once with its step", test: testRestoreOpAudit},
		{name: "the end of a restore and its audit entries are one write", test: testRestoreOpFinishAudit},
		{name: "audit events are stored under the fence, once each, in order", test: testRestoreOpEvents},
		{name: "audit events past the limit keep one summary and never fail", test: testRestoreOpEventsPastLimit},
		{name: "the claim is checked with no write", test: testRestoreOpCheckFence},
		{name: "cleanup waits are counted under the fence up to the limit", test: testRestoreOpDeferCleanup},
		{name: "a stale or foreign fence counts no cleanup wait", test: testRestoreOpDeferCleanupFence},
		{name: "a cleanup deferral that is not valid changes nothing", test: testRestoreOpDeferCleanupRefused},
		{name: "swap tries are counted under the fence up to the limit", test: testRestoreOpCountSwap},
		{name: "a stale, foreign or recorded fence counts no swap try", test: testRestoreOpCountSwapFence},
		{name: "a swap try that is not valid changes nothing", test: testRestoreOpCountSwapRefused},
		{name: "ended operations fail their running restore rows", test: testRestoreOpFailEnded},
		{name: "live operations keep their running restore rows", test: testRestoreOpFailEndedLive},
	}...)
	cases = append(cases, restoreStagingCases()...)
	cases = append(cases, signInPathCases()...)

	return append(cases, restoreWorkerCases()...)
}

// restoreCase is one case of RunRestore.
type restoreCase struct {
	test func(t *testing.T, newStore RestoreFactory)
	name string
}

// restorePorts are the ports of a restore that runs as a durable operation.
type restorePorts struct {
	ops     backup.RestoreOperations
	staging backup.RestoreStaging
}

// restorePortsOf returns the restore operation ports of s, and skips the
// case when s does not implement both of them: the ports land together.
func restorePortsOf(t *testing.T, s RestoreStore) restorePorts {
	t.Helper()

	ops, opsOK := s.(backup.RestoreOperations)
	staging, stagingOK := s.(backup.RestoreStaging)

	if !opsOK || !stagingOK {
		t.Skip("the store does not implement the restore operation ports")
	}

	return restorePorts{ops: ops, staging: staging}
}

// restoreOpStart returns the start request of the operation of restore id.
func restoreOpStart(id backup.RestoreID) durable.StartRequest {
	return durable.StartRequest{
		Key: backup.RestoreOperationKey(id), Kind: backup.RestoreOperationKind,
		Version: backup.RestoreOperationVersion, Input: []byte("{}"),
	}
}

// mustStartRestoreOp starts a checking restore with a new ID and its
// operation, and returns the ID.
func mustStartRestoreOp(t *testing.T, ops backup.RestoreOperations) backup.RestoreID {
	t.Helper()

	id := backup.MintRestoreID()
	if err := ops.StartRestore(t.Context(), newRestoreRecord(id, "bkp-op", now()), restoreOpStart(id)); err != nil {
		t.Fatalf("start restore %s: %v", id, err)
	}

	return id
}

// mustClaimRestoreOp claims the restore operation of s with a long lease.
func mustClaimRestoreOp(t *testing.T, s durable.Store, owner string) durable.Operation {
	t.Helper()

	op, err := s.Claim(t.Context(), durable.ClaimRequest{
		Owner: owner, Kinds: []durable.Kind{backup.RestoreOperationKind}, MaxVersions: nil, Lease: time.Hour,
		TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("claim the restore operation: %v", err)
	}

	return op
}

// restoreOps lists the restore operations of s.
func restoreOps(t *testing.T, s durable.Store) []durable.Operation {
	t.Helper()

	got, err := s.List(t.Context(), durable.Filter{Kind: backup.RestoreOperationKind, States: nil, Limit: 0})
	if err != nil {
		t.Fatalf("list restore operations: %v", err)
	}

	return got
}

// mustHaveStep fails the test unless operation id recorded step.
func mustHaveStep(t *testing.T, s durable.Store, id durable.ID, step string) {
	t.Helper()

	op, err := s.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("get operation %s: %v", id, err)
	}

	if _, ok := op.Step(step); !ok {
		t.Fatalf("operation %s has the steps %+v, want %q", id, op.Steps, step)
	}
}

// mustStepResult fails the test unless operation id recorded step with
// result.
func mustStepResult(t *testing.T, s durable.Store, id durable.ID, step string, result []byte) {
	t.Helper()

	op, err := s.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("get operation %s: %v", id, err)
	}

	rec, ok := op.Step(step)
	if !ok || !bytes.Equal(rec.Result, result) {
		t.Fatalf("result of step %q = %q (recorded %v), want %q", step, rec.Result, ok, result)
	}
}

// mustLackStep fails the test when operation id recorded step.
func mustLackStep(t *testing.T, s durable.Store, id durable.ID, step string) {
	t.Helper()

	op, err := s.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("get operation %s: %v", id, err)
	}

	if _, ok := op.Step(step); ok {
		t.Fatalf("operation %s recorded %q, want no record", id, step)
	}
}

func testRestoreOpStart(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ops := restorePortsOf(t, s).ops
	id := mustStartRestoreOp(t, ops)

	row, err := ops.GetRestore(t.Context(), id)
	if err != nil || row.State != backup.RestoreChecking {
		t.Fatalf("restore after the start = %+v, %v, want checking", row, err)
	}

	got := restoreOps(t, s.DurableOperationsPort())
	if len(got) != 1 || got[0].Key != backup.RestoreOperationKey(id) || got[0].State != durable.StatePending {
		t.Fatalf("restore operations after the start = %+v, want one pending operation of %s", got, id)
	}
}

func testRestoreOpStartRunning(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ops := restorePortsOf(t, s).ops
	first := mustStartRestoreOp(t, ops)

	second := backup.MintRestoreID()

	err := ops.StartRestore(t.Context(), newRestoreRecord(second, "bkp-op", now()), restoreOpStart(second))
	if !errors.Is(err, backup.ErrRestoreRunning) {
		t.Fatalf("start of a second restore: error = %v, want ErrRestoreRunning", err)
	}

	if _, getErr := ops.GetRestore(t.Context(), second); !errors.Is(getErr, backup.ErrRestoreNotFound) {
		t.Fatalf("get of the refused restore: error = %v, want ErrRestoreNotFound", getErr)
	}

	if got := restoreOps(t, s.DurableOperationsPort()); len(got) != 1 ||
		got[0].Key != backup.RestoreOperationKey(first) {
		t.Fatalf("restore operations after a refused start = %+v, want only the operation of %s", got, first)
	}
}

func testRestoreOpStartRefused(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	id := backup.MintRestoreID()
	other := backup.MintRestoreID()

	foreignKind := restoreOpStart(id)
	foreignKind.Kind = "backup"

	cases := []struct {
		name  string
		id    backup.RestoreID
		start durable.StartRequest
		want  error
	}{
		{name: "an ID of another form", id: "rst-1", start: restoreOpStart("rst-1"), want: backup.ErrInvalidRestoreID},
		{
			name:  "a path in the ID",
			id:    "rst-../../etc",
			start: restoreOpStart("rst-../../etc"),
			want:  backup.ErrInvalidRestoreID,
		},
		{name: "the key of another restore", id: id, start: restoreOpStart(other), want: durable.ErrKeyConflict},
		{name: "an operation of another kind", id: id, start: foreignKind, want: durable.ErrKeyConflict},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newStore(t)
			ops := restorePortsOf(t, s).ops

			record := newRestoreRecord(tc.id, "bkp-op", now())
			if err := ops.StartRestore(t.Context(), record, tc.start); !errors.Is(err, tc.want) {
				t.Fatalf("start with %s: error = %v, want %v", tc.name, err, tc.want)
			}

			if rows := mustListRestores(t, s); len(rows) != 0 {
				t.Fatalf("restores after a refused start = %+v, want none", rows)
			}

			all, err := s.DurableOperationsPort().List(t.Context(), durable.Filter{Kind: "", States: nil, Limit: 0})
			if err != nil || len(all) != 0 {
				t.Fatalf("operations after a refused start = %+v, %v, want none", all, err)
			}
		})
	}
}

func testRestoreOpEvents(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ops := restorePortsOf(t, s).ops
	durableOps := s.DurableOperationsPort()
	ctx := t.Context()
	id := mustStartRestoreOp(t, ops)
	held := mustClaimRestoreOp(t, durableOps, "instance-a")
	enter := held.Claim.Step(backup.RestoreStepEnterMaintenance)

	for _, object := range []string{"first", "second", "first"} {
		if err := ops.RecordRestoreEvent(ctx, enter, id, object); err != nil {
			t.Fatalf("record event %q: %v", object, err)
		}
	}

	// An event records no step: the confirm of the enter does.
	mustLackStep(t, durableOps, held.ID, backup.RestoreStepEnterMaintenance)

	for _, bad := range []string{"", "a line\nbreak", "a return\rhere", strings.Repeat("x", 4096)} {
		if err := ops.RecordRestoreEvent(ctx, enter, id, bad); !errors.Is(err, backup.ErrRestoreEventInvalid) {
			t.Fatalf("record event of %d bytes: error = %v, want ErrRestoreEventInvalid", len(bad), err)
		}
	}

	taken := replaceClaim(t, durableOps, held)

	if err := ops.RecordRestoreEvent(ctx, enter, id, "stale"); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("record event by the replaced holder: error = %v, want ErrClaimLost", err)
	}

	live := taken.Claim.Step(backup.RestoreStepEnterMaintenance)
	if err := ops.RecordRestoreEvent(ctx, live, id, "third"); err != nil {
		t.Fatalf("record event by the live holder: %v", err)
	}

	events, err := ops.RestoreEvents(ctx, id)
	if err != nil || !slices.Equal(events, []string{"first", "second", "third"}) {
		t.Fatalf("events = %q, %v; want first, second, third", events, err)
	}

	if _, err := ops.RestoreEvents(ctx, backup.MintRestoreID()); !errors.Is(err, backup.ErrRestoreNotFound) {
		t.Fatalf("events of an unknown restore: error = %v, want ErrRestoreNotFound", err)
	}
}

func testRestoreOpCheckFence(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ops := restorePortsOf(t, s).ops
	durableOps := s.DurableOperationsPort()
	ctx := t.Context()
	id := mustStartRestoreOp(t, ops)
	held := mustClaimRestoreOp(t, durableOps, "instance-a")
	fence := held.Claim.Step("check-fence")

	for range 2 {
		if err := ops.CheckRestoreFence(ctx, fence, id); err != nil {
			t.Fatalf("check by the live holder: %v", err)
		}
	}

	// The check writes nothing: no step and no audit event.
	mustLackStep(t, durableOps, held.ID, "check-fence")

	if events, err := ops.RestoreEvents(ctx, id); err != nil || len(events) != 0 {
		t.Fatalf("events after the checks = %q, %v; want none", events, err)
	}

	if err := ops.CheckRestoreFence(ctx, fence, backup.MintRestoreID()); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("check of another restore under this fence: error = %v, want ErrClaimLost", err)
	}

	taken := replaceClaim(t, durableOps, held)

	if err := ops.CheckRestoreFence(ctx, fence, id); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("check by the replaced holder: error = %v, want ErrClaimLost", err)
	}

	live := taken.Claim.Step("check-fence")
	if err := ops.CheckRestoreFence(ctx, live, id); err != nil {
		t.Fatalf("check by the new holder: %v", err)
	}

	_, err := ops.FinishRestore(ctx, taken.Claim.Step(backup.RestoreStepFinish), backup.RestoreEnd{
		ID: id, State: backup.RestoreFailed, Error: "stopped", EndedAt: now(), DevReport: nil, LeaveMaintenance: false,
		Audit:         nil,
		LiveUnchanged: false,
	})
	if err != nil {
		t.Fatalf("finish: %v", err)
	}

	if err := ops.CheckRestoreFence(ctx, live, id); !errors.Is(err, backup.ErrRestoreNotRunning) {
		t.Fatalf("check of a finished restore: error = %v, want ErrRestoreNotRunning", err)
	}

	// The fence comes before the row: a replaced holder of a finished restore
	// has a lost claim, not an ended restore.
	if err := ops.CheckRestoreFence(ctx, fence, id); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("check of a finished restore by the replaced holder: error = %v, want ErrClaimLost", err)
	}
}

func testRestoreOpEventsPastLimit(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ops := restorePortsOf(t, s).ops
	ctx := t.Context()
	id := mustStartRestoreOp(t, ops)
	held := mustClaimRestoreOp(t, s.DurableOperationsPort(), "instance-a")
	enter := held.Claim.Step(backup.RestoreStepEnterMaintenance)

	// A forced enter can cancel more units than the limit: each record still
	// succeeds.
	for i := range backup.MaxRestoreEvents + 2 {
		if err := ops.RecordRestoreEvent(ctx, enter, id, "cancel "+strconv.Itoa(i)); err != nil {
			t.Fatalf("record event %d: %v", i, err)
		}
	}

	events, err := ops.RestoreEvents(ctx, id)
	if err != nil {
		t.Fatalf("read the events: %v", err)
	}

	if len(events) != backup.MaxRestoreEvents || !strings.Contains(events[len(events)-1], ": up to 3 more") {
		t.Fatalf(
			"events = %d with the last %q, want the limit with a summary of up to 3",
			len(events), events[len(events)-1],
		)
	}
}

func testRestoreOpFencedWrites(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ops := restorePortsOf(t, s).ops
	durableOps := s.DurableOperationsPort()
	ctx := t.Context()
	id := mustStartRestoreOp(t, ops)
	held := mustClaimRestoreOp(t, durableOps, "instance-a")

	if err := ops.RecordRestoreReport(ctx, held.Claim.Step(backup.RestoreStepCheck), id, devReport(1)); err != nil {
		t.Fatalf("record the report: %v", err)
	}

	mustHaveStep(t, durableOps, held.ID, backup.RestoreStepCheck)

	result := []byte(`{"digest":"abc","damaged":1,"created":true}`)
	err := ops.MarkRestoreApplying(
		ctx,
		held.Claim.Step(backup.RestoreStepPreBackup),
		id,
		"bkp-pre",
		result,
	)
	if err != nil {
		t.Fatalf("mark applying: %v", err)
	}

	mustHaveStep(t, durableOps, held.ID, backup.RestoreStepPreBackup)
	mustStepResult(t, durableOps, held.ID, backup.RestoreStepPreBackup, result)

	ended := now()
	final := devReport(2)

	row, err := ops.FinishRestore(ctx, held.Claim.Step(backup.RestoreStepFinish), backup.RestoreEnd{
		ID: id, State: backup.RestoreSucceeded, Error: "", EndedAt: ended, DevReport: &final, LeaveMaintenance: false,
		Audit:         nil,
		LiveUnchanged: false,
	})
	if err != nil {
		t.Fatalf("finish: %v", err)
	}

	mustHaveStep(t, durableOps, held.ID, backup.RestoreStepFinish)

	if row.State != backup.RestoreSucceeded || row.PreBackupID != "bkp-pre" || !row.EndedAt.Equal(ended) ||
		row.DevReport == nil || row.DevReport.Classes[backup.RemovedPrincipals] != 2 {
		t.Fatalf("finished restore = %+v, want succeeded with the pre-backup, the final report and the end time", row)
	}

	_, err = ops.FinishRestore(ctx, held.Claim.Step("finish-again"), backup.RestoreEnd{
		ID: id, State: backup.RestoreFailed, Error: "late", EndedAt: ended, DevReport: nil, LeaveMaintenance: false,
		Audit:         nil,
		LiveUnchanged: false,
	})
	if !errors.Is(err, backup.ErrRestoreNotRunning) {
		t.Fatalf("second finish: error = %v, want ErrRestoreNotRunning", err)
	}

	mustLackStep(t, durableOps, held.ID, "finish-again")
}

// devReport returns a dev report that names n removed principals.
func devReport(n int64) backup.DevStripReport {
	return backup.DevStripReport{
		LeftOutJobs:     nil,
		Principals:      nil,
		OtherPrincipals: 0,
		OtherCounts:     nil,
		Approvers:       nil,
		Warnings:        nil,
		PreBackupFound:  nil,
		NotHeld:         nil,
		UnprovenKey:     nil,
		HeldUnits:       nil, MoreHeldUnits: false,
		Runners:       nil,
		Shreds:        nil,
		IssuerKeys:    nil,
		Notifications: nil,
		Retractions:   nil,
		ErrorCode:     "",
		Jobs:          nil,
		Classes:       map[backup.DevRemovalClass]int64{backup.RemovedPrincipals: n},
	}
}

func testRestoreOpFenceRefused(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	cases := []struct {
		name  string
		fence func(t *testing.T, s durable.Store, held durable.Operation) durable.StepFence
		want  error
	}{
		{
			name: "a replaced claim",
			fence: func(t *testing.T, s durable.Store, held durable.Operation) durable.StepFence {
				t.Helper()
				replaceClaim(t, s, held)

				return held.Claim.Step(backup.RestoreStepPreBackup)
			},
			want: durable.ErrClaimLost,
		},
		{
			name: "a canceled operation",
			fence: func(t *testing.T, s durable.Store, held durable.Operation) durable.StepFence {
				t.Helper()
				cancelOnly(t, s, held)

				return held.Claim.Step(backup.RestoreStepPreBackup)
			},
			want: durable.ErrCanceled,
		},
		{
			name: "the live claim of another operation",
			fence: func(t *testing.T, s durable.Store, _ durable.Operation) durable.StepFence {
				t.Helper()

				mustStartDurable(t, s, "other")

				return mustClaimDurable(t, s).Claim.Step(backup.RestoreStepPreBackup)
			},
			want: durable.ErrClaimLost,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newStore(t)
			ops := restorePortsOf(t, s).ops
			durableOps := s.DurableOperationsPort()
			id := mustStartRestoreOp(t, ops)
			held := mustClaimRestoreOp(t, durableOps, "instance-a")
			fence := tc.fence(t, durableOps, held)

			if err := ops.RecordRestoreReport(t.Context(), fence, id, devReport(1)); !errors.Is(err, tc.want) {
				t.Fatalf("record the report with %s: error = %v, want %v", tc.name, err, tc.want)
			}

			if err := ops.MarkRestoreApplying(t.Context(), fence, id, "bkp-pre", nil); !errors.Is(err, tc.want) {
				t.Fatalf("mark applying with %s: error = %v, want %v", tc.name, err, tc.want)
			}

			_, err := ops.FinishRestore(t.Context(), fence, backup.RestoreEnd{
				ID: id, State: backup.RestoreFailed, Error: "stale", EndedAt: now(), DevReport: nil,
				LeaveMaintenance: false, Audit: nil,
				LiveUnchanged: false,
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("finish with %s: error = %v, want %v", tc.name, err, tc.want)
			}

			if row := mustGetRestore(t, s, id); row.State != backup.RestoreChecking || row.PreBackupID != "" ||
				row.DevReport != nil {
				t.Fatalf("restore after refused writes = %+v, want it checking and unchanged", row)
			}

			mustLackStep(t, durableOps, held.ID, backup.RestoreStepPreBackup)
		})
	}
}

func testRestoreOpFinishLeaves(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	cases := []struct {
		name     string
		operator bool
		leave    bool
		want     maintenance.State
	}{
		{
			name: "entered by the restore, leave", operator: false, leave: true,
			want: maintenance.StateNormal,
		},
		{
			name: "entered by the restore, stay", operator: false, leave: false,
			want: maintenance.StateMaintenance,
		},
		{
			name: "entered by an operator, leave", operator: true, leave: true,
			want: maintenance.StateMaintenance,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newStore(t)
			ops := restorePortsOf(t, s).ops
			id := mustStartRestoreOp(t, ops)
			held := mustClaimRestoreOp(t, s.DurableOperationsPort(), "instance-a")

			if tc.operator {
				enterByOperator(t, s)
			} else {
				enterByRestore(t, ops, held, id)
			}

			_, err := ops.FinishRestore(t.Context(), held.Claim.Step(backup.RestoreStepFinish), backup.RestoreEnd{
				ID: id, State: backup.RestoreFailed, Error: "corrupt", EndedAt: now(), DevReport: nil,
				LeaveMaintenance: tc.leave, Audit: nil,
				LiveUnchanged: false,
			})
			if err != nil {
				t.Fatalf("finish failed: %v", err)
			}

			if got, stateErr := s.GetState(t.Context()); stateErr != nil || got != tc.want {
				t.Fatalf("installation state after the end = %s, %v, want %s", got, stateErr, tc.want)
			}
		})
	}
}

func testRestoreOpFailEnded(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	cases := []failEndedCase{
		{
			name: "canceled before maintenance mode", end: cancelAndRelease, enter: enterNone, leave: true,
			steps: nil, code: "", text: backup.RestoreCanceledText, state: maintenance.StateNormal,
		},
		{
			name: "canceled in its maintenance mode", end: cancelAndRelease, enter: enterRestore, leave: true,
			steps: nil, code: "", text: backup.RestoreCanceledText, state: maintenance.StateNormal,
		},
		{
			name: "canceled in its maintenance mode with the hold", end: cancelAndRelease, enter: enterRestore,
			leave: false, steps: nil, code: "", text: backup.RestoreCanceledText, state: maintenance.StateMaintenance,
		},
		{
			name: "canceled in the maintenance mode of an operator", end: cancelAndRelease, enter: enterOperator,
			leave: true, steps: nil, code: "", text: backup.RestoreCanceledText, state: maintenance.StateMaintenance,
		},
		{
			name: "failed with no end write", end: failFinal, enter: enterRestore, leave: true,
			steps: nil, code: "", text: backup.RestoreStoppedText, state: maintenance.StateNormal,
		},
		{
			name: "failed after the swap with no end write", end: failFinal, enter: enterRestore, leave: true,
			steps: []string{backup.RestoreStepSwap},
			code:  backup.CodeDataNotChecked, text: "", state: maintenance.StateNormal,
		},
		{
			name: "failed after the audit entries of a failure with no end write", end: failFinal, enter: enterRestore,
			leave: true, steps: []string{backup.RestoreStepSwap, backup.RestoreStepAfterApply},
			code: backup.CodeDataNotChecked, text: "",
			state: maintenance.StateNormal,
		},
		{
			name: "failed after leaving maintenance with checked data", end: failFinal, enter: enterRestore,
			leave: true, steps: []string{
				backup.RestoreStepSwap, backup.RestoreStepAfterApply, backup.RestoreStepLeaveMaintenance,
			},
			code: backup.CodeDataLive, text: backup.ErrRestoredDataLive.Error(), state: maintenance.StateNormal,
		},
		{
			name: "canceled after the swap", end: cancelAndRelease, enter: enterRestore, leave: true,
			steps: []string{backup.RestoreStepSwap},
			code:  backup.CodeDataNotChecked, text: "", state: maintenance.StateNormal,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runFailEnded(t, newStore(t), tc)
		})
	}
}

// failEndedCase is one case of testRestoreOpFailEnded: how the operation
// ends, who entered maintenance mode, whether the hold lets the fail leave
// it, the steps that it recorded, and the error text and the state after the
// fail. An empty text is the one of a database that is restored.
type failEndedCase struct {
	name  string
	end   func(t *testing.T, s durable.Store, held durable.Operation)
	enter enterBy
	leave bool
	// steps are the steps that the operation recorded before its end.
	steps []string
	text  string
	code  backup.RestoreErrorCode
	state maintenance.State
}

// enterBy names who moved the installation to maintenance mode in a case.
type enterBy int

// The parties of enterBy.
const (
	enterNone enterBy = iota
	enterRestore
	enterOperator
)

// runFailEnded starts and claims a restore on s, ends its operation as tc
// says, and checks what FailEndedRestores does to the row and the state.
func runFailEnded(t *testing.T, s RestoreStore, tc failEndedCase) {
	t.Helper()

	ops := restorePortsOf(t, s).ops
	durableOps := s.DurableOperationsPort()
	id := mustStartRestoreOp(t, ops)
	held := mustClaimRestoreOp(t, durableOps, "instance-a")

	enterAs(t, s, held, id, tc.enter)
	recordSteps(t, durableOps, held, tc.steps)
	tc.end(t, durableOps, held)

	ended := now()

	ids := []backup.RestoreID{id}

	failed, err := ops.FailEndedRestores(t.Context(), ended, tc.leave, ids)
	if err != nil || len(failed) != 1 || failed[0].ID != id {
		t.Fatalf("fail ended restores = %+v, %v, want the row of %s", failed, err, id)
	}

	row := mustGetRestore(t, s, id)
	if row.State != backup.RestoreFailed || !tc.hasText(row.Error) || !row.EndedAt.Equal(ended) {
		t.Fatalf("restore after the fail = %+v, want failed with %q, or a restored database for no text", row, tc.text)
	}

	if code := codeOf(row); code != tc.code {
		t.Fatalf("error code after the fail = %q, want %q", code, tc.code)
	}

	if got, stateErr := s.GetState(t.Context()); stateErr != nil || got != tc.state {
		t.Fatalf("installation state after the fail = %s, %v, want %s", got, stateErr, tc.state)
	}

	again, err := ops.FailEndedRestores(t.Context(), ended, tc.leave, ids)
	if err != nil || len(again) != 0 {
		t.Fatalf("second fail of ended restores = %+v, %v, want none", again, err)
	}
}

// hasText reports whether got is the text of tc. For an empty text, got must say
// that the database is restored.
func (tc failEndedCase) hasText(got string) bool {
	if tc.text == "" {
		return strings.Contains(got, ": "+backup.AfterSwapText+": ")
	}

	return got == tc.text
}

// recordSteps records steps with no result under the claim of held.
func recordSteps(t *testing.T, s durable.Store, held durable.Operation, steps []string) {
	t.Helper()

	for _, step := range steps {
		if err := s.RecordStep(t.Context(), held.Claim.Step(step), nil); err != nil {
			t.Fatalf("record %s: %v", step, err)
		}
	}
}

// codeOf returns the error code of row, or an empty code when it has none.
func codeOf(row backup.RestoreRecord) backup.RestoreErrorCode {
	if row.DevReport == nil {
		return ""
	}

	return row.DevReport.ErrorCode
}

// enterAs moves the installation of s to maintenance mode as the party by
// does: the restore id under the fence of held, an operator, or nobody.
func enterAs(t *testing.T, s RestoreStore, held durable.Operation, id backup.RestoreID, by enterBy) {
	t.Helper()

	switch by {
	case enterRestore:
		enterByRestore(t, restorePortsOf(t, s).ops, held, id)
	case enterOperator:
		enterByOperator(t, s)
	case enterNone:
	default:
		t.Fatalf("unknown party %d", by)
	}
}

// enterByRestore moves the installation to maintenance mode under the fence
// of the enter-maintenance step of held, as the step of the restore id does
// before its confirm.
func enterByRestore(t *testing.T, ops backup.RestoreOperations, held durable.Operation, id backup.RestoreID) {
	t.Helper()

	enter := held.Claim.Step(backup.RestoreStepEnterMaintenance)

	err := ops.SetRestoreMaintenance(t.Context(), enter, id, maintenance.StateNormal, maintenance.StateMaintenance)
	if err != nil {
		t.Fatalf("enter maintenance mode under the fence: %v", err)
	}
}

// enterByOperator moves the installation to maintenance mode with no
// restore, as an operator does.
func enterByOperator(t *testing.T, s RestoreStore) {
	t.Helper()

	if err := s.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode as an operator: %v", err)
	}
}

// cancelAndRelease cancels the operation of held and releases its claim, so
// the operation ends canceled with no end write of the restore.
func cancelAndRelease(t *testing.T, s durable.Store, held durable.Operation) {
	t.Helper()

	if err := s.Cancel(t.Context(), held.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	if err := s.Release(t.Context(), held.Claim); err != nil {
		t.Fatalf("release: %v", err)
	}
}

// failFinal ends the operation of held failed, as the runner does after a
// step that panicked.
func failFinal(t *testing.T, s durable.Store, held durable.Operation) {
	t.Helper()

	failure := durable.Failure{Message: "panic", Final: true, RetryAfter: 0}
	if err := s.Fail(t.Context(), held.Claim, failure); err != nil {
		t.Fatalf("fail: %v", err)
	}
}

func testRestoreOpFailEndedLive(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ops := restorePortsOf(t, s).ops
	durableOps := s.DurableOperationsPort()
	id := mustStartRestoreOp(t, ops)

	// A pending operation, then a running one with a live claim, then one
	// whose claim expired: no instance ended any of them.
	phases := []struct {
		name  string
		owner string
		lease time.Duration
	}{
		{name: "pending", owner: "", lease: 0},
		{name: "running", owner: "instance-a", lease: time.Hour},
		{name: "expired", owner: "instance-b", lease: time.Millisecond},
	}

	for _, phase := range phases {
		if phase.owner != "" {
			// The expired phase claims only after the live claim of the
			// running phase; a claim that finds no work leaves it live.
			_, err := durableOps.Claim(t.Context(), durable.ClaimRequest{
				Owner: phase.owner, Kinds: []durable.Kind{backup.RestoreOperationKind}, MaxVersions: nil,
				Lease: phase.lease, TakeCanceled: false,
			})
			if err != nil && !errors.Is(err, durable.ErrNoWork) {
				t.Fatalf("claim for the %s phase: %v", phase.name, err)
			}
		}

		failed, err := ops.FailEndedRestores(t.Context(), now(), true, []backup.RestoreID{id})
		if err != nil || len(failed) != 0 {
			t.Fatalf("fail ended restores with a %s operation = %+v, %v, want none", phase.name, failed, err)
		}

		if row := mustGetRestore(t, s, id); row.State != backup.RestoreChecking {
			t.Fatalf("restore with a %s operation = %+v, want checking", phase.name, row)
		}
	}
}

func testRestoreOpEnter(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ops := restorePortsOf(t, s).ops
	durableOps := s.DurableOperationsPort()
	id := mustStartRestoreOp(t, ops)
	held := mustClaimRestoreOp(t, durableOps, "instance-a")
	ctx := t.Context()

	if entered, err := ops.RestoreMaintenanceEntered(ctx, id); err != nil || entered {
		t.Fatalf("maintenance flag before the enter = %t, %v, want false", entered, err)
	}

	enterByRestore(t, ops, held, id)

	if holds, err := ops.HoldsRestoreMaintenance(ctx, id); err != nil || !holds {
		t.Fatalf("maintenance flag after the enter = %t, %v, want true", holds, err)
	}

	_, err := ops.RestoreMaintenanceEntered(
		ctx,
		backup.MintRestoreID(),
	)
	if !errors.Is(err, backup.ErrRestoreNotFound) {
		t.Fatalf("maintenance flag of an unknown restore: error = %v, want ErrRestoreNotFound", err)
	}

	// The state change records no step: only the confirm does.
	mustLackStep(t, durableOps, held.ID, backup.RestoreStepEnterMaintenance)
	mustState(t, s, maintenance.StateMaintenance)

	enter := held.Claim.Step(backup.RestoreStepEnterMaintenance)

	_, err = ops.ConfirmRestoreMaintenance(ctx, enter, id, maintenance.StateNormal, nil)
	if !errors.Is(err, maintenance.ErrStateChanged) {
		t.Fatalf("confirm of a state that is not stored: error = %v, want ErrStateChanged", err)
	}

	mustLackStep(t, durableOps, held.ID, backup.RestoreStepEnterMaintenance)

	canceled := []string{"stack acme/web", "workspace acme/net"}

	entered, err := ops.ConfirmRestoreMaintenance(ctx, enter, id, maintenance.StateMaintenance, canceled)
	if err != nil || !entered {
		t.Fatalf("confirm after the enter = %t, %v, want entered", entered, err)
	}

	mustHaveStep(t, durableOps, held.ID, backup.RestoreStepEnterMaintenance)
	mustEnterResult(t, durableOps, held, canceled)

	// The leave clears the flag, and its confirm records the leave step.
	leave := held.Claim.Step(backup.RestoreStepLeaveMaintenance)

	err = ops.LeaveRestoreMaintenance(ctx, leave, id)
	if err != nil {
		t.Fatalf("leave under the fence: %v", err)
	}

	entered, err = ops.ConfirmRestoreMaintenance(
		ctx,
		leave,
		id,
		maintenance.StateNormal,
		nil,
	)
	if err != nil ||
		entered {
		t.Fatalf("confirm after the leave = %t, %v, want not entered", entered, err)
	}

	mustHaveStep(t, durableOps, held.ID, backup.RestoreStepLeaveMaintenance)
	mustState(t, s, maintenance.StateNormal)
}

// mustEnterResult proves that the enter step of held records the flag, the
// canceled units and the claim token, as EncodeRestoreMaintenance makes them.
func mustEnterResult(t *testing.T, ops durable.Store, held durable.Operation, canceled []string) {
	t.Helper()

	op, err := ops.Get(t.Context(), held.ID)
	if err != nil {
		t.Fatalf("get operation %s: %v", held.ID, err)
	}

	rec, ok := op.Step(backup.RestoreStepEnterMaintenance)
	if !ok {
		t.Fatalf("operation %s has no enter step", held.ID)
	}

	got, err := backup.DecodeRestoreMaintenance(rec.Result)
	if err != nil {
		t.Fatalf("decode the enter result %q: %v", rec.Result, err)
	}

	if !got.Entered || got.Token != held.Claim.Token || !slices.Equal(got.Canceled, canceled) {
		t.Fatalf("enter result = %+v, want entered, token %d and the units %v", got, held.Claim.Token, canceled)
	}
}

func testRestoreOpEnterRaced(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ops := restorePortsOf(t, s).ops
	durableOps := s.DurableOperationsPort()
	id := mustStartRestoreOp(t, ops)
	held := mustClaimRestoreOp(t, durableOps, "instance-a")
	enter := held.Claim.Step(backup.RestoreStepEnterMaintenance)

	enterByRestore(t, ops, held, id)

	// Work raced the enter: the enter moves back to normal under the fence.
	err := ops.SetRestoreMaintenance(t.Context(), enter, id, maintenance.StateMaintenance, maintenance.StateNormal)
	if err != nil {
		t.Fatalf("move back to normal: %v", err)
	}

	mustLackStep(t, durableOps, held.ID, backup.RestoreStepEnterMaintenance)
	mustState(t, s, maintenance.StateNormal)

	// An end with the leave changes nothing: the flag is clear.
	enterByOperator(t, s)

	_, err = ops.FinishRestore(t.Context(), held.Claim.Step(backup.RestoreStepFinish), backup.RestoreEnd{
		ID: id, State: backup.RestoreFailed, Error: "raced", EndedAt: now(), DevReport: nil, LeaveMaintenance: true,
		Audit:         nil,
		LiveUnchanged: false,
	})
	if err != nil {
		t.Fatalf("finish: %v", err)
	}

	mustState(t, s, maintenance.StateMaintenance)
}

// testRestoreOpHeldLeave marks a waiting change of the audit chain after the
// restore entered maintenance mode, as a start of another instance does. The
// leave step and the end of the restore keep maintenance mode for the change.
func testRestoreOpHeldLeave(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ops := restorePortsOf(t, s).ops
	id := mustStartRestoreOp(t, ops)
	held := mustClaimRestoreOp(t, s.DurableOperationsPort(), "instance-a")
	leave := held.Claim.Step(backup.RestoreStepLeaveMaintenance)

	enterByRestore(t, ops, held, id)
	changeChainRecord(t, s, func(rec *audit.ChainRecord) { rec.Pending = true })

	if err := ops.LeaveRestoreMaintenance(t.Context(), leave, id); !errors.Is(err, maintenance.ErrHeld) {
		t.Errorf("leave while a change waits: %v, want ErrHeld", err)
	}

	if holds, err := ops.HoldsRestoreMaintenance(t.Context(), id); err != nil || !holds {
		t.Errorf("maintenance flag after the refused leave = %t, %v, want true", holds, err)
	}

	mustState(t, s, maintenance.StateMaintenance)

	stale := leave
	stale.Token++

	if err := ops.LeaveRestoreMaintenance(t.Context(), stale, id); !errors.Is(err, durable.ErrClaimLost) {
		t.Errorf("leave with another claim: %v, want ErrClaimLost", err)
	}

	endWhileAChangeWaits(t, s, held, id)
}

// endWhileAChangeWaits ends the restore id of held failed, while a change of the
// audit chain waits. The restore must end, and maintenance mode must stay.
func endWhileAChangeWaits(t *testing.T, s RestoreStore, held durable.Operation, id backup.RestoreID) {
	t.Helper()

	ops := restorePortsOf(t, s).ops

	_, err := ops.FinishRestore(t.Context(), held.Claim.Step(backup.RestoreStepFinish), backup.RestoreEnd{
		ID: id, State: backup.RestoreFailed, Error: "failed", EndedAt: now(), DevReport: nil, LeaveMaintenance: true,
		Audit:         nil,
		LiveUnchanged: false,
	})
	if err != nil {
		t.Fatalf("finish: %v", err)
	}

	if row := mustGetRestore(t, s, id); row.State != backup.RestoreFailed {
		t.Errorf("restore after the finish = %+v, want failed", row)
	}

	mustState(t, s, maintenance.StateMaintenance)
}

// EndRestoreWhileAChangeWaits ends a restore that entered maintenance mode on s
// while a change of the audit chain waits, and returns the ID of the restore. The
// mode stays, so the test of an adapter checks that the log of s says why.
func EndRestoreWhileAChangeWaits(t *testing.T, s RestoreStore) backup.RestoreID {
	t.Helper()

	ops := restorePortsOf(t, s).ops
	id := mustStartRestoreOp(t, ops)
	held := mustClaimRestoreOp(t, s.DurableOperationsPort(), "instance-a")

	enterByRestore(t, ops, held, id)
	changeChainRecord(t, s, func(rec *audit.ChainRecord) { rec.Pending = true })
	endWhileAChangeWaits(t, s, held, id)

	return id
}

func testRestoreOpEnterOperator(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ops := restorePortsOf(t, s).ops
	durableOps := s.DurableOperationsPort()
	id := mustStartRestoreOp(t, ops)
	held := mustClaimRestoreOp(t, durableOps, "instance-a")

	enterByOperator(t, s)

	enter := held.Claim.Step(backup.RestoreStepEnterMaintenance)

	err := ops.SetRestoreMaintenance(t.Context(), enter, id, maintenance.StateNormal, maintenance.StateMaintenance)
	if !errors.Is(err, maintenance.ErrStateChanged) {
		t.Fatalf("enter in the maintenance mode of an operator: error = %v, want ErrStateChanged", err)
	}

	entered, err := ops.ConfirmRestoreMaintenance(t.Context(), enter, id, maintenance.StateMaintenance, nil)
	if err != nil || entered {
		t.Fatalf("confirm in the maintenance mode of an operator = %t, %v, want not entered", entered, err)
	}

	mustHaveStep(t, durableOps, held.ID, backup.RestoreStepEnterMaintenance)
}

func testRestoreOpEnterRefused(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	cases := []struct {
		name string
		end  func(t *testing.T, s durable.Store, held durable.Operation)
		want error
		// recorded is true when the enter step is recorded before the end.
		recorded bool
	}{
		{name: "replaced", end: replaceAndForget, want: durable.ErrClaimLost, recorded: false},
		{name: "canceled", end: cancelOnly, want: durable.ErrCanceled, recorded: false},
		{name: "canceled after the enter step", end: cancelOnly, want: durable.ErrCanceled, recorded: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newStore(t)
			ops := restorePortsOf(t, s).ops
			durableOps := s.DurableOperationsPort()
			id := mustStartRestoreOp(t, ops)
			held := mustClaimRestoreOp(t, durableOps, "instance-a")

			if tc.recorded {
				recordEnterStep(t, durableOps, held)
			}

			tc.end(t, durableOps, held)

			enter := held.Claim.Step(backup.RestoreStepEnterMaintenance)

			err := ops.SetRestoreMaintenance(
				t.Context(), enter, id, maintenance.StateNormal, maintenance.StateMaintenance,
			)
			if !errors.Is(err, tc.want) {
				t.Fatalf("enter by a %s claim: error = %v, want %v", tc.name, err, tc.want)
			}

			_, err = ops.ConfirmRestoreMaintenance(
				t.Context(),
				enter,
				id,
				maintenance.StateNormal,
				nil,
			)
			if !errors.Is(err, tc.want) {
				t.Fatalf("confirm by a %s claim: error = %v, want %v", tc.name, err, tc.want)
			}

			mustState(t, s, maintenance.StateNormal)

			if tc.recorded {
				mustHaveStep(t, durableOps, held.ID, backup.RestoreStepEnterMaintenance)
			} else {
				mustLackStep(t, durableOps, held.ID, backup.RestoreStepEnterMaintenance)
			}
		})
	}
}

func testRestoreOpAudit(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ops := restorePortsOf(t, s).ops
	durableOps := s.DurableOperationsPort()
	ctx := t.Context()
	id := mustStartRestoreOp(t, ops)
	held := mustClaimRestoreOp(t, durableOps, "instance-a")

	err := ops.MarkRestoreApplying(
		ctx,
		held.Claim.Step(backup.RestoreStepPreBackup),
		id,
		"bkp-pre",
		nil,
	)
	if err != nil {
		t.Fatalf("mark applying: %v", err)
	}

	recordSteps(t, durableOps, held, []string{backup.RestoreStepSwap})

	after := held.Claim.Step(backup.RestoreStepAfterApply)
	entries := []audit.Entry{
		ServerChange(now(), "restore "+id.String()),
		ServerChange(now(), "restore "+id.String()+" removed dev principal"),
	}

	stored, err := ops.AppendRestoreAudit(ctx, after, id, entries)
	if err != nil || len(stored) != len(entries) || stored[1].Sequence != stored[0].Sequence+1 {
		t.Fatalf("append the audit entries = %+v, %v, want two entries in order", stored, err)
	}

	mustHaveCheckedRestore(t, durableOps, held.ID, entries)

	last := stored[len(stored)-1]

	// A second append of the same step, as after a takeover, adds no entry.
	if _, err := ops.AppendRestoreAudit(ctx, after, id, entries); !errors.Is(err, durable.ErrStepDone) {
		t.Fatalf("second append: error = %v, want ErrStepDone", err)
	}

	if got := lastServerEntry(t, s); got.Sequence != last.Sequence || got.Hash != last.Hash {
		t.Fatalf("last server entry = %+v, want the last entry of the restore %+v", got, last)
	}

	// A stale holder appends nothing.
	replaceClaim(t, durableOps, held)

	stale := held.Claim.Step("after-apply-stale")
	if _, err := ops.AppendRestoreAudit(ctx, stale, id, entries); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("append by a stale holder: error = %v, want ErrClaimLost", err)
	}

	if again := lastServerEntry(t, s); again.Sequence != last.Sequence {
		t.Fatalf("last server entry after a stale append = %+v, want sequence %d", again, last.Sequence)
	}
}

// mustHaveCheckedRestore checks that a successful audit append records that
// the restore checked the data, even if the operation stops before its end.
func mustHaveCheckedRestore(t *testing.T, ops durable.Store, id durable.ID, entries []audit.Entry) {
	t.Helper()

	op, getErr := ops.Get(t.Context(), id)
	if getErr != nil {
		t.Fatalf("read the operation after the check: %v", getErr)
	}

	step, found := op.Step(backup.RestoreStepAfterApply)
	if !found || len(step.Result) == 0 || !slices.Equal(step.Result, backup.RestoreAuditResult(entries)) {
		t.Fatalf("step of the check = %+v, want the record of a successful check", step)
	}

	op.State = durable.StateFailed
	if text, report := backup.StoppedRestoreEnd(op); text != backup.ErrRestoredDataLive.Error() ||
		report == nil || report.ErrorCode != backup.CodeDataLive {
		t.Fatalf("end with checked data = %q, %+v, want the code of checked data", text, report)
	}
}

// mustRefuseSwappedEnd checks that the transaction that appends the audit
// entries also checks the swap record.
func mustRefuseSwappedEnd(t *testing.T, ops backup.RestoreOperations, fence durable.StepFence, end backup.RestoreEnd) {
	t.Helper()

	end.LiveUnchanged = true

	if _, err := ops.FinishRestore(t.Context(), fence, end); !errors.Is(err, backup.ErrRestoreLiveChanged) {
		t.Fatalf("end with audit entries and no swap after the swap: error = %v, want ErrRestoreLiveChanged", err)
	}
}

// testRestoreOpFinishAudit proves that the end of a restore and its audit
// entries are one write: they commit together, and a refused entry or a stale
// claim keeps the restore running with no entry.
func testRestoreOpFinishAudit(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ops := restorePortsOf(t, s).ops
	durableOps := s.DurableOperationsPort()
	ctx := t.Context()
	id := mustStartRestoreOp(t, ops)
	held := mustClaimRestoreOp(t, durableOps, "instance-a")
	fence := held.Claim.Step(durable.StepFailed)

	// The first entry makes the log not empty.
	appender, ok := any(s).(interface {
		AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error)
	})
	if !ok {
		t.Fatal("the store does not append server entries")
	}

	if _, err := appender.AppendServer(ctx, ServerChange(now(), "before the end")); err != nil {
		t.Fatalf("append an entry: %v", err)
	}

	before := lastServerEntry(t, s)
	end := backup.RestoreEnd{
		ID: id, State: backup.RestoreFailed, Error: "stopped", EndedAt: now(), DevReport: nil, LeaveMaintenance: false,
		LiveUnchanged: false,
		Audit: []audit.Entry{
			ServerChange(now(), "restore "+id.String()+" event"),
			ServerChange(now(), "restore "+id.String()+" failed"),
		},
	}

	invalid := ServerChange(now(), "restore "+id.String()+" failed")
	invalid.Action = ""

	refused := end
	refused.Audit = append(slices.Clone(end.Audit), invalid)

	if _, err := ops.FinishRestore(ctx, fence, refused); err == nil {
		t.Fatal("finish with an entry that is not valid = nil, want an error")
	}

	recordSteps(t, durableOps, held, []string{backup.RestoreStepSwap})

	mustRefuseSwappedEnd(t, ops, fence, end)

	stale := fence
	stale.Token++

	if _, err := ops.FinishRestore(ctx, stale, end); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("finish by a stale holder: error = %v, want ErrClaimLost", err)
	}

	mustLackStep(t, durableOps, held.ID, durable.StepFailed)

	if row, err := s.GetRestore(ctx, id); err != nil || row.State != backup.RestoreChecking {
		t.Fatalf("restore after the refused ends = %q, %v, want checking", row.State, err)
	}

	if got := lastServerEntry(t, s); got.Sequence != before.Sequence {
		t.Fatalf("last server entry after the refused ends = %+v, want sequence %d", got, before.Sequence)
	}

	row, err := ops.FinishRestore(ctx, fence, end)
	if err != nil || row.State != backup.RestoreFailed {
		t.Fatalf("finish = %q, %v, want failed", row.State, err)
	}

	mustHaveStep(t, durableOps, held.ID, durable.StepFailed)

	last := lastServerEntry(t, s)
	if last.Sequence != before.Sequence+2 || last.Object != end.Audit[1].Object {
		t.Fatalf("last server entry = %+v, want %q at sequence %d", last, end.Audit[1].Object, before.Sequence+2)
	}
}

// lastServerEntry returns the entry with the highest sequence of the
// server scope of s. A store with the restore ports reads its audit log, so
// the case fails when s has no reader.
func lastServerEntry(t *testing.T, s RestoreStore) audit.Entry {
	t.Helper()

	reader, ok := any(s).(audit.EntryReader)
	if !ok {
		t.Fatal("the store does not implement audit.EntryReader")
	}

	last, found, err := reader.LastEntry(t.Context(), audit.ServerScope)
	if err != nil || !found {
		t.Fatalf("last server entry: %t, %v", found, err)
	}

	return last
}

// mustState fails the test unless the installation state of s is want.
func mustState(t *testing.T, s RestoreStore, want maintenance.State) {
	t.Helper()

	if got, err := s.GetState(t.Context()); err != nil || got != want {
		t.Fatalf("installation state = %s, %v, want %s", got, err, want)
	}
}

// replaceClaim releases the claim of held, and a second instance claims the
// operation again with a new token. It returns the operation of the new
// claim.
func replaceClaim(t *testing.T, s durable.Store, held durable.Operation) durable.Operation {
	t.Helper()

	if err := s.Release(t.Context(), held.Claim); err != nil {
		t.Fatalf("release: %v", err)
	}

	return mustClaimRestoreOp(t, s, "instance-b")
}

// replaceAndForget runs replaceClaim for a case that needs no new claim.
func replaceAndForget(t *testing.T, s durable.Store, held durable.Operation) {
	t.Helper()
	replaceClaim(t, s, held)
}

// cancelOnly asks for the cancel of the operation of held.
func cancelOnly(t *testing.T, s durable.Store, held durable.Operation) {
	t.Helper()

	if err := s.Cancel(t.Context(), held.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
}

// recordEnterStep records the enter-maintenance step of held with no result,
// so that the step is done before a later cancel.
func recordEnterStep(t *testing.T, s durable.Store, held durable.Operation) {
	t.Helper()

	if err := s.RecordStep(t.Context(), held.Claim.Step(backup.RestoreStepEnterMaintenance), nil); err != nil {
		t.Fatalf("record the enter step: %v", err)
	}
}

// cleanupDeferral is the input of one DeferRestoreCleanup call.
type cleanupDeferral struct {
	id      backup.RestoreID
	wait    string
	entries []audit.Entry
}

// validDeferral returns a valid cleanup deferral of restore id.
func validDeferral(id backup.RestoreID) cleanupDeferral {
	return cleanupDeferral{
		id:   id,
		wait: "a session holds a lock",
		entries: []audit.Entry{
			ServerChange(now(), "restore "+id.String()+" cleanup waits"),
			ServerChange(now(), "restore "+id.String()+" cleanup stopped"),
		},
	}
}

// run counts the wait of d under fence f.
func (d cleanupDeferral) run(ctx context.Context, ops backup.RestoreOperations, f durable.StepFence) (int, error) {
	count, err := ops.DeferRestoreCleanup(ctx, f, d.id, d.wait, d.entries)
	if err != nil {
		return count, fmt.Errorf("defer the cleanup of restore %s: %w", d.id, err)
	}

	return count, nil
}

// applyingRestore is a restore that a test moved to applying, with the
// claim of its operation.
type applyingRestore struct {
	ops  backup.RestoreOperations
	id   backup.RestoreID
	held durable.Operation
}

// mustApplyingRestoreOp starts a restore, claims its operation, and moves
// it to applying.
func mustApplyingRestoreOp(t *testing.T, s RestoreStore) applyingRestore {
	t.Helper()

	ops := restorePortsOf(t, s).ops
	id := mustStartRestoreOp(t, ops)
	held := mustClaimRestoreOp(t, s.DurableOperationsPort(), "instance-a")
	pre := held.Claim.Step(backup.RestoreStepPreBackup)

	if err := ops.MarkRestoreApplying(t.Context(), pre, id, "bkp-pre", nil); err != nil {
		t.Fatalf("mark applying: %v", err)
	}

	return applyingRestore{ops: ops, id: id, held: held}
}

// deferralRun counts the waits of one deferral under one fence, from the
// last server entry before the first wait.
type deferralRun struct {
	s      RestoreStore
	fence  durable.StepFence
	d      cleanupDeferral
	before audit.Entry
}

// mustDefer counts one wait and fails unless the count is want and the last
// server entry has the sequence of the entry before the first wait plus
// added.
func (r *deferralRun) mustDefer(t *testing.T, want int, added int64) audit.Entry {
	t.Helper()

	got, err := r.d.run(t.Context(), restorePortsOf(t, r.s).ops, r.fence)
	if err != nil || got != want {
		t.Fatalf("deferral to %d: count %d, error %v", want, got, err)
	}

	last := lastServerEntry(t, r.s)
	if last.Sequence != r.before.Sequence+added {
		t.Fatalf("entry after the deferral to %d = %+v, want sequence %d", want, last, r.before.Sequence+added)
	}

	return last
}

func testRestoreOpDeferCleanup(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ctx := t.Context()
	r := mustApplyingRestoreOp(t, s)
	fence := r.held.Claim.Step(backup.RestoreStepCleanup)
	d := validDeferral(r.id)
	run := deferralRun{s: s, fence: fence, d: d, before: lastServerEntry(t, s)}

	if last := run.mustDefer(t, 1, 1); last.Object != d.entries[0].Object {
		t.Fatalf("entry after the first wait = %+v, want the first entry", last)
	}

	for want := 2; want < backup.MaxCleanupDeferrals; want++ {
		run.mustDefer(t, want, 1)
	}

	if last := run.mustDefer(t, backup.MaxCleanupDeferrals, 2); last.Object != d.entries[1].Object {
		t.Fatalf("entry after the last wait = %+v, want the last entry", last)
	}

	// At the limit the count stays and no entry is added.
	run.mustDefer(t, backup.MaxCleanupDeferrals, 2)

	// A deferral records no step.
	mustLackStep(t, s.DurableOperationsPort(), r.held.ID, backup.RestoreStepCleanup)

	row, err := s.GetRestore(ctx, r.id)
	if err != nil || row.CleanupDeferrals != backup.MaxCleanupDeferrals || row.CleanupWait != d.wait {
		t.Fatalf("restore row = %+v, %v; want %d deferrals with the wait", row, err, backup.MaxCleanupDeferrals)
	}

	listed := mustListRestores(t, s)
	if len(listed) != 1 || listed[0].CleanupDeferrals != backup.MaxCleanupDeferrals || listed[0].CleanupWait != d.wait {
		t.Fatalf("listed restores = %+v, want %d deferrals with the wait", listed, backup.MaxCleanupDeferrals)
	}
}

func testRestoreOpDeferCleanupFence(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ctx := t.Context()
	r := mustApplyingRestoreOp(t, s)
	fence := r.held.Claim.Step(backup.RestoreStepCleanup)

	// A replaced holder counts nothing.
	taken := replaceClaim(t, s.DurableOperationsPort(), r.held)

	_, err := validDeferral(r.id).run(ctx, r.ops, fence)
	if !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("deferral by the replaced holder: error = %v, want ErrClaimLost", err)
	}

	// The fence of restore id cannot count the wait of another restore.
	live := taken.Claim.Step(backup.RestoreStepCleanup)

	_, err = validDeferral(backup.MintRestoreID()).run(ctx, r.ops, live)
	if !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("deferral of another restore: error = %v, want ErrClaimLost", err)
	}

	if got, err := validDeferral(r.id).run(ctx, r.ops, live); err != nil || got != 1 {
		t.Fatalf("deferral by the live holder: count %d, error %v, want 1", got, err)
	}
}

func testRestoreOpDeferCleanupRefused(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	// A checking restore has no cleanup to wait for.
	checking := newStore(t)
	checkingOps := restorePortsOf(t, checking).ops
	checkingID := mustStartRestoreOp(t, checkingOps)
	checkingFence := mustClaimRestoreOp(t, checking.DurableOperationsPort(), "instance-a").
		Claim.Step(backup.RestoreStepCleanup)

	_, checkErr := validDeferral(checkingID).run(t.Context(), checkingOps, checkingFence)
	if !errors.Is(checkErr, backup.ErrRestoreNotRunning) {
		t.Fatalf("deferral of a checking restore: error = %v, want ErrRestoreNotRunning", checkErr)
	}

	// The bad inputs go to an applying restore under a live fence, so only
	// the checks of the input can refuse them.
	s := newStore(t)
	ctx := t.Context()
	r := mustApplyingRestoreOp(t, s)
	ops, id := r.ops, r.id
	fence := r.held.Claim.Step(backup.RestoreStepCleanup)

	bad := map[string]func(d *cleanupDeferral){
		"an empty wait":                func(d *cleanupDeferral) { d.wait = "" },
		"a wait with a break":          func(d *cleanupDeferral) { d.wait = "a\nb" },
		"a wait with a NUL":            func(d *cleanupDeferral) { d.wait = "a\x00b" },
		"a wait with a DEL":            func(d *cleanupDeferral) { d.wait = "a\x7fb" },
		"a wait with a NEL":            func(d *cleanupDeferral) { d.wait = "a\u0085b" },
		"a wait with a line separator": func(d *cleanupDeferral) { d.wait = "a\u2028b" },
		"a wait with a bidi override":  func(d *cleanupDeferral) { d.wait = "a\u202eb" },
		"a wait with invalid UTF-8":    func(d *cleanupDeferral) { d.wait = "a\xffb" },
		"a long wait":                  func(d *cleanupDeferral) { d.wait = strings.Repeat("x", 257) },
		"a bad ID":                     func(d *cleanupDeferral) { d.id = "rst-'; DROP SCHEMA public; --" },
		"no entries":                   func(d *cleanupDeferral) { d.entries = nil },
		"one entry":                    func(d *cleanupDeferral) { d.entries = d.entries[:1] },
		"three entries":                func(d *cleanupDeferral) { d.entries = append(d.entries, d.entries[0]) },
	}

	for name, mutate := range bad {
		d := validDeferral(id)
		mutate(&d)

		if _, err := d.run(ctx, ops, fence); !errors.Is(err, backup.ErrRestoreDeferralInvalid) {
			t.Fatalf("deferral with %s: error = %v, want ErrRestoreDeferralInvalid", name, err)
		}
	}

	badEntries := map[string]func(d *cleanupDeferral){
		"a first entry with no action": func(d *cleanupDeferral) { d.entries[0].Action = "" },
		"a last entry with no action":  func(d *cleanupDeferral) { d.entries[1].Action = "" },
	}

	for name, mutate := range badEntries {
		d := validDeferral(id)
		mutate(&d)

		if _, err := d.run(ctx, ops, fence); err == nil {
			t.Fatalf("deferral with %s: no error, want a refusal", name)
		}
	}

	row, err := s.GetRestore(ctx, id)
	if err != nil || row.CleanupDeferrals != 0 || row.CleanupWait != "" {
		t.Fatalf("restore row after the refusals = %+v, %v; want no deferral", row, err)
	}
}

// swapTry is the input of one CountRestoreSwap call.
type swapTry struct {
	id      backup.RestoreID
	entries []audit.Entry
}

// validSwapTry returns a valid swap try of restore id.
func validSwapTry(id backup.RestoreID) swapTry {
	return swapTry{
		id: id,
		entries: []audit.Entry{
			ServerChange(now(), "restore "+id.String()+" swap rolled back"),
			ServerChange(now(), "restore "+id.String()+" swap stopped"),
		},
	}
}

// run counts the swap try of d under fence f.
func (d swapTry) run(ctx context.Context, ops backup.RestoreOperations, f durable.StepFence) (int, error) {
	earlier, err := ops.CountRestoreSwap(ctx, f, d.id, d.entries)
	if err != nil {
		return earlier, fmt.Errorf("count the swap try of restore %s: %w", d.id, err)
	}

	return earlier, nil
}

// swapTryRun counts the swap tries of one restore under one fence, from the
// last server entry before the first try.
type swapTryRun struct {
	s      RestoreStore
	fence  durable.StepFence
	d      swapTry
	before audit.Entry
}

// mustCount counts one swap try and fails unless the count of the earlier
// tries is want and the last server entry has the sequence of the entry
// before the first try plus added.
func (r *swapTryRun) mustCount(t *testing.T, want int, added int64) audit.Entry {
	t.Helper()

	got, err := r.d.run(t.Context(), restorePortsOf(t, r.s).ops, r.fence)
	if err != nil || got != want {
		t.Fatalf("swap try after %d earlier tries: count %d, error %v", want, got, err)
	}

	last := lastServerEntry(t, r.s)
	if last.Sequence != r.before.Sequence+added {
		t.Fatalf("entry after the swap try after %d = %+v, want sequence %d", want, last, r.before.Sequence+added)
	}

	return last
}

func testRestoreOpCountSwap(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	r := mustApplyingRestoreOp(t, s)
	fence := r.held.Claim.Step(backup.RestoreStepSwap)
	d := validSwapTry(r.id)
	run := swapTryRun{s: s, fence: fence, d: d, before: lastServerEntry(t, s)}

	// The first try has no earlier try and adds no entry.
	run.mustCount(t, 0, 0)

	if last := run.mustCount(t, 1, 1); last.Object != d.entries[0].Object {
		t.Fatalf("entry after the first rollback = %+v, want the first entry", last)
	}

	for want := 2; want < backup.MaxSwapRollbacks; want++ {
		run.mustCount(t, want, 1)
	}

	if last := run.mustCount(t, backup.MaxSwapRollbacks, 2); last.Object != d.entries[1].Object {
		t.Fatalf("entry at the limit = %+v, want the last entry", last)
	}

	// Past the limit the count stays and no entry is added.
	run.mustCount(t, backup.MaxSwapRollbacks+1, 2)
	run.mustCount(t, backup.MaxSwapRollbacks+1, 2)

	// A swap try records no step.
	mustLackStep(t, s.DurableOperationsPort(), r.held.ID, backup.RestoreStepSwap)
}

func testRestoreOpCountSwapFence(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ctx := t.Context()
	r := mustApplyingRestoreOp(t, s)
	fence := r.held.Claim.Step(backup.RestoreStepSwap)

	// A replaced holder counts nothing.
	taken := replaceClaim(t, s.DurableOperationsPort(), r.held)

	if _, err := validSwapTry(r.id).run(ctx, r.ops, fence); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("swap try by the replaced holder: error = %v, want ErrClaimLost", err)
	}

	// The fence of restore id cannot count the swap of another restore.
	live := taken.Claim.Step(backup.RestoreStepSwap)

	if _, err := validSwapTry(backup.MintRestoreID()).run(ctx, r.ops, live); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("swap try of another restore: error = %v, want ErrClaimLost", err)
	}

	if got, err := validSwapTry(r.id).run(ctx, r.ops, live); err != nil || got != 0 {
		t.Fatalf("swap try by the live holder: count %d, error %v, want 0", got, err)
	}

	// A recorded swap step refuses the count: the swap committed.
	if err := s.DurableOperationsPort().RecordStep(ctx, live, nil); err != nil {
		t.Fatalf("record the swap step: %v", err)
	}

	if _, err := validSwapTry(r.id).run(ctx, r.ops, live); !errors.Is(err, durable.ErrStepDone) {
		t.Fatalf("swap try after the swap step: error = %v, want ErrStepDone", err)
	}
}

func testRestoreOpCountSwapRefused(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	// A checking restore has no swap to count.
	checking := newStore(t)
	checkingOps := restorePortsOf(t, checking).ops
	checkingID := mustStartRestoreOp(t, checkingOps)
	checkingFence := mustClaimRestoreOp(t, checking.DurableOperationsPort(), "instance-a").
		Claim.Step(backup.RestoreStepSwap)

	if _, err := validSwapTry(checkingID).run(t.Context(), checkingOps, checkingFence); !errors.Is(
		err, backup.ErrRestoreNotRunning,
	) {
		t.Fatalf("swap try of a checking restore: error = %v, want ErrRestoreNotRunning", err)
	}

	// The bad inputs go to an applying restore under a live fence, so only
	// the checks of the input can refuse them.
	s := newStore(t)
	ctx := t.Context()
	r := mustApplyingRestoreOp(t, s)
	fence := r.held.Claim.Step(backup.RestoreStepSwap)

	bad := map[string]func(d *swapTry){
		"a bad ID":      func(d *swapTry) { d.id = "rst-'; DROP SCHEMA public; --" },
		"no entries":    func(d *swapTry) { d.entries = nil },
		"one entry":     func(d *swapTry) { d.entries = d.entries[:1] },
		"three entries": func(d *swapTry) { d.entries = append(d.entries, d.entries[0]) },
	}

	for name, mutate := range bad {
		d := validSwapTry(r.id)
		mutate(&d)

		if _, err := d.run(ctx, r.ops, fence); !errors.Is(err, backup.ErrRestoreSwapTryInvalid) {
			t.Fatalf("swap try with %s: error = %v, want ErrRestoreSwapTryInvalid", name, err)
		}
	}

	badEntries := map[string]func(d *swapTry){
		"a first entry with no action": func(d *swapTry) { d.entries[0].Action = "" },
		"a last entry with no action":  func(d *swapTry) { d.entries[1].Action = "" },
	}

	for name, mutate := range badEntries {
		d := validSwapTry(r.id)
		mutate(&d)

		if _, err := d.run(ctx, r.ops, fence); err == nil {
			t.Fatalf("swap try with %s: no error, want a refusal", name)
		}
	}

	// No refusal counted a try: the next valid try has no earlier try.
	if got, err := validSwapTry(r.id).run(ctx, r.ops, fence); err != nil || got != 0 {
		t.Fatalf("swap try after the refusals: count %d, error %v, want 0", got, err)
	}
}

// Bypass the constructor to check each adapter before it uses the area as
// a file or schema name. Even an empty input must fail at the name check.
func testRestoreStagingNameHostileInputRefused(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	staging := restorePortsOf(t, newStore(t)).staging
	var input backup.RestoreStageInput
	id := backup.MintRestoreID()

	for _, area := range []backup.StagingArea{
		{Restore: "rst-abcdefghijklmnopq/27", Token: 1},
		{Restore: `rst-abcdefghijklmnopq\27`, Token: 1},
		{Restore: "rst-abcdefghijklmn/../27", Token: 1},
		{Restore: `rst-abc"; SELECT 1; --xy`, Token: 1},
		{Restore: id, Token: 0},
		{Restore: id, Token: -1},
	} {
		if _, _, err := staging.StageRestore(t.Context(), area, input); !errors.Is(err, backup.ErrInvalidRestoreID) {
			t.Errorf("StageRestore(%q) = %v, want ErrInvalidRestoreID", area.String(), err)
		}
	}
}
