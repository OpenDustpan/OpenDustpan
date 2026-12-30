package storetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// restoreWindowCases are the cases of the time between the swap of a restore
// and the end of its checks: the live data is new and nobody checked it.
func restoreWindowCases() []restoreCase {
	return []restoreCase{
		{name: "a leave that names no restore is refused during the checks", test: testWindowLeaveUnnamed},
		{name: "a leave of the audit chain is refused during the checks", test: testWindowLeaveChain},
		{name: "a leave that names an earlier restore is refused during the checks", test: testWindowLeaveEarlier},
		{name: "a leave that names the running restore is refused during the checks", test: testWindowLeaveRunning},
		{name: "a refused leave during the checks does not stop a restore that passes them", test: testWindowPasses},
		{
			name: "an operation that ends after the read of the operations keeps maintenance mode",
			test: testWindowLateEnd,
		},
		{name: "only the holder of the claim passes the checks of a restore", test: testWindowStalePass},
	}
}

// leaveInWindow runs a restore on r whose after-apply hook calls leave and then
// returns result. It fails the test unless the store refused the leave and
// named the restore that runs.
func (r *workerRig) leaveInWindow(
	t *testing.T, result error, leave func(ctx context.Context, s *backup.RestoreService, id backup.RestoreID) error,
) backup.RestoreID {
	t.Helper()

	var (
		restores *backup.RestoreService
		id       backup.RestoreID
		refusals []error
	)

	restores = r.service(t, workerService{
		owner: "instance-w", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0,
		afterApply: func(ctx context.Context) error {
			refusals = append(refusals, leave(ctx, restores, id))

			return result
		},
	})

	id = r.start(t, restores, false, false)
	r.driveToEnd(t, restores, id)

	if len(refusals) == 0 {
		t.Fatal("the after-apply hook did not run")
	}

	for _, err := range refusals {
		mustKeptBy(t, err, id)
	}

	return id
}

func testWindowLeaveUnnamed(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	id := r.leaveInWindow(t, errHookCorrupt,
		func(ctx context.Context, _ *backup.RestoreService, _ backup.RestoreID) error {
			return r.st.LeaveMaintenance(ctx)
		})

	r.mustUnchecked(t, id)
	mustState(t, r.st, maintenance.StateMaintenance)
}

// testWindowLeaveChain leaves as the end of a change of the audit chain does,
// which entered maintenance mode before the restore.
func testWindowLeaveChain(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)

	enterByOperator(t, r.st)
	changeChainRecord(t, r.st, func(rec *audit.ChainRecord) { rec.EnteredMaintenance = true })

	id := r.leaveInWindow(t, errHookCorrupt,
		func(ctx context.Context, _ *backup.RestoreService, _ backup.RestoreID) error {
			return r.st.LeaveMaintenance(ctx)
		})

	r.mustUnchecked(t, id)
	mustState(t, r.st, maintenance.StateMaintenance)
}

func testWindowLeaveEarlier(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, earlier, _ := uncheckedRig(t, newStore)
	id := r.leaveInWindow(t, errHookCorrupt,
		func(ctx context.Context, s *backup.RestoreService, _ backup.RestoreID) error {
			return s.LeaveUnchecked(ctx, earlier, leaveEntry())
		})

	r.mustUnchecked(t, id)
	mustState(t, r.st, maintenance.StateMaintenance)
}

// testWindowLeaveRunning names the restore that runs: nobody can accept data
// whose checks did not end.
func testWindowLeaveRunning(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	id := r.leaveInWindow(t, errHookCorrupt,
		func(ctx context.Context, s *backup.RestoreService, id backup.RestoreID) error {
			if _, found, err := s.Unchecked(ctx); err != nil || found {
				return fmt.Errorf("unchecked restore during the checks = %t, want none: %w", found, err)
			}

			return s.LeaveUnchecked(ctx, id, leaveEntry())
		})

	r.mustUnchecked(t, id)
	mustState(t, r.st, maintenance.StateMaintenance)
}

func testWindowPasses(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	id := r.leaveInWindow(t, nil,
		func(ctx context.Context, _ *backup.RestoreService, _ backup.RestoreID) error {
			return r.st.LeaveMaintenance(ctx)
		})

	r.mustRestoredOnce(t, id)
	r.mustUnchecked(t, "")
	mustState(t, r.st, maintenance.StateNormal)
}

// lateEnd is the durable store of an instance that claims nothing. It calls end
// one time, after it listed the operations.
type lateEnd struct {
	*stepGate

	end  func()
	done *atomic.Bool
}

// Claim implements durable.Store.
func (lateEnd) Claim(context.Context, durable.ClaimRequest) (durable.Operation, error) {
	var none durable.Operation

	return none, durable.ErrNoWork
}

