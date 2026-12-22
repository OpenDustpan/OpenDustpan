package jobclaim_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/internal/jobclaim"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

func TestRequestScope(t *testing.T) {
	t.Parallel()
	var p identity.Principal
	var j job.Job
	allow := func(context.Context, identity.Principal, *job.Job) error { return nil }
	other, closeOther := jobclaim.Capture(t.Context(), nil)
	jobclaim.Bind(other, allow)
	if closeOther != nil || jobclaim.Recheck(other, p, &j) == nil {
		t.Fatal("unrelated route captured claim")
	}
	ctx, release := jobclaim.Capture(t.Context(), []identity.Action{identity.ActionUnitReadOutputs})
	if release == nil || jobclaim.Recheck(ctx, p, &j) == nil {
		t.Fatal("expected empty slot")
	}
	jobclaim.Bind(ctx, func(context.Context, identity.Principal, *job.Job) error {
		release()
		return nil
	})
	jobclaim.Bind(ctx, allow)
	if jobclaim.Recheck(ctx, p, &j) == nil {
		t.Fatal("replaced binding or accepted after release")
	}
	jobclaim.Bind(ctx, allow)
	if jobclaim.Recheck(ctx, p, &j) == nil {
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
	jobclaim.Bind(ctx, func(context.Context, identity.Principal, *job.Job) error {
		calls++
		cancel()
		return nil
	})
	var p identity.Principal
	var j job.Job
	if jobclaim.Recheck(ctx, p, &j) == nil || calls != 1 {
		t.Fatal("accepted cancellation during check or skipped check")
	}
	if jobclaim.Recheck(ctx, p, &j) == nil || calls != 1 {
		t.Fatal("canceled request reached check")
	}
}

// TestBindBeforeCapture binds at the first authentication of the request, as
// the server does before a route runs.
func TestBindBeforeCapture(t *testing.T) {
	t.Parallel()
	var p identity.Principal
	var j job.Job
	ctx := jobclaim.WithRequest(t.Context())
	calls := 0
	jobclaim.Bind(ctx, func(context.Context, identity.Principal, *job.Job) error {
		calls++
		return nil
	})
	if err := jobclaim.Recheck(ctx, p, &j); !errors.Is(err, jobclaim.ErrNotBound) {
		t.Fatalf("Recheck before Capture = %v, want ErrNotBound", err)
	}
	if other, release := jobclaim.Capture(ctx, []identity.Action{identity.ActionUnitRead}); release != nil ||
		!errors.Is(jobclaim.Recheck(other, p, &j), jobclaim.ErrNotBound) {
		t.Fatal("a route that reads no outputs got the check")
	}
	scoped, release := jobclaim.Capture(ctx, []identity.Action{identity.ActionUnitReadOutputs})
	if release == nil {
		t.Fatal("no output scope")
	}
	if err := jobclaim.Recheck(scoped, p, &j); err != nil {
		t.Fatalf("Recheck in the route = %v", err)
	}
	release()
	if err := jobclaim.Recheck(scoped, p, &j); !errors.Is(err, jobclaim.ErrNotBound) || calls != 1 {
		t.Fatalf("Recheck after the route = %v with %d checks, want ErrNotBound and 1", err, calls)
	}
}

// TestRecheckHidesOtherErrors binds checks that break the contract of Verify.
// Each one denies, and no text of the check leaves Recheck.
func TestRecheckHidesOtherErrors(t *testing.T) {
	t.Parallel()
	var p identity.Principal
	var j job.Job
	for name, tc := range map[string]struct {
		verify jobclaim.Verify
		want   error
	}{
		"no check":      {nil, jobclaim.ErrNotBound},
		"driver error":  {fails(errDriver), jobclaim.ErrUnavailable},
		"wrapped claim": {fails(fmt.Errorf("%w: %w", jobclaim.ErrChanged, errDriver)), jobclaim.ErrChanged},
	} {
		ctx, release := jobclaim.Capture(t.Context(), []identity.Action{identity.ActionUnitReadOutputs})
		if release == nil {
			t.Fatal("no output scope")
		}
		jobclaim.Bind(ctx, tc.verify)
		err := jobclaim.Recheck(ctx, p, &j)
		if !errors.Is(err, tc.want) || errors.Is(err, errDriver) {
			t.Errorf("%s: Recheck = %v, want only %v", name, err, tc.want)
		}
		release()
	}
}

var errDriver = errors.New("driver text")

func fails(err error) jobclaim.Verify {
	return func(context.Context, identity.Principal, *job.Job) error { return err }
}
