package job_test

import (
	"context"
	"errors"
	"slices"
	"strings"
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

// protect replaces the protected branches, as a change of the source filter
// does.
func (p *svcRefProtected) protect(branches []string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.branches = branches
}

// refs returns the refs that the service asked about.
func (p *svcRefProtected) refs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Clone(p.calls)
}

func refProtectedRig(t *testing.T, branches []string, portErr error) (*rig, *svcRefProtected) {
	t.Helper()

	p := &svcRefProtected{mu: sync.Mutex{}, branches: branches, err: portErr, calls: nil}

	r := newRig(t, func(c *job.ServiceConfig, r *rig) {
		r.refProtected = p
		c.RefProtected = p
	})

	return r, p
}

// planLocationRef makes the planner of r plan a location of a connection with ref, as
// the planner does for a location that it takes from the request or from the settings.
func planLocationRef(r *rig, ref string) {
	inner := r.planner.spec
	r.planner.spec = func(u identity.Object, req *job.StartRequest) job.Spec {
		s := inner(u, req)
		s.Location.Connection, s.Location.Ref = "gh-1", ref

		return s
	}
}

// startRefProtectedFlag starts a job whose planned location has ref and
// returns Spec.RefProtected.
func startRefProtectedFlag(t *testing.T, ref string, branches []string) bool {
	t.Helper()

	r, _ := refProtectedRig(t, branches, nil)
	planLocationRef(r, ref)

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

// pinnedRevision is a commit ID that a request pins in its location.
const pinnedRevision = "0123456789abcdef0123456789abcdef01234567"

// pinCase says who pins the revision of a start and whether the planner sets
// the flag.
type pinCase struct {
	name         string
	requestPins  bool
	plannerPins  bool
	plannerFlags bool
}

// startPinned starts a job from the protected ref main and returns the job
// and the refs that the port was asked about.
func startPinned(t *testing.T, tc pinCase) (job.Job, []string) {
	t.Helper()

	r, p := refProtectedRig(t, []string{"main"}, nil)
	planLocationRef(r, "main")

	inner := r.planner.spec
	r.planner.spec = func(u identity.Object, req *job.StartRequest) job.Spec {
		s := inner(u, req)
		if tc.plannerPins {
			s.Location.Revision = pinnedRevision
		}

		s.RefProtected = tc.plannerFlags

		return s
	}

	req := r.plan("")
	req.Location.Ref = "main"

	if tc.requestPins {
		req.Location.Revision = pinnedRevision
	}

	j, err := r.svc.Start(t.Context(), actorOf("ada"), req)

	// A planner that drops the commit of the request stops the start.
	if dropped := tc.requestPins && !tc.plannerPins; dropped != (err != nil) {
		t.Fatalf("Start = %v, want a refusal: %v", err, dropped)
	}

	return j, p.refs()
}

// TestStartRefProtectedPinnedRevision proves that a protected ref with a
// pinned revision keeps the flag false, whether the request or the planner
// pinned the revision, and that the port is not asked.
func TestStartRefProtectedPinnedRevision(t *testing.T) {
	t.Parallel()

	for _, tc := range []pinCase{
		{name: "the request pins the revision", requestPins: true, plannerPins: true, plannerFlags: false},
		{name: "the planner drops the revision", requestPins: true, plannerPins: false, plannerFlags: false},
		{name: "the planner pins the revision", requestPins: false, plannerPins: true, plannerFlags: false},
		{name: "the planner sets the flag", requestPins: true, plannerPins: true, plannerFlags: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			j, refs := startPinned(t, tc)
			if j.Spec.RefProtected {
				t.Error("RefProtected = true, want false for a pinned revision")
			}

			if len(refs) != 0 {
				t.Errorf("port refs = %q, want no question for a pinned revision", refs)
			}
		})
	}
}

