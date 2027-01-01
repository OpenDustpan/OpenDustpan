package storetest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// restoreUncheckedCases are the cases of a restore whose live data did not
// pass its checks: the installation stays in maintenance mode until another
// restore passes them, or an operator leaves the mode.
func restoreUncheckedCases() []restoreCase {
	return []restoreCase{
		{
			name: "a replacement restore keeps an operator entry after the unchecked restore",
			test: testJoinAfterUnchecked,
		},
		{
			name: "a replacement restore keeps an operator entry before confirmation",
			test: testJoinBeforeConfirm,
		},
		{
			name: "a restore with checked data ends the maintenance mode of an earlier unchecked restore",
			test: testRestoreAfterUnchecked,
		},
		{
			name: "a restore that ends before its swap keeps the maintenance mode of an earlier unchecked restore",
			test: testFailedRestoreAfterUnchecked,
		},
		{
			name: "a restore with checked data keeps the maintenance mode that an operator entered before",
			test: testRestoreAfterUncheckedOperator,
		},
		{
			name: "an operator leaves the maintenance mode of an unchecked restore with an audit entry",
			test: testLeaveUnchecked,
		},
		{name: "the hold of the server refuses the leave of an unchecked restore", test: testLeaveUncheckedHeld},
		{
			name: "a chain change that starts to wait refuses the leave of an unchecked restore",
			test: testLeaveUncheckedChainWait,
		},
		{name: "a refused leave of an unchecked restore changes nothing", test: testLeaveUncheckedRefused},
		{name: "a leave that names no restore does not end the mode of an unchecked restore", test: testLeaveUnnamed},
		{
			name: "a leave that names a restore needs one that keeps the mode",
			test: testLeaveWithNoUnchecked,
		},
		{
			name: "a leave does not accept the restore that kept the mode before another restore ended",
			test: testLeaveAfterAnotherEnd,
		},
	}
}

// uncheckedRig returns a rig with a restore whose check of the live data
// failed, and an instance whose check passes.
func uncheckedRig(t *testing.T, newStore RestoreFactory) (*workerRig, backup.RestoreID, *backup.RestoreService) {
	t.Helper()

	return uncheckedRigAfter(t, newStore, func(*workerRig) {})
}

// uncheckedRigAfter is uncheckedRig, and calls before ahead of the start of the restore.
func uncheckedRigAfter(
	t *testing.T, newStore RestoreFactory, before func(r *workerRig),
) (*workerRig, backup.RestoreID, *backup.RestoreService) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	a := r.service(t, workerService{
		owner: "instance-a", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0,
		afterApply: func(context.Context) error { return errHookCorrupt },
	})
	b := r.service(t, workerService{
		owner: "instance-b", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil,
	})

	before(r)

	id := r.start(t, a, false, false)
	r.driveToEnd(t, a, id)
	r.mustFailedAfterSwap(t, id, backup.ErrCorrupt, maintenance.StateMaintenance)
	r.mustUnchecked(t, id)

	return r, id, b
}

// mustUnchecked fails the test unless id is the restore with unchecked live
// data. An empty id means that there is none.
func (r *workerRig) mustUnchecked(t *testing.T, id backup.RestoreID) {
	t.Helper()

	got, found, err := r.st.UncheckedRestore(t.Context())
	if err != nil || got != id || found != (id != "") {
		t.Fatalf("unchecked restore = %q, %t, %v, want %q", got, found, err, id)
	}
}

func testRestoreAfterUnchecked(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, _, b := uncheckedRig(t, newStore)

	next := r.start(t, b, false, false)
	r.driveToEnd(t, b, next)
	r.mustRestoredOnce(t, next)
	r.mustUnchecked(t, "")
	mustState(t, r.st, maintenance.StateNormal)
}

func testJoinAfterUnchecked(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, _, b := uncheckedRig(t, newStore)
	joinByOperator(t, r.st)
	r.mustRestoreWithOperator(t, b)
}

// joiningMaintenance lets an operator enter between the restore's entry and its confirmation.
type joiningMaintenance struct {
	StateMaintenance
}

func (m joiningMaintenance) EnterWith(
	ctx context.Context,
	opts maintenance.EnterOptions,
) (maintenance.EnterResult, error) {
	result, err := m.StateMaintenance.EnterWith(ctx, opts)
	if err != nil {
		return result, err
	}

	return result, m.State.SetStateIf(ctx, maintenance.StateMaintenance, maintenance.StateMaintenance)
}

func testJoinBeforeConfirm(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, _, _ := uncheckedRig(t, newStore)
	b := r.service(t, workerService{
		owner: "instance-c", ops: nil, live: nil, blobs: nil, lockWait: 0, afterApply: nil,
		maint: joiningMaintenance{StateMaintenance: StateMaintenance{State: r.st, Hold: false}},
	})
	r.mustRestoreWithOperator(t, b)
}

