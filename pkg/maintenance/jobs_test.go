package maintenance_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// errJobList is the error of a job list that fails.
var errJobList = errors.New("the job list failed")

// fakeJobs is a maintenance.Jobs with a fixed answer. before, when set, runs
// at the start of each list and can change the answer.
type fakeJobs struct {
	active []maintenance.ActiveJob
	err    error
	calls  int
	before func(call int)
}

func (f *fakeJobs) ActiveJobs(context.Context) ([]maintenance.ActiveJob, error) {
	f.calls++

	if f.before != nil {
		f.before(f.calls)
	}

	return f.active, f.err
}

// jobService returns a service over the stores of f that reads jobs.
func jobService(t *testing.T, f *fixture, jobs maintenance.Jobs) *maintenance.Service {
	t.Helper()

	svc, err := maintenance.NewService(maintenance.Config{
		Store: f.state, Namespaces: f.namespaces, Stacks: f.stackSvc, Updates: f.updateSvc,
		Workspaces: f.workspaceSvc, Jobs: jobs, Hold: nil,
	})
	if err != nil {
		t.Fatalf("maintenance service: %v", err)
	}

	return svc
}

// wantJobRefusal fails t unless err names want and no canceled work, and the
// installation is in normal operation.
func wantJobRefusal(t *testing.T, f *fixture, err error, want []string) {
	t.Helper()

	blocked, ok := errors.AsType[*maintenance.ActiveWorkError](err)
	if !ok || !slices.Equal(blocked.Work, want) || len(blocked.Canceled) != 0 {
		t.Fatalf("enter with an active job = %v, want ErrActiveWork that names %v and cancels nothing", err, want)
	}

	if f.state.state != maintenance.StateNormal {
		t.Fatalf("state after the refusal = %s, want normal", f.state.state)
	}
}

func applyJob() []maintenance.ActiveJob {
	return []maintenance.ActiveJob{
		{ID: "job-b", Unit: "opentofu:acme/network", Phase: "apply"},
		{ID: "job-a", Unit: "", Phase: ""},
	}
}

// jobNames are the references of applyJob, in the order of an answer.
func jobNames() []string {
	return []string{"job job-a (phase unknown)", "job job-b of opentofu:acme/network (phase apply)"}
}

// fixedJobs returns a job list that always answers active and err.
func fixedJobs(active []maintenance.ActiveJob, err error) *fakeJobs {
	return &fakeJobs{active: active, err: err, calls: 0, before: nil}
}

// TestEnterRefusesAnActiveJob proves that a job that changes resources stops
// an enter without force, that the error names the job and the ways out, and
// that the refused enter leaves the other work as it is.
func TestEnterRefusesAnActiveJob(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	seedRunningUpdate(t, f, mustRef(t))

	_, err := jobService(t, f, fixedJobs(applyJob(), nil)).Enter(t.Context(), false)
	wantJobRefusal(t, f, err, append(jobNames(), "pulumi:acme/web/prod"))

	const want = "cannot enter maintenance mode while work is active: job job-a (phase unknown), " +
		"job job-b of opentofu:acme/network (phase apply), pulumi:acme/web/prod; " +
		"wait until each job ends, or cancel it and wait for its end. " +
		"With force, the server goes on while the jobs run, and a job can then lose its result and its state"
	if err.Error() != want {
		t.Fatalf("error text = %q, want %q", err, want)
	}

	if f.updates.updates["u1"].Status == stack.StatusCanceled {
		t.Fatal("a refused enter canceled the update")
	}
}

// TestActiveWorkTextWithoutAJob proves that the text of a refusal for updates
// and runs alone gives no advice about jobs.
func TestActiveWorkTextWithoutAJob(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	seedRunningUpdate(t, f, mustRef(t))

	_, err := jobService(t, f, fixedJobs(nil, nil)).Enter(t.Context(), false)
	if err == nil || err.Error() != "cannot enter maintenance mode while work is active: pulumi:acme/web/prod" {
		t.Fatalf("error = %v, want the names only", err)
	}
}

// TestForcedEnterNamesTheJobs proves that a job does not stop an enter with
// force, that the result names each job, and that the enter still cancels the
// updates.
func TestForcedEnterNamesTheJobs(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	seedRunningUpdate(t, f, mustRef(t))

	res, err := jobService(t, f, fixedJobs(applyJob(), nil)).Enter(t.Context(), true)
	if err != nil || !slices.Equal(res.Left, jobNames()) ||
		!slices.Equal(res.Canceled, []string{"pulumi:acme/web/prod"}) {
		t.Fatalf("forced enter = %+v, %v; want the canceled update and the jobs %v", res, err, jobNames())
	}

	if f.state.state != maintenance.StateMaintenance {
		t.Fatalf("state after the forced enter = %s, want maintenance", f.state.state)
	}
}

// startsAtTheSecondList returns a job list that is empty at the first call and
// holds a job from the second call.
func startsAtTheSecondList() *fakeJobs {
	jobs := fixedJobs(nil, nil)
	jobs.before = func(call int) {
		if call == 2 {
			jobs.active = applyJob()
		}
	}

	return jobs
}

// TestEnterFindsAJobThatRacedTheWrite proves that a job that starts between
// the first list and the write of the state moves the installation back to
// normal, and that a forced enter names it.
func TestEnterFindsAJobThatRacedTheWrite(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	_, err := jobService(t, f, startsAtTheSecondList()).Enter(t.Context(), false)
	wantJobRefusal(t, f, err, jobNames())

	forced := newFixture(t)

	res, err := jobService(t, forced, startsAtTheSecondList()).Enter(t.Context(), true)
	if err != nil || !slices.Equal(res.Left, jobNames()) {
		t.Fatalf("forced enter = %+v, %v; want the job that raced the write", res, err)
	}
}

