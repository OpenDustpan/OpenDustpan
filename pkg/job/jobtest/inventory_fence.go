package jobtest

import (
	"errors"
	"testing"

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
	success := job.Outcome{Succeeded: true, Message: ""}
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
