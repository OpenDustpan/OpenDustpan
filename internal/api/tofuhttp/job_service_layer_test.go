package tofuhttp_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/tofuhttp"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestForceUnlockNamesTheJobToTheService runs a force-unlock as if the route allowed
// the job. The service still gets the job, or an ID that no job has for a principal
// with one mark of a job token. Its refusal answers 403 and writes one denied entry.
func TestForceUnlockNamesTheJobToTheService(t *testing.T) {
	t.Parallel()

	for _, caller := range []string{"bind-job-a", "bind-only-job-id", "bind-only-job-credential"} {
		t.Run(caller, func(t *testing.T) {
			t.Parallel()

			p, err := bindingAuth{}.AuthenticateToken(t.Context(), caller)
			if err != nil {
				t.Fatalf("caller: %v", err)
			}

			units := &passingUnits{fakeUnits: newFakeUnits(true), mu: sync.Mutex{}, writes: 0, tokens: nil, jobs: nil}
			units.ws.Lock = workspace.Lock{
				LockedAt: units.ws.CreatedAt, ID: lockOne, Holder: "alice", Reason: "", TokenID: "", JobID: "job-b",
			}

			port := newJobUnlocks(units)
			names := units.onForce
			units.onForce = func(ctx context.Context) error {
				return errors.Join(names(ctx), fmt.Errorf("force-unlock: %w", workspace.ErrJobWrite))
			}

			obj, err := identity.UnitObject("opentofu", "acme", "prod")
			if err != nil {
				t.Fatalf("unit object: %v", err)
			}

			entries := newTestAudit()

			h, ok := newBindingHandler(t, port, newFakeGuard(gate.ResultAllow, nil), entries).(*tofuhttp.Handler)
			if !ok {
				t.Fatal("the test handler is not a *tofuhttp.Handler")
			}

			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), "UNLOCK", unitPath, http.NoBody)
			tofuhttp.ForceUnlockAsAllowed(h, rec, req, p, &tofuhttp.Target{Object: obj, Workspace: units.ws})

			if rec.Code != http.StatusForbidden || !slices.Equal(units.jobs, []string{p.JobMark()}) {
				t.Fatalf("answer %d with the jobs %q, want 403 and %q: %s", rec.Code, units.jobs, p.JobMark(), rec.Body)
			}

			checkForcedDenials(t, entries, 1)
		})
	}
}

// TestForceUnlockOfTheLockOfARestoreIsAudited runs the force-unlock of a job on the
// lock of a restore as if the route allowed the job. The refusal of the service
// answers 409 and writes one denied entry.
func TestForceUnlockOfTheLockOfARestoreIsAudited(t *testing.T) {
	t.Parallel()

	p, err := bindingAuth{}.AuthenticateToken(t.Context(), "bind-job-a")
	if err != nil {
		t.Fatalf("caller: %v", err)
	}

	units := &passingUnits{fakeUnits: newFakeUnits(true), mu: sync.Mutex{}, writes: 0, tokens: nil, jobs: nil}
	units.ws.Lock = workspace.NewRestoreLock(units.ws.CreatedAt, "rst-1", "job-a")

	port := newJobUnlocks(units)
	units.onForce = func(context.Context) error {
		return &workspace.LockRefusedError{Lock: units.ws.Lock, Err: workspace.ErrLockedByOther}
	}

	obj, err := identity.UnitObject("opentofu", "acme", "prod")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	entries := newTestAudit()

	h, ok := newBindingHandler(t, port, newFakeGuard(gate.ResultAllow, nil), entries).(*tofuhttp.Handler)
	if !ok {
		t.Fatal("the test handler is not a *tofuhttp.Handler")
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), "UNLOCK", unitPath, http.NoBody)
	tofuhttp.ForceUnlockAsAllowed(h, rec, req, p, &tofuhttp.Target{Object: obj, Workspace: units.ws})

	if rec.Code != http.StatusConflict {
		t.Fatalf("answer %d, want 409: %s", rec.Code, rec.Body)
	}

	checkForcedDenials(t, entries, 1)
}

// createUnits keeps the job of each create.
type createUnits struct {
	*fakeUnits

	jobs []string
}

func (u *createUnits) Create(
	ctx context.Context, ref workspace.Ref, placement workspace.Placement,
) (workspace.Workspace, error) {
	u.jobs = append(u.jobs, workspace.JobFrom(ctx))

	return u.fakeUnits.Create(ctx, ref, placement)
}

// TestCreateNamesTheJobToTheService runs a create as if the guard and the placer
// allowed the job. The service still gets each mark of a job token, so it can refuse.
func TestCreateNamesTheJobToTheService(t *testing.T) {
	t.Parallel()

	for _, caller := range []string{"bind-job-a", "bind-only-job-id", "bind-only-job-credential"} {
		t.Run(caller, func(t *testing.T) {
			t.Parallel()

			p, err := bindingAuth{}.AuthenticateToken(t.Context(), caller)
			if err != nil {
				t.Fatalf("caller: %v", err)
			}

			units := &createUnits{fakeUnits: newFakeUnits(false), jobs: nil}

			h, ok := newBindingHandler(t, units, newFakeGuard(gate.ResultAllow, nil), newTestAudit()).(*tofuhttp.Handler)
			if !ok {
				t.Fatal("the test handler is not a *tofuhttp.Handler")
			}

			ref := workspace.Ref{Namespace: "acme", Name: "fresh"}
			if err := tofuhttp.CreateAsAllowed(t.Context(), h, p, ref); err != nil {
				t.Fatalf("create: %v", err)
			}

			if want := []string{p.JobMark()}; !slices.Equal(units.jobs, want) {
				t.Fatalf("jobs of the create = %q, want %q", units.jobs, want)
			}
		})
	}
}
