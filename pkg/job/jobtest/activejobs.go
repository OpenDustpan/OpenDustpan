package jobtest

import (
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/activejobs"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// activeJobCases returns the cases of maintenance.Jobs over the job store.
func activeJobCases() []suiteCase {
	return []suiteCase{
		{"a job that changes a unit is active from its claim until its end", testActiveJobs},
		{"a deliver phase is an active job", testActiveJobsDeliver},
		{"a plan phase is no active job", testActiveJobsPlan},
		{"a damaged row in an active state is an active job", testActiveJobsDamaged},
	}
}

// wantActive fails t unless the active jobs of h are exactly want.
func wantActive(t *testing.T, h Harness, when string, want ...maintenance.ActiveJob) {
	t.Helper()

	active, err := activejobs.New(h.Jobs)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if got, err := active.ActiveJobs(t.Context()); err != nil || !slices.Equal(got, want) {
		t.Fatalf("active jobs %s = %v, %v; want %v", when, got, err, want)
	}
}

// testActiveJobs proves that a job counts from its claim until the store has
// the end of its phase, and not before: a dispatched job has no executor.
func testActiveJobs(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := create(t, h, f, newJob(f.unit, job.OperationRefresh, ""), nil)
	want := maintenance.ActiveJob{ID: string(j.ID), Unit: f.unit.String(), Phase: string(job.PhaseApply)}

	wantActive(t, h, "with a queued change")

	j = apply(t, h, f, dispatch(&j))
	wantActive(t, h, "with a dispatched change")

	op := claimOp(t, h, "runner-1", job.RunnerKind(j.Spec.Pool), time.Minute)
	wantActive(t, h, "between the two writes of the claim")

	j = claimed(t, h, f, &j, "runner-1")
	wantActive(t, h, "with a running change", want)

	// The runner stopped renewing: the executor can still run the tool.
	shortenOp(t, h, op.Claim)
	pause(t, shortLease+lapses*pollEvery)
	wantActive(t, h, "after the lease of the claim", want)

	j = apply(t, h, f, change(&j, job.EventCancel))
	if j.State != job.StateCanceling {
		t.Fatalf("job after the cancel is %s, want canceling", j.State)
	}

	wantActive(t, h, "with a canceling change", want)

	apply(t, h, f, change(&j, job.EventLastPhaseDone))
	wantActive(t, h, "after the change ended")
}

// testActiveJobsDeliver proves that a phase that pushes a change to git counts:
// a restore that forgets the push loses the record of the change.
func testActiveJobsDeliver(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := deliverJob(t, h, f, "active-deliver")
	wantActive(t, h, "with a dispatched deliver phase")

	j = claimed(t, h, f, &j, "server-1")
	wantActive(t, h, "with a running deliver phase",
		maintenance.ActiveJob{ID: string(j.ID), Unit: j.Spec.Unit.String(), Phase: string(job.PhaseDeliver)})
}

// testActiveJobsPlan proves that a running plan phase does not count: it only
// reads, and it runs again.
func testActiveJobsPlan(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)

	for _, op := range []job.Operation{job.OperationPlan, job.OperationApply} {
		j := create(t, h, f, newJob(f.unit, op, ""), nil)
		j = apply(t, h, f, dispatch(&j))
		claimed(t, h, f, &j, "runner-1")
		assertState(t, h, j.ID, job.StateRunning)
	}

	wantActive(t, h, "with two running plan phases")
}

func testActiveJobsDamaged(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := create(t, h, f, newJob(f.unit, job.OperationPlan, ""), nil)
	j = apply(t, h, f, dispatch(&j))
	claimed(t, h, f, &j, "runner-1")
	damage(t, h, j.ID)

	wantActive(t, h, "with a damaged running job", maintenance.ActiveJob{ID: string(j.ID), Unit: "", Phase: ""})
}
