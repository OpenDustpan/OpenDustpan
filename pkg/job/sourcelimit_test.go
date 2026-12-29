package job_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// anyUnits is a unit resolver that finds each unit.
type anyUnits struct{ job.UnitResolver }

func (anyUnits) Unit(_ context.Context, ref identity.Object) (identity.Object, error) {
	return ref.WithUnitID("unt-" + ref.UnitName()), nil
}

// anyUnitRig is codeRig for the units of each namespace. The Git host has the
// branch main only.
func anyUnitRig(t *testing.T) (*rig, *codePorts) {
	t.Helper()

	r, p := codeRig(t, branchHead(), nil, func(cfg *job.ServiceConfig, r *rig) {
		cfg.Units = anyUnits{UnitResolver: cfg.Units}
		cfg.NewID = nil
		r.authz.allow[string(job.ActionUnitRunPlan)+" "+unitIn(t, "other").String()] = true
		r.authz.allow[string(job.ActionUnitDefineSteps)+" "+unitIn(t, "other").String()] = true
		r.authz.allow[string(job.ActionNamespaceUseGitHostConnection)+" "+
			identity.NamespaceObject("other").String()] = true
	})

	p.resolve = func(context.Context) (commit, error) {
		if p.asked[len(p.asked)-1].Ref == "main" {
			return branchHead(), nil
		}

		return commit{ID: "", Branch: false}, job.ErrRefNotFound
	}

	return r, p
}

func unitIn(t *testing.T, ns namespace.Name) identity.Object {
	t.Helper()

	u, err := identity.UnitObject("opentofu", ns, "web")
	if err != nil {
		t.Fatal(err)
	}

	return u.WithUnitID("unt-web")
}

// startRef starts a plan of who on ref and returns the error.
func startRef(t *testing.T, r *rig, who, ref string) error {
	t.Helper()

	_, _, err := r.svc.StartOnce(t.Context(), actorOf(who), codeRequest(r, ref, ""))

	return err
}

func wantLimited(t *testing.T, err error, wait time.Duration) {
	t.Helper()

	limited, ok := errors.AsType[*job.SourceLimitError](err)
	if !ok || !errors.Is(err, job.ErrSourceLimit) || limited.After != wait {
		t.Errorf("StartOnce = %v, want a SourceLimitError with the wait %s", err, wait)
	}
}

// TestStartLimitOfOneCaller proves that a caller whose starts make no job stops at
// the limit before the Git host is asked, that a caller in another namespace still
// starts a job, and that the window ends.
func TestStartLimitOfOneCaller(t *testing.T) {
	t.Parallel()

	r, p := anyUnitRig(t)

	for range job.MaxFailedSourceStartsPerPrincipal {
		if err := startRef(t, r, "ada", "gone"); !errors.Is(err, job.ErrRefNotFound) {
			t.Fatalf("StartOnce = %v, want ErrRefNotFound", err)
		}
	}

	r.now = r.now.Add(20 * time.Second)

	wantLimited(t, startRef(t, r, "ada", "gone"), 40*time.Second)
	wantLimited(t, startRef(t, r, "ada", "main"), 40*time.Second)

	if len(p.asked) != job.MaxFailedSourceStartsPerPrincipal {
		t.Errorf("%d calls to the Git host, want %d", len(p.asked), job.MaxFailedSourceStartsPerPrincipal)
	}

	req := codeRequest(r, "main", "")
	req.Unit = unitIn(t, "other")

	if _, created, err := r.svc.StartOnce(t.Context(), actorOf("eve"), req); err != nil || !created {
		t.Errorf("a start of another caller in another namespace = %v, want a job", err)
	}

	r.now = r.now.Add(40 * time.Second)

	if err := startRef(t, r, "ada", "main"); err != nil {
		t.Errorf("a start after the window = %v, want a job", err)
	}
}

// TestStartLimitOfOneNamespace proves the limit of all callers of a namespace, and
// that a caller who is not at its own limit gets it too.
func TestStartLimitOfOneNamespace(t *testing.T) {
	t.Parallel()

	r, p := anyUnitRig(t)

	for i := range job.MaxFailedSourceStartsPerNamespace {
		who := []string{"ada", "eve", "joe"}[i%3]
		if err := startRef(t, r, who, "gone"); !errors.Is(err, job.ErrRefNotFound) {
			t.Fatalf("StartOnce of %s = %v, want ErrRefNotFound", who, err)
		}
	}

	wantLimited(t, startRef(t, r, "kim", "main"), job.FailedSourceStartWindow)

	if len(p.asked) != job.MaxFailedSourceStartsPerNamespace {
		t.Errorf("%d calls to the Git host, want %d", len(p.asked), job.MaxFailedSourceStartsPerNamespace)
	}
}

