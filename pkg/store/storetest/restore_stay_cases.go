package storetest

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// restoreStayCases returns the cases of the stay in maintenance mode of a
// restore: the swap runs only when the mode did not end since the restore
// recorded its stay, and the restore ends only its own stay.
func restoreStayCases() []restoreCase {
	stops := func(step string) restoreCase {
		return restoreCase{
			name: "maintenance mode that ended and started again before the step " + step + " stops the swap",
			test: func(t *testing.T, newStore RestoreFactory) {
				t.Helper()
				testStayEndedBefore(t, newStore, step, maintenance.StateNormal)
			},
		}
	}

	return []restoreCase{
		stops(backup.RestoreStepPreBackup),
		stops(backup.RestoreStepCopyBlobs),
		stops(backup.RestoreStepSwap),
		{
			name: "a restore in the maintenance mode of an operator does not swap after that mode ended",
			test: func(t *testing.T, newStore RestoreFactory) {
				t.Helper()
				testStayEndedBefore(t, newStore, backup.RestoreStepSwap, maintenance.StateMaintenance)
			},
		},
		{
			name: "a takeover does not swap after maintenance mode ended and started again",
			test: testStayEndedBeforeTakeover,
		},
		{
			name: "a takeover before the confirm records the maintenance mode of an operator",
			test: testStayEndedBeforeConfirm,
		},
		{name: "a restore keeps maintenance mode that an operator entered after the swap", test: testStayAfterSwap},
		{
			name: "a restore keeps maintenance mode that an operator entered too during the restore",
			test: testJoinDuringRestore,
		},
		{
			name: "a failed restore keeps maintenance mode that an operator entered too",
			test: testFinishKeepsJoinedMode,
		},
		{
			name: "a restore that ended with no end write keeps maintenance mode that an operator entered too",
			test: testFailEndedKeepsJoinedMode,
		},
		{name: "a swap keeps the live count of the entries of maintenance mode", test: testSwapKeepsEntries},
		{name: "the entry of a restore moves back only when it is the last one", test: testRestoreMoveBack},
	}
}

// gapNamespace is the namespace that a client creates while maintenance mode
// is off during a restore.
const gapNamespace = "gap"

// leaveWriteEnter leaves maintenance mode as an operator does, creates
// gapNamespace, and enters maintenance mode again.
func (r *workerRig) leaveWriteEnter(t *testing.T) {
	t.Helper()

	if err := r.st.LeaveMaintenance(t.Context()); err != nil {
		t.Fatalf("leave maintenance mode as an operator: %v", err)
	}

	ns := namespace.Namespace{
		CreatedAt: now(), ID: namespace.NewID(), Name: gapNamespace, PrimaryInstallation: "eu-west",
		FailoverVersion: 2, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := r.st.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace %q: %v", gapNamespace, err)
	}

	if _, err := r.st.EnterMaintenance(t.Context()); err != nil {
		t.Fatalf("enter maintenance mode as an operator: %v", err)
	}
}

// mustStopAtSwap proves that the restore id ended failed because maintenance
// mode ended, that the live data holds the write from that time, and that the
// maintenance mode of the operator stays.
func (r *workerRig) mustStopAtSwap(t *testing.T, row backup.RestoreRecord) {
	t.Helper()

	if _, err := r.st.GetNamespace(t.Context(), gapNamespace); err != nil {
		t.Errorf("namespace %s after the restore: %v, want the accepted write kept", gapNamespace, err)
	}

	if row.State != backup.RestoreFailed || !strings.Contains(row.Error, backup.ErrMaintenanceEnded.Error()) {
		t.Errorf("restore = %q (%s), want failed with %q", row.State, row.Error, backup.ErrMaintenanceEnded)
	}

	r.mustUnchanged(t)
	mustState(t, r.st, maintenance.StateMaintenance)
}

// testStayEndedBefore ends maintenance mode and starts it again while the
// holder waits before step. The restore finds the state found: maintenance is
// the mode that an operator entered before the restore.
func testStayEndedBefore(t *testing.T, newStore RestoreFactory, step string, found maintenance.State) {
	t.Helper()

	r := newWorkerRig(t, newStore)

	if found == maintenance.StateMaintenance {
		enterByOperator(t, r.st)
	}

	gate := newStepGate(t, r, step, gatePauseLive)
	a := r.service(t, workerService{
		owner: "instance-a", ops: gate, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil,
	})

	id := r.start(t, a, false, false)
	done := runAsync(t, a, gate)
	r.waitReached(t, gate, done)
	r.leaveWriteEnter(t)
	gate.open()
	<-done

	r.mustStopAtSwap(t, r.driveToEnd(t, a, id))
}

