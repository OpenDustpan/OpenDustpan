package runnerapi_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestApplyDeniedWithRefusedClaim proves that an apply of a runner job whose
// claim was refused is denied with the blocking claim and the shared address.
// The session exchange and every apply-phase write call ApplyClaim, so the
// runner gets the refusal before it accepts any state.
func TestApplyDeniedWithRefusedClaim(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})
	first := w.registerClaim(t, "job-1", "aws_instance.a")

	w.refuseOverlap(t, "job-2", "aws_instance.a")

	err := w.registry.ApplyClaim(t.Context(), workspace.ID(w.wsID), "job-2")
	if !errors.Is(err, workspace.ErrClaimOverlap) {
		t.Fatalf("apply of the refused claim = %v, want ErrClaimOverlap", err)
	}

	overlap, _ := errors.AsType[*workspace.OverlapError](err)
	if overlap == nil || overlap.Blocker != first.ID || overlap.Address != "aws_instance.a" {
		t.Fatalf("apply refusal = %v, want blocker %s at aws_instance.a", err, first.ID)
	}
}

// TestStaleRunnerDeniedAfterLeaseLoss proves that the apply of a runner
// whose claim ended is denied, so it accepts no state. A job claim ends with
// its job, and a wrapper claim ends with its lease; the rule is the same.
func TestStaleRunnerDeniedAfterLeaseLoss(t *testing.T) {
	t.Parallel()

	w := newClaimWorld(t, allowAllAuthorizer{})
	w.registerClaim(t, "job-1", "aws_instance.a")

	if err := w.registry.ApplyClaim(t.Context(), workspace.ID(w.wsID), "job-1"); err != nil {
		t.Fatalf("apply with the accepted claim = %v, want nil", err)
	}

	now := time.UnixMilli(w.clock.Load()).UTC()

	if _, err := w.registry.ReleaseByJob(t.Context(), w.env.fence, "job-1", now); err != nil {
		t.Fatalf("release: %v", err)
	}

	err := w.registry.ApplyClaim(t.Context(), workspace.ID(w.wsID), "job-1")
	if !errors.Is(err, workspace.ErrClaimRequired) {
		t.Fatalf("apply after the claim ended = %v, want ErrClaimRequired", err)
	}
}