// TestRecheckWithAnActiveJob proves that a recheck under a new claim moves
// back to normal for an active job, and that a recheck with force names it.
func TestRecheckWithAnActiveJob(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.state.state = maintenance.StateMaintenance

	_, err := jobService(t, f, fixedJobs(applyJob(), nil)).
		RecheckWith(t.Context(), maintenance.EnterOptions{Force: false, Writer: newWriter(f)})
	wantJobRefusal(t, f, err, jobNames())

	forced := newFixture(t)
	forced.state.state = maintenance.StateMaintenance

	res, err := jobService(t, forced, fixedJobs(applyJob(), nil)).
		RecheckWith(t.Context(), maintenance.EnterOptions{Force: true, Writer: newWriter(forced)})
	if err != nil || !slices.Equal(res.Left, jobNames()) || forced.state.state != maintenance.StateMaintenance {
		t.Fatalf("forced recheck = %+v, %v in state %s; want the jobs and maintenance", res, err, forced.state.state)
	}
}

// TestEnterWhenTheJobsAreUnknown proves that an enter fails closed when the
// jobs cannot be read, that a forced enter goes on and says so, and that a
// database that does not answer stops both.
func TestEnterWhenTheJobsAreUnknown(t *testing.T) {
	t.Parallel()

	lost := fmt.Errorf("list: %w", namespace.ErrUnavailable)

	for _, tc := range []struct {
		name    string
		err     error
		force   bool
		refused bool
	}{
		{name: "damaged list", err: errJobList, force: false, refused: true},
		{name: "damaged list with force", err: errJobList, force: true, refused: false},
		{name: "no database", err: lost, force: false, refused: true},
		{name: "no database with force", err: lost, force: true, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)

			res, err := jobService(t, f, fixedJobs(nil, tc.err)).Enter(t.Context(), tc.force)
			if !tc.refused {
				if err != nil || !slices.Equal(res.Left, []string{maintenance.JobsUnknown}) {
					t.Fatalf("enter = %+v, %v; want the text that the jobs are unknown", res, err)
				}

				return
			}

			if !errors.Is(err, tc.err) || f.state.state != maintenance.StateNormal {
				t.Fatalf("enter = %v in state %s, want the error of the list and normal", err, f.state.state)
			}
		})
	}
}

// TestEnterMovesBackWhenTheSecondListFails proves that an enter whose second
// list fails, after it wrote the state, moves back to normal, also when the
// request ended. The next enter then lists the jobs again and refuses.
func TestEnterMovesBackWhenTheSecondListFails(t *testing.T) {
	t.Parallel()

	lost := fmt.Errorf("list: %w", namespace.ErrUnavailable)

	for _, force := range []bool{false, true} {
		f := newFixture(t)
		ctx, cancel := context.WithCancel(t.Context())
		jobs := fixedJobs(nil, nil)
		jobs.before = func(call int) {
			if call == 2 {
				jobs.err = lost

				cancel()
			}
		}

		svc := jobService(t, f, jobs)

		if _, err := svc.Enter(ctx, force); !errors.Is(err, lost) || f.state.state != maintenance.StateNormal {
			t.Fatalf("enter with force %v = %v in state %s, want the error of the list and normal",
				force, err, f.state.state)
		}

		jobs.active, jobs.err, jobs.before = applyJob(), nil, nil

		_, err := svc.Enter(t.Context(), false)
		wantJobRefusal(t, f, err, jobNames())
	}
}

// TestEnterNamesTheJobsWhenMaintenanceIsOn proves that an enter that finds
// maintenance mode on, for example a retry after an error, goes on and names
// the jobs that still run, and that it says so when it cannot list them.
func TestEnterNamesTheJobsWhenMaintenanceIsOn(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		jobs *fakeJobs
		want []string
	}{
		{name: "running jobs", jobs: fixedJobs(applyJob(), nil), want: jobNames()},
		{name: "no job", jobs: fixedJobs(nil, nil), want: nil},
		{name: "no list", jobs: fixedJobs(nil, errJobList), want: []string{maintenance.JobsUnknown}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			f.state.state = maintenance.StateMaintenance

			res, err := jobService(t, f, tc.jobs).Enter(t.Context(), false)
			if err != nil || res.Entered || !slices.Equal(res.Left, tc.want) ||
				f.state.state != maintenance.StateMaintenance {
				t.Fatalf(
					"enter = %+v, %v in state %s; want the jobs %v and maintenance",
					res,
					err,
					f.state.state,
					tc.want,
				)
			}
		})
	}
}

// TestEnterThatLostToAnotherInstanceNamesTheJobs proves that an enter whose
// write lost to the enter of another instance names the jobs that still run.
func TestEnterThatLostToAnotherInstanceNamesTheJobs(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.state.onSetIf = func() { f.state.state = maintenance.StateMaintenance }

	res, err := jobService(t, f, fixedJobs(applyJob(), nil)).Enter(t.Context(), true)
	if err != nil || res.Entered || !slices.Equal(res.Left, jobNames()) {
		t.Fatalf("enter = %+v, %v; want the jobs %v and no own enter", res, err, jobNames())
	}
}

// TestEnterReportsWhetherItEntered proves that only the enter that wrote the
// state says so.
func TestEnterReportsWhetherItEntered(t *testing.T) {
	t.Parallel()

	svc := jobService(t, newFixture(t), fixedJobs(nil, nil))

	for _, want := range []bool{true, false} {
		if res, err := svc.Enter(t.Context(), true); err != nil || res.Entered != want {
			t.Fatalf("enter = %+v, %v; want Entered %v", res, err, want)
		}
	}
}