// testStayEndedBeforeTakeover stops the holder for good before the swap. The
// count that the restore recorded is on its row, so the new holder sees that
// maintenance mode ended while no holder ran.
func testStayEndedBeforeTakeover(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	gate := newStepGate(t, r, backup.RestoreStepCopyBlobs, gateCrash)
	a := r.service(t, workerService{
		owner: "instance-a", ops: gate, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil,
	})
	b := r.service(t, workerService{
		owner: "instance-b", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil,
	})

	id := r.start(t, a, false, false)
	done := runAsync(t, a, gate)
	<-done
	r.waitReached(t, gate, done)
	r.leaveWriteEnter(t)

	r.mustStopAtSwap(t, r.driveToEnd(t, b, id))
}

// testStayEndedBeforeConfirm stops the holder after its write of maintenance
// mode and before the confirm. The backup of the live data did not start, so
// the restore goes on in the maintenance mode of the operator, and keeps it.
func testStayEndedBeforeConfirm(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	c := newCrashRig(t, r, crashAfterEnterWrite, nil)
	r.leaveWriteEnter(t)

	if row := r.driveToEnd(t, c.b, c.id); row.State != backup.RestoreSucceeded {
		t.Fatalf("restore = %q (%s), want succeeded", row.State, row.Error)
	}

	enter, ok := r.opOf(t, c.id).Step(backup.RestoreStepEnterMaintenance)
	if !ok {
		t.Fatal("the restore recorded no enter step")
	}

	if got, err := backup.DecodeRestoreMaintenance(enter.Result); err != nil || got.Entered {
		t.Fatalf("enter result = %+v, %v, want not entered: the mode is of the operator", got, err)
	}

	mustState(t, r.st, maintenance.StateMaintenance)
}

func testStayAfterSwap(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	gate := newStepGate(t, r, backup.RestoreStepLeaveMaintenance, gatePauseLive)
	a := r.service(t, workerService{
		owner: "instance-a", ops: gate, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil,
	})

	id := r.start(t, a, false, false)
	done := runAsync(t, a, gate)
	r.waitReached(t, gate, done)
	r.leaveWriteEnter(t)
	gate.open()
	<-done

	if row := r.driveToEnd(t, a, id); row.State != backup.RestoreSucceeded {
		t.Fatalf("restore = %q (%s), want succeeded", row.State, row.Error)
	}

	mustState(t, r.st, maintenance.StateMaintenance)
}

// joinByOperator enters maintenance mode while it is on, as an operator does
// who gets the answer that it is on.
func joinByOperator(t *testing.T, s maintenance.Store) {
	t.Helper()

	if err := s.SetStateIf(t.Context(), maintenance.StateMaintenance, maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode that is on as an operator: %v", err)
	}
}

// StartEnteredRestore starts a restore operation on s, claims it, and enters
// maintenance mode for it.
func StartEnteredRestore(t *testing.T, s RestoreStore) (backup.RestoreID, durable.Operation) {
	t.Helper()

	ops := restorePortsOf(t, s).ops
	id := mustStartRestoreOp(t, ops)
	held := mustClaimRestoreOp(t, s.DurableOperationsPort(), "instance-a")

	enterByRestore(t, ops, held, id)

	return id, held
}

func testJoinDuringRestore(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	gate := newStepGate(t, r, backup.RestoreStepSwap, gatePauseLive)
	a := r.service(t, workerService{
		owner: "instance-a", ops: gate, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil,
	})

	id := r.start(t, a, false, false)
	done := runAsync(t, a, gate)
	r.waitReached(t, gate, done)
	joinByOperator(t, r.st)
	gate.open()
	<-done

	if row := r.driveToEnd(t, a, id); row.State != backup.RestoreSucceeded {
		t.Fatalf("restore = %q (%s), want succeeded", row.State, row.Error)
	}

	mustState(t, r.st, maintenance.StateMaintenance)
}