func testFailedRestoreAfterUnchecked(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, id, good := uncheckedRig(t, newStore)

	// The later restore takes the maintenance mode over and then fails, so its
	// end must decide about the mode.
	b := r.service(t, workerService{
		owner: "instance-c", ops: nil, live: refusingSwap{RestoreLive: r.st}, maint: nil, blobs: nil, lockWait: 0,
		afterApply: nil,
	})
	next := r.start(t, b, false, false)

	if row := r.driveToEnd(t, b, next); row.State != backup.RestoreFailed || row.DataUnchecked {
		t.Fatalf("restore %s = %+v, want failed with no mark of its own", next, row)
	}

	r.mustUnchecked(t, id)
	mustState(t, r.st, maintenance.StateMaintenance)

	// The failed attempt joined the mode, but no operator did.
	last := r.start(t, good, false, false)
	r.driveToEnd(t, good, last)
	r.mustRestoredOnce(t, last)
	r.mustUnchecked(t, "")
	mustState(t, r.st, maintenance.StateNormal)
}

// refusingSwap is a live store whose swap finds a damaged staging area, so the
// restore fails after it entered maintenance mode and before it changed data.
type refusingSwap struct {
	backup.RestoreLive
}

// ApplyRestoreArea implements backup.RestoreStaging.
func (refusingSwap) ApplyRestoreArea(
	context.Context, durable.StepFence, backup.StagingArea, backup.SwapDecision,
) (backup.KeepAccessResult, error) {
	var none backup.KeepAccessResult

	return none, backup.ErrCorrupt
}

func testRestoreAfterUncheckedOperator(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, _, b := uncheckedRigAfter(t, newStore, func(r *workerRig) { enterByOperator(t, r.st) })

	r.mustRestoreWithOperator(t, b)
}

func (r *workerRig) mustRestoreWithOperator(t *testing.T, b *backup.RestoreService) {
	t.Helper()

	next := r.start(t, b, false, false)

	if row := r.driveToEnd(t, b, next); row.State != backup.RestoreSucceeded {
		t.Fatalf("restore %s = %q (%s), want succeeded", next, row.State, row.Error)
	}

	r.mustUnchecked(t, "")
	mustState(t, r.st, maintenance.StateMaintenance)
}

// leaveEntry returns the entry of the operator who leaves maintenance mode.
func leaveEntry() audit.Entry {
	entry := lifecycleEntry(audit.ServerScope, string(identity.ActionServerMaintenance))
	entry.Subject = "operator"

	return entry
}

func testLeaveUnchecked(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, id, b := uncheckedRig(t, newStore)

	restore, found, err := b.Unchecked(t.Context())
	if err != nil || !found {
		t.Fatalf("unchecked restore = %t, %v, want restore %s", found, err, id)
	}

	if err := b.LeaveUnchecked(t.Context(), restore, leaveEntry()); err != nil {
		t.Fatalf("leave: %v", err)
	}

	mustState(t, r.st, maintenance.StateNormal)
	r.mustUnchecked(t, "")

	want := "leave maintenance mode; restore " + id.String() + ": " + string(backup.CodeDataUnchecked)
	if n := r.restoreEntries(t, want); n != 1 {
		t.Fatalf("audit entries that start with %q = %d, want 1", want, n)
	}

	// The override acknowledges the risk and keeps the failed status and its
	// warning.
	if entry := lastServerEntry(t, r.st); !strings.Contains(entry.Reason, "acknowledged the risk") {
		t.Fatalf("leave audit reason = %q, want the acknowledged risk", entry.Reason)
	}

	row, getErr := r.st.GetRestore(t.Context(), id)

	if getErr != nil || row.State != backup.RestoreFailed ||
		!strings.Contains(row.Error, backup.UncheckedRestoreMessage) {
		t.Fatalf("restore after the override = %+v, %v, want failed with its warning", row, getErr)
	}
}

func testLeaveUncheckedHeld(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, id, _ := uncheckedRig(t, newStore)
	held := r.service(t, workerService{
		owner: "instance-c", ops: nil, live: nil, maint: StateMaintenance{State: r.st, Hold: true}, blobs: nil,
		lockWait: 0, afterApply: nil,
	})

	err := held.LeaveUnchecked(t.Context(), id, leaveEntry())
	if !errors.Is(err, maintenance.ErrHeld) {
		t.Fatalf("leave with the hold = %v, want ErrHeld", err)
	}

	r.mustUnchecked(t, id)
	mustState(t, r.st, maintenance.StateMaintenance)
}

