package jobtest

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func testInventoryFence(t *testing.T, h Harness, s inventory.Reader) {
	t.Helper()

	f := setUp(t, h)
	a := liveRunning(t, h, s, f)
	before := jobOf(t, h, a.Claim.Job)
	claimBefore := opState(t, h, a.Claim).Claim
	running := inventory.StateSince{State: inventory.StateRunning, Since: before.StateChangedAt}
	checkJobStates(t, s, f, running)

	current := bumpInventoryFence(t, h, a.Claim.Fence)
	checkJobStates(t, s, f, running)
	checkRunningFilter(t, s, f, 1)

	count := auditCount(t, h, f)
	success := job.Outcome{Succeeded: true, Message: "", ResourcesLeft: nil}
	if err := h.Claimer.Finish(t.Context(), a.Claim, success); !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("Finish with the old fence = %v, want namespace.ErrFenced", err)
	}

	if got := auditCount(t, h, f); got != count {
		t.Fatalf("audit count after refused Finish = %d, want %d", got, count)
	}

	checkRunning(t, h, "refused Finish", &a, before.Version)
	after := opState(t, h, a.Claim).Claim
	if after.Owner != claimBefore.Owner || !after.ExpiresAt.Equal(claimBefore.ExpiresAt) {
		t.Fatal("the claim owner or expiry changed after the fence change and refused Finish")
	}

	checkJobStates(t, s, f, running)
	checkRunningFilter(t, s, f, 1)

	// Change only the fence to isolate the cause of the refusal.
	a.Claim.Fence = current
	endSteps(t, h, &a)

	if err := h.Claimer.Finish(t.Context(), a.Claim, success); err != nil {
		t.Fatalf("Finish with the current fence = %v", err)
	}

	assertState(t, h, a.Claim.Job, job.StateSucceeded)
	if op := opState(t, h, a.Claim); op.State != durable.StateSucceeded {
		t.Fatalf("operation after Finish = %s, want succeeded", op.State)
	}

	checkJobStates(t, s, f)
	checkRunningFilter(t, s, f, 0)

	// A later fence change must keep the completed job out of the running filter.
	bumpInventoryFence(t, h, current)
	checkJobStates(t, s, f)
	checkRunningFilter(t, s, f, 0)
}

func bumpInventoryFence(t *testing.T, h Harness, old namespace.Fence) namespace.Fence {
	t.Helper()

	next, err := h.Domain.BumpFence(t.Context(), old)
	if err != nil || next.Namespace != old.Namespace || next.FailoverVersion <= old.FailoverVersion {
		t.Fatalf("BumpFence(%v) = %v, %v, want a later version of the same namespace", old, next, err)
	}

	return next
}

func testInventoryApprovalFence(t *testing.T, h Harness, s inventory.Reader) {
	t.Helper()

	f := setUp(t, h)
	j := awaitingApproval(t, h, f)
	apply(t, h, f, verdict(&j, "cy", job.VerdictApprove, job.EventApprovalRecorded))
	before := jobOf(t, h, j.ID)
	checkApprovals(t, "first approval", &before, approvalsWant{
		state: job.StateAwaitingApproval, count: 1, status: job.GateWaiting,
	})
	waiting := inventory.StateSince{State: inventory.StateAwaitingApproval, Since: j.StateChangedAt}
	checkApprovalInventory(t, s, f, waiting)

	final := verdict(&before, "di", job.VerdictApprove, job.EventApproved)
	current := bumpInventoryFence(t, h, f.fence)
	count := auditCount(t, h, f)
	entries := []audit.Entry{entry(f.unit, job.ActionJobRead)}
	got, err := h.Jobs.Apply(t.Context(), final, f.fence, entries)
	if !errors.Is(err, namespace.ErrFenced) || !reflect.ValueOf(got).IsZero() {
		t.Fatalf("old fence returned job %q, %v, want an empty job and namespace.ErrFenced", got.ID, err)
	}

	if !reflect.DeepEqual(before, jobOf(t, h, j.ID)) {
		t.Fatal("the refused final approval changed the stored job")
	}

	if after := auditCount(t, h, f); after != count {
		t.Fatalf("audit count after refused final approval = %d, want %d", after, count)
	}

	checkApprovalInventory(t, s, f, waiting)

	f.fence = current
	apply(t, h, f, final)
	approved := jobOf(t, h, j.ID)
	checkApprovals(t, "final approval", &approved, approvalsWant{
		state: job.StateQueued, count: needApprovals, status: job.GateOpen,
	})

	if approved.Version != before.Version+1 {
		t.Fatalf("version after final approval = %d, want %d", approved.Version, before.Version+1)
	}

	if a := approved.Phases[1].Approvals; a[0].Subject != "cy" || a[1].Subject != "di" {
		t.Fatal("want one approval each from cy and di, in order")
	}

	checkApprovalInventory(t, s, f, inventory.StateSince{State: inventory.StateQueued, Since: approved.StateChangedAt})
}

func checkApprovalInventory(t *testing.T, s inventory.Reader, f fixture, want inventory.StateSince) {
	t.Helper()

	checkJobStates(t, s, f, want)

	for _, state := range []inventory.State{inventory.StateAwaitingApproval, inventory.StateQueued} {
		rows, err := s.QueryUnits(t.Context(), inventory.UnitQuery{
			Namespace: f.fence.Namespace, After: "", Limit: 1, Labels: nil,
			Units: nil, RestrictUnits: false, States: []inventory.State{state}, RestrictStates: true,
		})
		if err != nil {
			t.Fatalf("QueryUnits(%s) = %v", state, err)
		}

		if state != want.State {
			if len(rows) != 0 {
				t.Fatalf("%s filter returned %d units, want none", state, len(rows))
			}

			continue
		}

		if len(rows) != 1 || rows[0].UnitID != f.unit.UnitID() || !slices.Contains(rows[0].StatesOf(), want) {
			t.Fatalf("%s filter returned %v, want unit %s with %v", state, rows, f.unit.UnitID(), want)
		}
	}
}