// TestStartRefProtectedWithoutConnection proves that a location with no connection is
// never protected, also when the request or the planner names a protected branch, and
// that the port is not asked: no Git host says what the ref names.
func TestStartRefProtectedWithoutConnection(t *testing.T) {
	t.Parallel()

	r, p := refProtectedRig(t, []string{"main"}, nil)

	inner := r.planner.spec
	r.planner.spec = func(u identity.Object, req *job.StartRequest) job.Spec {
		s := inner(u, req)
		s.Location, s.RefProtected = req.Location, true

		return s
	}

	req := r.plan("")
	req.Location.Connection, req.Location.Repository, req.Location.Ref = "", "acme/infra", "main"

	j, err := r.svc.Start(t.Context(), actorOf("ada"), req)
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	if j.Spec.RefProtected || j.Spec.Location.Ref != "main" {
		t.Errorf("ref %q: RefProtected = %v, want main and false", j.Spec.Location.Ref, j.Spec.RefProtected)
	}

	if refs := p.refs(); len(refs) != 0 {
		t.Errorf("port refs = %q, want no question", refs)
	}
}

// TestStartRefProtectedReadsThePlannedRef proves that the flag comes from the
// ref of the planned location: a location that the server takes from the
// settings has no ref in the request.
func TestStartRefProtectedReadsThePlannedRef(t *testing.T) {
	t.Parallel()

	r, p := refProtectedRig(t, []string{"main"}, nil)
	planLocationRef(r, "main")

	req := r.plan("")
	req.Location.Ref = ""

	j, err := r.svc.Start(t.Context(), actorOf("ada"), req)
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	if !j.Spec.RefProtected {
		t.Error("RefProtected = false, want true for a planned protected ref")
	}

	if got := p.refs(); !slices.Equal(got, []string{"main"}) {
		t.Errorf("port refs = %q, want the planned ref only", got)
	}
}

// TestStartRefProtectedLaterFilterChange proves that a change of the source
// filter after the start does not change the flag of the job.
func TestStartRefProtectedLaterFilterChange(t *testing.T) {
	t.Parallel()

	r, p := refProtectedRig(t, []string{"main"}, nil)
	planLocationRef(r, "main")

	j, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan(""))
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	p.protect(nil)

	got, err := r.svc.Get(t.Context(), actorOf("ada"), j.ID)
	if err != nil {
		t.Fatalf("Get = %v", err)
	}

	if !got.Spec.RefProtected {
		t.Error("RefProtected = false after a filter change, want the value of the start")
	}
}

func TestStartRefProtectedWithoutPort(t *testing.T) {
	t.Parallel()

	r := newRig(t, func(c *job.ServiceConfig, _ *rig) { c.RefProtected = nil })
	planLocationRef(r, "main")

	// A planner that sets the flag must not decide it, also with no port.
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
		t.Error("RefProtected = true, want false with no port")
	}
}

func TestStartRefProtectedFailingPortRefusesStart(t *testing.T) {
	t.Parallel()

	r, _ := refProtectedRig(t, []string{"main"}, errFilterStoreDown)
	planLocationRef(r, "main")

	req := r.plan("")
	req.Location.Ref = "main"

	_, err := r.svc.Start(t.Context(), actorOf("ada"), req)
	if !errors.Is(err, job.ErrSourceFilterUnavailable) {
		t.Fatalf("Start = %v, want ErrSourceFilterUnavailable", err)
	}

	unavailable, ok := errors.AsType[*job.SourceFilterError](err)
	if !ok || unavailable.Namespace != r.unit.Namespace() {
		t.Fatalf("Start = %v, want a SourceFilterError of the namespace of the unit", err)
	}

	if errors.Is(err, job.ErrInvalid) {
		t.Errorf("Start = %v, a failure of the server is not a request that is not valid", err)
	}

	if strings.Contains(unavailable.Text(), errFilterStoreDown.Error()) {
		t.Errorf("Text = %q, holds the text of the port error", unavailable.Text())
	}

	if len(r.store.creates) != 0 {
		t.Fatalf("Create calls = %d, want none for a refused start", len(r.store.creates))
	}
}

func TestStartRefProtectedPlannerCannotSetFlag(t *testing.T) {
	t.Parallel()

	r, _ := refProtectedRig(t, nil, nil)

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