// testFinishKeepsJoinedMode fails a restore after the store refused to move
// its entry back, as an enter does that found raced work.
func testFinishKeepsJoinedMode(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ops := restorePortsOf(t, s).ops
	id, held := StartEnteredRestore(t, s)

	joinByOperator(t, s)

	enter := held.Claim.Step(backup.RestoreStepEnterMaintenance)

	err := ops.SetRestoreMaintenance(t.Context(), enter, id, maintenance.StateMaintenance, maintenance.StateNormal)
	if !errors.Is(err, maintenance.ErrStateChanged) {
		t.Fatalf("move back after the entry of an operator: %v, want ErrStateChanged", err)
	}

	_, err = ops.FinishRestore(t.Context(), held.Claim.Step(backup.RestoreStepFinish), backup.RestoreEnd{
		ID: id, State: backup.RestoreFailed, Error: "stopped", EndedAt: now(), DevReport: nil, LeaveMaintenance: true,
		Audit: nil, LiveUnchanged: false,
	})
	if err != nil {
		t.Fatalf("finish: %v", err)
	}

	mustState(t, s, maintenance.StateMaintenance)
}

func testFailEndedKeepsJoinedMode(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	id, held := StartEnteredRestore(t, s)

	joinByOperator(t, s)
	cancelAndRelease(t, s.DurableOperationsPort(), held)

	failed, err := restorePortsOf(t, s).ops.FailEndedRestores(t.Context(), now(), true, []backup.RestoreID{id})
	if err != nil || len(failed) != 1 {
		t.Fatalf("fail ended restores = %+v, %v, want one", failed, err)
	}

	mustState(t, s, maintenance.StateMaintenance)
}

// testSwapKeepsEntries proves that the number of an entry never comes back
// after a restore: the backup of the rig holds an earlier count.
func testSwapKeepsEntries(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)

	before, err := r.st.EnterMaintenance(t.Context())
	if err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	if err = r.st.MoveBack(t.Context(), before); err != nil {
		t.Fatalf("move back: %v", err)
	}

	a := r.service(t, workerService{
		owner: "instance-a", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil,
	})
	id := r.start(t, a, false, false)
	r.driveToEnd(t, a, id)
	r.mustRestoredOnce(t, id)

	// The restore itself is one entry.
	after, err := r.st.EnterMaintenance(t.Context())
	if err != nil || after != before+2 {
		t.Fatalf("entry after the restore = %d, %v, want %d", after, err, before+2)
	}
}

func testRestoreMoveBack(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ops := restorePortsOf(t, s).ops
	id := mustStartRestoreOp(t, ops)
	held := mustClaimRestoreOp(t, s.DurableOperationsPort(), "instance-a")
	enter := held.Claim.Step(backup.RestoreStepEnterMaintenance)

	enterByRestore(t, ops, held, id)

	joinByOperator(t, s)

	err := ops.SetRestoreMaintenance(t.Context(), enter, id, maintenance.StateMaintenance, maintenance.StateNormal)
	if !errors.Is(err, maintenance.ErrStateChanged) {
		t.Fatalf("move back after the entry of an operator: %v, want ErrStateChanged", err)
	}

	mustState(t, s, maintenance.StateMaintenance)

	// The mode ends and an operator enters again: the leave of the restore
	// must not end that mode.
	if err = s.LeaveMaintenance(t.Context()); err != nil {
		t.Fatalf("leave as an operator: %v", err)
	}

	enterByOperator(t, s)

	err = ops.LeaveRestoreMaintenance(t.Context(), held.Claim.Step(backup.RestoreStepLeaveMaintenance), id)
	if !errors.Is(err, maintenance.ErrStateChanged) {
		t.Fatalf("leave of a mode that an operator entered: %v, want ErrStateChanged", err)
	}

	if entered, enteredErr := ops.RestoreMaintenanceEntered(t.Context(), id); enteredErr != nil || !entered {
		t.Fatalf("maintenance flag = %t, %v, want true", entered, enteredErr)
	}

	if holds, holdsErr := ops.HoldsRestoreMaintenance(t.Context(), id); holdsErr != nil || holds {
		t.Fatalf("restore holds the mode of an operator = %t, %v, want false", holds, holdsErr)
	}

	mustState(t, s, maintenance.StateMaintenance)

	// The end of the restore keeps the mode of the operator too.
	_, err = ops.FinishRestore(t.Context(), held.Claim.Step(backup.RestoreStepFinish), backup.RestoreEnd{
		ID: id, State: backup.RestoreFailed, Error: "stopped", EndedAt: now(), DevReport: nil, LeaveMaintenance: true,
		Audit: nil, LiveUnchanged: false,
	})
	if err != nil {
		t.Fatalf("finish: %v", err)
	}

	mustState(t, s, maintenance.StateMaintenance)
}