// testLeaveUncheckedChainWait marks a waiting change of the audit chain, as
// another instance does after the service read the hold.
func testLeaveUncheckedChainWait(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, id, b := uncheckedRig(t, newStore)
	entry := leaveEntry()

	changeChainRecord(t, r.st, func(rec *audit.ChainRecord) { rec.Pending = true })

	if err := b.LeaveUnchecked(t.Context(), id, entry); !errors.Is(err, maintenance.ErrHeld) {
		t.Errorf("leave while a change waits: %v, want ErrHeld", err)
	}

	mustState(t, r.st, maintenance.StateMaintenance)
	r.mustUnchecked(t, id)

	if n := r.restoreEntries(t, "leave maintenance mode"); n != 0 {
		t.Errorf("audit entries of the refused leave = %d, want 0", n)
	}
}

func testLeaveUncheckedRefused(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, id, _ := uncheckedRig(t, newStore)
	entry := leaveEntry()

	err := r.st.LeaveUncheckedRestore(t.Context(), backup.MintRestoreID(), entry)
	mustKeptBy(t, err, id)

	invalid := entry
	invalid.Namespace = "acme"

	if err := r.st.LeaveUncheckedRestore(t.Context(), id, invalid); !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("leave with an entry of a namespace = %v, want ErrInvalidEntry", err)
	}

	mustState(t, r.st, maintenance.StateMaintenance)

	r.mustUnchecked(t, id)

	if n := r.restoreEntries(t, entry.Object); n != 0 {
		t.Fatalf("audit entries of the refused leaves = %d, want 0", n)
	}
}

// mustKeptBy fails the test unless err refuses a leave and names id as the
// restore that keeps maintenance mode.
func mustKeptBy(t *testing.T, err error, id backup.RestoreID) {
	t.Helper()

	unchecked, ok := errors.AsType[*maintenance.UncheckedRestoreError](err)
	if !ok || unchecked.Restore != id.String() || !errors.Is(err, maintenance.ErrRestoreUnchecked) {
		t.Fatalf("leave = %v, want ErrRestoreUnchecked with restore %s", err, id)
	}
}

func testLeaveUnnamed(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, id, _ := uncheckedRig(t, newStore)

	mustKeptBy(t, r.st.SetStateIf(t.Context(), maintenance.StateMaintenance, maintenance.StateNormal), id)
	mustKeptBy(t, r.st.LeaveMaintenance(t.Context()), id)
	mustState(t, r.st, maintenance.StateMaintenance)
	r.mustUnchecked(t, id)
}

func testLeaveWithNoUnchecked(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	b := r.service(t, workerService{
		owner: "instance-b", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil,
	})
	id, entry := backup.MintRestoreID(), leaveEntry()

	// In normal operation there is nothing to leave, as for a leave that names
	// no restore.
	if err := r.st.LeaveUncheckedRestore(t.Context(), id, entry); !errors.Is(err, maintenance.ErrStateChanged) {
		t.Fatalf("leave in normal operation = %v, want ErrStateChanged", err)
	}

	if err := b.LeaveUnchecked(t.Context(), id, entry); err != nil {
		t.Fatalf("leave of the service in normal operation = %v, want no error", err)
	}

	enterByOperator(t, r.st)

	if err := b.LeaveUnchecked(t.Context(), id, entry); !errors.Is(err, maintenance.ErrNoUncheckedRestore) {
		t.Fatalf("leave with no unchecked restore = %v, want ErrNoUncheckedRestore", err)
	}

	mustState(t, r.st, maintenance.StateMaintenance)

	if n := r.restoreEntries(t, "leave maintenance mode"); n != 0 {
		t.Fatalf("audit entries of leaves = %d, want 0", n)
	}
}

// testLeaveAfterAnotherEnd reads the restore that keeps the mode, ends another
// restore with unchecked data, and then leaves with the restore of the read.
func testLeaveAfterAnotherEnd(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, _, _ := uncheckedRig(t, newStore)
	failing := r.service(t, workerService{
		owner: "instance-c", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0,
		afterApply: func(context.Context) error { return errHookCorrupt },
	})

	read, found, err := failing.Unchecked(t.Context())
	if err != nil || !found {
		t.Fatalf("unchecked restore = %t, %v, want one", found, err)
	}

	next := r.start(t, failing, false, false)
	r.driveToEnd(t, failing, next)
	r.mustFailedAfterSwap(t, next, backup.ErrCorrupt, maintenance.StateMaintenance)

	mustKeptBy(t, failing.LeaveUnchecked(t.Context(), read, leaveEntry()), next)
	mustState(t, r.st, maintenance.StateMaintenance)
	r.mustUnchecked(t, next)
}
