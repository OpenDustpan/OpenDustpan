package job_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errFilterStoreDown is the port error of the tests that the filter store is
// unreadable.
var errFilterStoreDown = errors.New("the filter store is down")

// svcRefProtected answers whether a ref is protected in a namespace.
type svcRefProtected struct {
	mu       sync.Mutex
	branches []string
	err      error
	calls    []string
}

func (p *svcRefProtected) RefProtected(_ context.Context, _ namespace.Name, ref string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.calls = append(p.calls, ref)

	if p.err != nil {
		return false, p.err
	}

	return slices.Contains(p.branches, ref), nil
}

func refProtectedRig(t *testing.T, branches []string, portErr error) *rig {
	t.Helper()

	p := &svcRefProtected{mu: sync.Mutex{}, branches: branches, err: portErr, calls: nil}

	return newRig(t, func(c *job.ServiceConfig, r *rig) {
		r.refProtected = p
		c.RefProtected = p
	})
}

// startRefProtectedFlag starts a job on ref and returns Spec.RefProtected.
func startRefProtectedFlag(t *testing.T, ref string, branches []string) bool {
	t.Helper()

	r := refProtectedRig(t, branches, nil)

	req := r.plan("")
	req.Location.Ref = ref

	j, err := r.svc.Start(t.Context(), actorOf("ada"), req)
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	return j.Spec.RefProtected
}

func TestStartFixesRefProtected(t *testing.T) {
	t.Parallel()

	t.Run("a protected ref sets the flag", func(t *testing.T) {
		t.Parallel()

		if got := startRefProtectedFlag(t, "main", []string{"main"}); !got {
			t.Error("RefProtected = false, want true for a protected ref")
		}
	})

	t.Run("an unprotected ref keeps it false", func(t *testing.T) {
		t.Parallel()

		if got := startRefProtectedFlag(t, "feature/x", []string{"main"}); got {
			t.Error("RefProtected = true, want false for an unprotected ref")
		}
	})
}

func TestStartRefProtectedWithoutPort(t *testing.T) {
	t.Parallel()

	r := newRig(t, func(c *job.ServiceConfig, _ *rig) { c.RefProtected = nil })

	req := r.plan("")
	req.Location.Ref = "main"

	j, err := r.svc.Start(t.Context(), actorOf("ada"), req)
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	if j.Spec.RefProtected {
		t.Error("RefProtected = true, want false with no port")
	}
}

func TestStartRefProtectedFailingPortRefusesStart(t *testing.T) {
	t.Parallel()

	r := refProtectedRig(t, []string{"main"}, errFilterStoreDown)

	req := r.plan("")
	req.Location.Ref = "main"

	if _, err := r.svc.Start(t.Context(), actorOf("ada"), req); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("Start = %v, want ErrInvalid", err)
	}

	if len(r.store.creates) != 0 {
		t.Fatalf("Create calls = %d, want none for a refused start", len(r.store.creates))
	}
}

func TestStartRefProtectedPlannerCannotSetFlag(t *testing.T) {
	t.Parallel()

	r := refProtectedRig(t, nil, nil)

	inner := r.planner.spec
	r.planner.spec = func(u identity.Object, req *job.StartRequest) job.Spec {
		s := inner(u, req)
		s.RefProtected = true
		return s
	}

	req := r.plan("")
	req.Location.Ref = "main"

	j, err := r.svc.Start(t.Context(), actorOf("ada"), req)
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	if j.Spec.RefProtected {
		t.Error("RefProtected = true, want false: the planner must not set it")
	}
}
