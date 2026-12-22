package storetest

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// restoreUncheckedCases are the cases of a restore whose live data did not
// pass its checks: the installation stays in maintenance mode until another
// restore passes them, or an operator leaves the mode.
func restoreUncheckedCases() []restoreCase {
	return []restoreCase{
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
		{name: "a refused leave of an unchecked restore changes nothing", test: testLeaveUncheckedRefused},
	}
}

// uncheckedRig returns a rig with a restore whose check of the live data
// failed, and an instance whose check passes.
func uncheckedRig(
	t *testing.T, newStore RestoreFactory, operator bool,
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

	if operator {
		enterByOperator(t, r.st)
	}

	id := r.start(t, a, false, false)
	r.driveToEnd(t, a, id)
	r.mustFailedAfterSwap(t, id, backup.ErrCorrupt.Error(), backup.RestoreDataUnchecked)
	r.mustUnchecked(t, id)

	return r, id, b
}

// mustUnchecked fails the test unless id is the restore with unchecked live
// data. An empty id means that there is none.
func (r *workerRig) mustUnchecked(t *testing.T, id backup.RestoreID) {
	t.Helper()

	got, found, err := r.st.UncheckedRestore(t.Context())
	if err != nil || got.ID != id || found != (id != "") {
		t.Fatalf("unchecked restore = %+v, %t, %v, want %q", got, found, err, id)
	}
}

func testRestoreAfterUnchecked(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, _, b := uncheckedRig(t, newStore, false)

	next := r.start(t, b, false, false)
	r.driveToEnd(t, b, next)
	r.mustRestoredOnce(t, next)
	r.mustUnchecked(t, "")
	mustState(t, r.st, maintenance.StateNormal)
}

func testFailedRestoreAfterUnchecked(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, id, b := uncheckedRig(t, newStore, false)

	next := r.start(t, b, false, false)
	if err := b.Cancel(t.Context(), next); err != nil {
		t.Fatalf("cancel restore %s: %v", next, err)
	}

	if row := r.driveToEnd(t, b, next); row.State != backup.RestoreFailed || row.DataUnchecked {
		t.Fatalf("restore %s = %+v, want failed with no mark of its own", next, row)
	}

	r.mustUnchecked(t, id)
	mustState(t, r.st, maintenance.StateMaintenance)
}

func testRestoreAfterUncheckedOperator(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, _, b := uncheckedRig(t, newStore, true)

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

	r, id, b := uncheckedRig(t, newStore, false)

	restore, found, err := b.Unchecked(t.Context())
	if err != nil || !found {
		t.Fatalf("unchecked restore = %t, %v, want restore %s", found, err, id)
	}

	if err := b.LeaveUnchecked(t.Context(), restore, leaveEntry()); err != nil {
		t.Fatalf("leave: %v", err)
	}

	mustState(t, r.st, maintenance.StateNormal)
	r.mustUnchecked(t, "")

	want := "leave maintenance mode; restore " + id.String() + " failed: " + backup.ErrCorrupt.Error()
	if n := r.restoreEntries(t, want); n != 1 {
		t.Fatalf("audit entries that start with %q = %d, want 1", want, n)
	}
}

func testLeaveUncheckedHeld(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, id, _ := uncheckedRig(t, newStore, false)
	held := r.service(t, workerService{
		owner: "instance-c", ops: nil, live: nil, maint: StateMaintenance{State: r.st, Hold: true}, blobs: nil,
		lockWait: 0, afterApply: nil,
	})

	err := held.LeaveUnchecked(t.Context(), backup.UncheckedRestore{ID: id, Error: "x"}, leaveEntry())
	if !errors.Is(err, maintenance.ErrHeld) {
		t.Fatalf("leave with the hold = %v, want ErrHeld", err)
	}

	r.mustUnchecked(t, id)
	mustState(t, r.st, maintenance.StateMaintenance)
}

func testLeaveUncheckedRefused(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r, id, _ := uncheckedRig(t, newStore, false)
	entry := leaveEntry()

	err := r.st.LeaveUncheckedRestore(t.Context(), backup.MintRestoreID(), entry)
	if !errors.Is(err, backup.ErrRestoreNotFound) {
		t.Fatalf("leave of another restore = %v, want ErrRestoreNotFound", err)
	}

	invalid := entry
	invalid.Namespace = "acme"

	if err := r.st.LeaveUncheckedRestore(t.Context(), id, invalid); !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("leave with an entry of a namespace = %v, want ErrInvalidEntry", err)
	}

	mustState(t, r.st, maintenance.StateMaintenance)

	if err := r.st.SetState(t.Context(), maintenance.StateNormal); err != nil {
		t.Fatalf("set the state: %v", err)
	}

	if err := r.st.LeaveUncheckedRestore(t.Context(), id, entry); !errors.Is(err, maintenance.ErrStateChanged) {
		t.Fatalf("leave in normal operation = %v, want ErrStateChanged", err)
	}

	r.mustUnchecked(t, id)

	if n := r.restoreEntries(t, entry.Object); n != 0 {
		t.Fatalf("audit entries of the refused leaves = %d, want 0", n)
	}
}
