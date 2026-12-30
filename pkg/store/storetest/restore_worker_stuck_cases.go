package storetest

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/store/storefault"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// restoreStuckCases are the worker cases of a restore whose step did not end
// while its process lived.
func restoreStuckCases() []restoreCase {
	return []restoreCase{
		{
			name: "a step that does not end after the swap ends the restore with data not checked",
			test: func(t *testing.T, newStore RestoreFactory) {
				t.Helper()

				testStuckRestore(t, newStore, stuckRestore{
					after: backup.RestoreStepSwap, step: backup.RestoreStepAfterApply, code: backup.CodeDataNotChecked,
					text: backup.ErrRestoreDataNotChecked.Error(),
				})
			},
		},
		{
			name: "a step that does not end after the check ends the restore with the data live",
			test: func(t *testing.T, newStore RestoreFactory) {
				t.Helper()

				testStuckRestore(t, newStore, stuckRestore{
					after: backup.RestoreStepAfterApply, step: backup.RestoreStepLeaveMaintenance,
					code: backup.CodeDataLive, text: backup.ErrRestoredDataLive.Error(),
				})
			},
		},
		{
			name: "a step that does not end before the swap ends the restore failed",
			test: func(t *testing.T, newStore RestoreFactory) {
				t.Helper()

				testStuckRestore(t, newStore, stuckRestore{
					after: "",
					step:  backup.RestoreStepStage,
					code:  backup.CodeStuckStep,
					text:  durable.ErrStuckStep.Error(),
				})
			},
		},
	}
}

// stuckRestore is a restore whose step does not end once the step after is
// recorded, or from the start when after is empty.
type stuckRestore struct {
	after, step string
	code        backup.RestoreErrorCode
	text        string
}

// lateLeave gives the first leave of maintenance mode back as a database gap.
type lateLeave struct {
	StateMaintenance

	met *atomic.Bool
}

// LeaveWith implements backup.RestoreMaintenance.
func (m lateLeave) LeaveWith(ctx context.Context, w maintenance.StateWriter) error {
	if m.met.CompareAndSwap(false, true) {
		return fmt.Errorf("leave maintenance mode: %w", namespace.ErrUnreachable)
	}

	return m.StateMaintenance.LeaveWith(ctx, w)
}

func testStuckRestore(t *testing.T, newStore RestoreFactory, want stuckRestore) {
	t.Helper()

	r := newWorkerRig(t, newStore)

	canceler, ok := r.ops.(durable.StepCanceler)
	if !ok {
		t.Fatalf("store %T does not implement durable.StepCanceler", r.ops)
	}

	// The first run of the hook gives the attempt back, and so does the first
	// leave of maintenance mode. A second run would let the restore succeed.
	var ran, left atomic.Bool

	a := r.service(t, workerService{
		owner: "instance-a", live: nil, blobs: nil, lockWait: 0,
		maint: lateLeave{StateMaintenance: StateMaintenance{State: r.st, Hold: false}, met: &left},
		ops: storefault.StuckStore{Store: r.ops, Canceler: canceler, Stuck: func(op durable.Operation) bool {
			_, done := op.Step(want.after)

			return done || want.after == ""
		}},
		afterApply: func(context.Context) error {
			if ran.CompareAndSwap(false, true) {
				return fmt.Errorf("run the hook: %w", namespace.ErrUnreachable)
			}

			return nil
		},
	})

	id := r.start(t, a, false, false)
	row, op := r.driveToEnd(t, a, id), r.opOf(t, id)

	if row.State != backup.RestoreFailed || op.State != durable.StateFailed || row.DevReport == nil ||
		row.DevReport.ErrorCode != want.code || !strings.HasPrefix(row.Error, want.text) ||
		!strings.Contains(row.Error, want.step) {
		t.Fatalf("restore = %+v and its operation = %+v, want both failed with %q and step %q", row, op, want.code,
			want.step)
	}

	if swapped := !r.hasLater(t); swapped != (want.after != "") {
		t.Fatalf("live data swapped = %v", swapped)
	}

	r.checkStuckEntry(t, op.ID, want.step)
	r.checkStuckEnd(t, row)
	if want.after == backup.RestoreStepSwap {
		r.mustUnchecked(t, id)
		mustState(t, r.st, maintenance.StateMaintenance)
	} else {
		mustState(t, r.st, maintenance.StateNormal)
	}
}

// checkStuckEnd fails unless the audit log holds one entry of the failed end of
// the restore of row, and its reason is the error text of row. A restore whose
// after-apply step ran has one more entry, from that step.
func (r *workerRig) checkStuckEnd(t *testing.T, row backup.RestoreRecord) {
	t.Helper()

	listing, err := r.st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit log: %v", err)
	}

	found := 0

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if !strings.HasPrefix(e.Object, "restore "+row.ID.String()+" of backup ") || e.Outcome == audit.OutcomeSuccess {
			continue
		}

		found++

		if e.Outcome != audit.OutcomeFailure || e.Reason != row.Error {
			t.Errorf("entry of the end = %+v, want a failure with the reason %q", *e, row.Error)
		}
	}

	if found != 1 {
		t.Errorf("entries of the failed end of restore %s = %d, want 1", row.ID, found)
	}
}

// checkStuckEntry fails unless the audit log holds one entry of the end of
// operation id, which names step and the count.
func (r *workerRig) checkStuckEntry(t *testing.T, id durable.ID, step string) {
	t.Helper()

	listing, err := r.st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit log: %v", err)
	}

	want := durable.StuckStepError{Step: step, Expiries: durable.StuckStepLimit}.Error()
	found := 0

	for i := range listing.Entries {
		e := &listing.Entries[i]
		if e.Object != "operation "+string(id) {
			continue
		}

		found++

		if e.Outcome != audit.OutcomeFailure || e.Reason != want || len(e.Changes) == 0 {
			t.Errorf("entry of operation %s = %+v, want a failure with the reason %q", id, *e, want)
		}
	}

	if found != 1 {
		t.Errorf("entries of operation %s = %d, want 1", id, found)
	}
}
