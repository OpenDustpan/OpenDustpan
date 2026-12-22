package jobclaim_test

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/jobclaim"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

func TestRequestScope(t *testing.T) {
	t.Parallel()
	var p identity.Principal
	var j job.Job
	allow := func(context.Context, identity.Principal, *job.Job) bool { return true }
	other, closeOther := jobclaim.Capture(t.Context(), nil)
	jobclaim.Bind(other, allow)
	if closeOther != nil || jobclaim.Recheck(other, p, &j) {
		t.Fatal("unrelated route captured claim")
	}
	ctx, release := jobclaim.Capture(t.Context(), []identity.Action{identity.ActionUnitReadOutputs})
	if release == nil || jobclaim.Recheck(ctx, p, &j) {
		t.Fatal("expected empty slot")
	}
	jobclaim.Bind(ctx, func(context.Context, identity.Principal, *job.Job) bool {
		release()
		return true
	})
	jobclaim.Bind(ctx, allow)
	if jobclaim.Recheck(ctx, p, &j) {
		t.Fatal("replaced binding or accepted after release")
	}
	jobclaim.Bind(ctx, allow)
	if jobclaim.Recheck(ctx, p, &j) {
		t.Fatal("bound a released request")
	}
}

func TestCanceledRequest(t *testing.T) {
	t.Parallel()
	ctx, release := jobclaim.Capture(t.Context(), []identity.Action{identity.ActionUnitReadOutputs})
	if release == nil {
		t.Fatal("no output scope")
	}
	defer release()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	calls := 0
	jobclaim.Bind(ctx, func(context.Context, identity.Principal, *job.Job) bool {
		calls++
		cancel()
		return true
	})
	var p identity.Principal
	var j job.Job
	if jobclaim.Recheck(ctx, p, &j) || calls != 1 {
		t.Fatal("accepted cancellation during check or skipped check")
	}
	if jobclaim.Recheck(ctx, p, &j) || calls != 1 {
		t.Fatal("canceled request reached check")
	}
}
