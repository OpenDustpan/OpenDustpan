package jobtest

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
)

// RunInventoryRestore checks the same backup on a fresh store and on the
// source. The save function returns a function that restores the backup on both stores.
func RunInventoryRestore(t *testing.T, h Harness, dst inventory.Reader, jobs job.Store, save func() func()) {
	t.Helper()

	src, ok := h.Namespaces.(inventory.Reader)
	if !ok {
		t.Fatal("the source store has no inventory reader")
	}

	f := setUp(t, h)
	a := liveRunning(t, h, src, f)
	waiting := awaitingApproval(t, h, f)
	queued := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	other := otherRestoreUnit(t, h, f)
	waits := []inventory.StateSince{
		{State: inventory.StateAwaitingApproval, Since: waiting.StateChangedAt},
		{State: inventory.StateQueued, Since: queued.StateChangedAt},
	}
	running := inventory.StateSince{State: inventory.StateRunning, Since: jobOf(t, h, a.Job.ID).StateChangedAt}
	active := []inventory.StateSince{waits[0], running, waits[1]}
	checkJobStates(t, src, f, active...)
	restore := save()

	// The restore ends the apply that waits for approval, so its state leaves
	// the inventory. The refresh jobs stay.
	kept, waits := []inventory.StateSince{running, waits[1]}, waits[1:]

	// The backup must replace both changes, even when the claim stays live.
	apply(t, h, f, change(&queued, job.EventCancel))
	stale := create(t, h, other, newJob(other.unit, job.OperationRefresh, ""), nil)
	checkJobStates(t, src, other, inventory.StateSince{State: inventory.StateQueued, Since: stale.StateChangedAt})
	restore()
	checkJobStates(t, src, f, kept...)
	assertState(t, h, waiting.ID, job.StateCanceled)
	checkRunningFilter(t, src, f, 1)
	got, err := jobs.Get(t.Context(), a.Job.ID)
	if err != nil || got.State != job.StateRunning {
		t.Fatalf("restored job state = %s, %v, want running", got.State, err)
	}
	checkJobStates(t, dst, f, waits...)
	checkRunningFilter(t, dst, f, 0)
	for _, reader := range []inventory.Reader{src, dst} {
		checkJobStates(t, reader, other)
		checkForeignFilters(t, reader, other)
	}

	// Change one part of the live claim on the source store after the backup.
	// The restore must not make the job show running again.
	c := a.Claim.Claim
	for _, tc := range []struct {
		name, owner string
		expiry      time.Time
	}{
		{"expired", c.Owner, time.Unix(1, 0)},
		{"no owner", "", c.ExpiresAt},
	} {
		if err := h.Domain.SetOperationClaim(t.Context(), c.Operation, "running", tc.owner, tc.expiry); err != nil {
			t.Fatalf("SetOperationClaim (%s) = %v", tc.name, err)
		}
		restore()
		assertState(t, h, a.Job.ID, job.StateRunning)
		checkJobStates(t, src, f, waits...)
		checkRunningFilter(t, src, f, 0)
	}
}

func otherRestoreUnit(t *testing.T, h Harness, f fixture) fixture {
	t.Helper()

	fence, err := h.Domain.CreateNamespace(t.Context(), "other")
	if err != nil {
		t.Fatalf("CreateNamespace = %v", err)
	}
	unit, err := h.Domain.CreateUnit(t.Context(), fence, f.unit.Tool(), f.unit.UnitName())
	if err != nil {
		t.Fatalf("CreateUnit = %v", err)
	}
	return fixture{fence: fence, unit: unit}
}