// List implements durable.Store.
func (l lateEnd) List(ctx context.Context, f durable.Filter) ([]durable.Operation, error) {
	ops, err := l.stepGate.List(ctx, f)
	if err != nil {
		return nil, fmt.Errorf("list the operations: %w", err)
	}

	if l.done.CompareAndSwap(false, true) {
		l.end()
	}

	return ops, nil
}

// testWindowLateEnd ends the operation of a restore after its swap, between the
// read of the operations and the end of the rows. The instance that read them
// did not see the end, so the row waits for its next round, with the fence and
// the audit entry.
func testWindowLateEnd(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	id, _ := r.stopAfter(t, commitSwap, 0, nil)
	before := r.failoverVersion(t)
	late := lateEnd{
		stepGate: newStepGate(t, r, "", gateNone), done: &atomic.Bool{},
		end: func() { failFinal(t, r.ops, mustClaimRestoreOp(t, r.ops, "instance-c")) },
	}
	s := r.service(t, workerService{
		owner: "instance-d", ops: late, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil,
	})

	for _, want := range []struct {
		state   backup.RestoreState
		entries int
	}{{state: backup.RestoreApplying, entries: 0}, {state: backup.RestoreFailed, entries: 1}} {
		if err := s.RunOnce(t.Context()); err != nil && !errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("run the instance: %v", err)
		}

		mustState(t, r.st, maintenance.StateMaintenance)

		if row := mustGetRestore(t, r.st, id); row.State != want.state || !row.DataUnchecked {
			t.Fatalf("restore %s = %+v, want %s with the mark of unchecked data", id, row, want.state)
		}

		if n := r.restoreEntries(t, "restore "+id.String()+" of backup "); n != want.entries {
			t.Fatalf("audit entries of the %s restore = %d, want %d", want.state, n, want.entries)
		}
	}

	r.mustUnchecked(t, id)
	if got := r.failoverVersion(t); got != before+1 {
		t.Fatalf("failover version = %d, want %d", got, before+1)
	}
}

// testWindowStalePass passes the checks of a swapped restore with a claim that
// another instance replaced, and then with the claim that counts.
func testWindowStalePass(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	id, _ := r.stopAfter(t, commitSwap, 0, nil)
	held := mustClaimRestoreOp(t, r.ops, "instance-c")
	fence := held.Claim.Step(backup.RestoreStepAfterApply)
	stale := fence
	stale.Token--

	entries := []audit.Entry{ServerChange(now(), "restore "+id.String())}

	for name, err := range map[string]error{
		"pass":           r.st.PassRestoreChecks(t.Context(), stale, id, entries),
		"unaudited pass": r.st.PassRestoreChecksUnaudited(t.Context(), stale, id, nil),
	} {
		if !errors.Is(err, durable.ErrClaimLost) {
			t.Errorf("%s with a stale claim: %v, want ErrClaimLost", name, err)
		}
	}

	if row := mustGetRestore(t, r.st, id); !row.DataUnchecked {
		t.Fatalf("restore %s after the stale passes = %+v, want the mark of unchecked data", id, row)
	}

	// A restore whose data did not pass its checks cannot end succeeded.
	_, err := r.st.FinishRestore(t.Context(), held.Claim.Step(backup.RestoreStepFinish), backup.RestoreEnd{
		ID:               id,
		State:            backup.RestoreSucceeded,
		Error:            "",
		EndedAt:          now(),
		DevReport:        nil,
		LeaveMaintenance: true,
		Audit:            nil,
		LiveUnchanged:    false,
	})
	if !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("end the restore succeeded before the checks: %v, want ErrCorrupt", err)
	}

	mustState(t, r.st, maintenance.StateMaintenance)

	result := []byte(`{"auditFailed":true}`)
	if err := r.st.PassRestoreChecksUnaudited(t.Context(), fence, id, result); err != nil {
		t.Fatalf("pass the checks: %v", err)
	}

	if row := mustGetRestore(t, r.st, id); row.DataUnchecked {
		t.Fatalf("restore %s after the pass = %+v, want no mark", id, row)
	}

	op := r.opOf(t, id)
	if rec, ok := op.Step(backup.RestoreStepAfterApply); !ok || !bytes.Equal(rec.Result, result) {
		t.Fatalf("after-apply record = %q, %t, want %q", rec.Result, ok, result)
	}

	if err := r.st.PassRestoreChecks(t.Context(), fence, id, entries); !errors.Is(err, durable.ErrStepDone) {
		t.Fatalf("second pass: %v, want ErrStepDone", err)
	}

	if n := r.restoreEntries(t, "restore "+id.String()); n != 0 {
		t.Fatalf("audit entries of the refused passes = %d, want 0", n)
	}
}