// TestStartLimitCountsNoJob proves that a start with a job never counts, and that
// a start that the store refuses after the call does.
func TestStartLimitCountsNoJob(t *testing.T) {
	t.Parallel()

	r, _ := anyUnitRig(t)

	for range 2 * job.MaxFailedSourceStartsPerNamespace {
		if err := startRef(t, r, "ada", "main"); err != nil {
			t.Fatalf("StartOnce = %v, want a job", err)
		}
	}

	for range job.MaxFailedSourceStartsPerPrincipal {
		r.store.createErrs = []error{job.ErrLimit}

		if err := startRef(t, r, "ada", "main"); !errors.Is(err, job.ErrLimit) {
			t.Fatalf("StartOnce = %v, want ErrLimit", err)
		}
	}

	wantLimited(t, startRef(t, r, "ada", "main"), job.FailedSourceStartWindow)
}

// TestStartLimitCountsRetriesAtTheSameTime proves that starts at the same time with
// one idempotency key count all but one: each asks the Git host, and only one makes
// a job. The others get that job from the store.
func TestStartLimitCountsRetriesAtTheSameTime(t *testing.T) {
	t.Parallel()

	r, p := anyUnitRig(t)

	req := codeRequest(r, "main", "")
	req.IdempotencyKey = "key-1"

	created := 0
	start := func(ctx context.Context) {
		_, isNew, err := r.svc.StartOnce(ctx, actorOf("ada"), req)
		if err != nil {
			t.Errorf("StartOnce = %v, want the job of the key", err)
		}

		if isNew {
			created++
		}
	}

	// Each start asks the Git host while the ones before it wait for their answer,
	// so none of them finds the job of the key before it asks.
	p.resolve = func(ctx context.Context) (commit, error) {
		if len(p.asked) < job.MaxFailedSourceStartsPerPrincipal {
			start(ctx)
		}

		return branchHead(), nil
	}

	start(t.Context())

	if created != 1 || len(p.asked) != job.MaxFailedSourceStartsPerPrincipal {
		t.Fatalf("%d jobs and %d calls to the Git host, want 1 and %d", created, len(p.asked),
			job.MaxFailedSourceStartsPerPrincipal)
	}

	p.resolve = func(context.Context) (commit, error) { return commit{ID: "", Branch: false}, job.ErrRefNotFound }

	if err := startRef(t, r, "ada", "gone"); !errors.Is(err, job.ErrRefNotFound) {
		t.Errorf("the start after the retries = %v, want ErrRefNotFound: the job gave its count back", err)
	}

	wantLimited(t, startRef(t, r, "ada", "gone"), job.FailedSourceStartWindow)
}

// TestStartLimitOfTwoServices proves that two services with one SourceLimit share
// the counts.
func TestStartLimitOfTwoServices(t *testing.T) {
	t.Parallel()

	limit := job.NewSourceLimit()
	shared := func(cfg *job.ServiceConfig, _ *rig) { cfg.SourceLimit = limit }

	first, _ := codeRig(t, commit{ID: "", Branch: false}, job.ErrRefNotFound, shared)
	second, p := codeRig(t, branchHead(), nil, shared)

	for range job.MaxFailedSourceStartsPerPrincipal {
		if err := startRef(t, first, "ada", "gone"); !errors.Is(err, job.ErrRefNotFound) {
			t.Fatalf("StartOnce = %v, want ErrRefNotFound", err)
		}
	}

	wantLimited(t, startRef(t, second, "ada", "main"), job.FailedSourceStartWindow)

	if len(p.asked) != 0 {
		t.Errorf("the second service asked the Git host %d times, want none", len(p.asked))
	}
}

// TestStartLimitCountsBeforeTheCall proves that a start counts while it waits for
// the Git host, so starts at the same time cannot pass the limit together.
func TestStartLimitCountsBeforeTheCall(t *testing.T) {
	t.Parallel()

	r, p := anyUnitRig(t)

	var inner error

	depth := 0
	p.resolve = func(ctx context.Context) (commit, error) {
		depth++
		_, _, inner = r.svc.StartOnce(ctx, actorOf("ada"), codeRequest(r, "main", ""))

		return branchHead(), nil
	}

	if err := startRef(t, r, "ada", "main"); err != nil {
		t.Errorf("the first start = %v, want a job", err)
	}

	if depth != job.MaxFailedSourceStartsPerPrincipal {
		t.Errorf("%d starts asked the Git host at the same time, want %d", depth, job.MaxFailedSourceStartsPerPrincipal)
	}

	if inner != nil {
		t.Errorf("the second start = %v, want a job", inner)
	}
}
