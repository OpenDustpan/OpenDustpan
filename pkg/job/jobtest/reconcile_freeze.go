package jobtest

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	freezePasses = 2
	freezeDenial = job.ReconcileName + ": dispatch refused: a change freeze is active: "
)

// Count all entries too, so an extra success or a denial for another job fails the test.
type freezeAudits struct {
	total, matched int
}

func deniedWithoutChanges(e *audit.Entry) bool {
	return e.Outcome == audit.OutcomeDenied && len(e.Changes) == 0
}

func freezeCounts(t *testing.T, h Harness, f fixture, id job.ID, reason string) freezeAudits {
	t.Helper()

	entries, err := h.Domain.AuditEntries(t.Context(), f.fence.Namespace)
	if err != nil {
		t.Fatal(err)
	}

	var counts freezeAudits
	counts.total = len(entries)

	for i := range entries {
		e := &entries[i]
		scope := e.Namespace == f.fence.Namespace && e.Subject == "housekeeping:job-reconcile" &&
			e.PrincipalKind == audit.PrincipalKindService && e.JobID == string(id)

		if scope && e.Object == f.unit.String() &&
			e.ObjectID == f.unit.UnitID() && e.Action == string(job.ActionUnitRunApply) &&
			deniedWithoutChanges(e) && e.Reason == reason {
			counts.matched++
		}
	}

	return counts
}

func (a *freezeAudits) checkNext(t *testing.T, got freezeAudits) {
	t.Helper()

	if got.total != a.total+1 || got.matched != a.matched+1 {
		t.Fatalf("audit counts changed from %+v to %+v, want exactly one matching freeze denial", *a, got)
	}

	*a = got
}

type freezeJobs interface {
	job.Store
	job.FreezeStore
	job.StartDenier
	defaultStore
	holdStore
}

type staleWait struct {
	freezeJobs

	conflicts int
}

// Hold makes only the wait write stale. The denial still has a current fence.
func (s *staleWait) Hold(ctx context.Context, j *job.Job, w job.WaitHold, f namespace.Fence, e audit.Entry) error {
	stale := *j
	stale.Version++

	err := s.freezeJobs.Hold(ctx, &stale, w, f, e)
	if errors.Is(err, job.ErrConflict) {
		s.conflicts++
	}

	return err
}

type denyWait struct{ AllowAll }

func (denyWait) Authorize(_ context.Context, _ identity.Principal, action identity.Action, _ identity.Object) error {
	if action == identity.ActionJobReconcile {
		return identity.ErrDenied
	}

	return nil
}

func testFreezeWaitConflict(t *testing.T, h Harness) {
	t.Helper()

	store, ok := h.Jobs.(freezeJobs)
	if !ok {
		t.Fatal("missing freeze or wait store")
	}

	jobs := &staleWait{freezeJobs: store, conflicts: 0}
	checkFreezeWithoutWait(t, h, jobs, AllowAll{}, "")

	if jobs.conflicts != freezePasses {
		t.Fatalf("got %d conflicts, want one per pass", jobs.conflicts)
	}
}

func testFreezeWaitDenied(t *testing.T, h Harness) {
	t.Helper()

	checkFreezeWithoutWait(t, h, h.Jobs, denyWait{AllowAll: AllowAll{}},
		"; the job does not show the wait: denied: housekeeping:job-reconcile may not job:reconcile")
}

func checkFreezeWithoutWait(t *testing.T, h Harness, jobs job.Store, auth identity.Authorizer, suffix string) {
	t.Helper()

	f := setUp(t, h)
	q := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	fr := freeze(t, h, f)
	reason := freezeDenial + fr.ID + suffix
	counts := freezeCounts(t, h, f, q.ID, reason)
	r := waitReconciler(t, h, jobs, auth, fr.StartsAt.Add(time.Hour))

	for range freezePasses {
		checkWaiting(t, r)
		if got := jobOf(t, h, q.ID).WaitsFor; got != q.WaitsFor {
			t.Fatalf("wait holder = %q, want %q", got, q.WaitsFor)
		}

		checkHoldUnchanged(t, h, &q)
		counts.checkNext(t, freezeCounts(t, h, f, q.ID, reason))
	}
}

func waitReconciler(t *testing.T, h Harness, jobs job.Store, auth identity.Authorizer, now time.Time) *job.Reconciler {
	t.Helper()

	cfg := reconcilerConfigOf(t, h, jobs, 0, freshstep.Guard{})
	cfg.Authorizer = auth
	cfg.Now = func() time.Time { return now }

	r, err := job.NewReconciler(cfg)
	if err != nil {
		t.Fatal(err)
	}

	return r
}

func checkWaiting(t *testing.T, r *job.Reconciler) {
	t.Helper()

	var want job.ReconcileResult
	want.Waiting = 1

	if res, err := r.Reconcile(t.Context()); err != nil || res != want {
		t.Fatalf("Reconcile = %+v, %v, want only one waiting job", res, err)
	}
}
